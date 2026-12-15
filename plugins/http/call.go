package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/up1x/up1x/sdk"
)

// Reasons with which a Run of the plugin fails.
const (
	ReasonInvalidBaseURL        = "InvalidBaseURL"
	ReasonPathOutsideBaseURL    = "PathOutsideBaseURL"
	ReasonInvalidAuth           = "InvalidAuth"
	ReasonInvalidBody           = "InvalidBody"
	ReasonRequestFailed         = "RequestFailed"
	ReasonTLSVerificationFailed = "TLSVerificationFailed"
	ReasonTooManyRedirects      = "TooManyRedirects"
	ReasonResponseTooLarge      = "ResponseTooLarge"
)

// maxRedirects is how many redirects within the origin a request follows.
const maxRedirects = 10

var errTooManyRedirects = errors.New("more than 10 redirects")

// call sends the request of the action of r to the API of its HttpApi.
func call(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	base, err := baseURL(r.Object.Spec)
	if err != nil {
		return nil, err
	}
	cred, err := credentialOf(ctx, r)
	if err != nil {
		return nil, err
	}
	u, err := target(base, cred, r.Inputs)
	if err != nil {
		return nil, err
	}
	method := methods[r.Action]
	req, err := newRequest(ctx, method, u, r.Inputs)
	if err != nil {
		return nil, err
	}
	cred.authorize(req)
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if !sameOrigin(base, req.URL) {
			// The response of the redirect becomes the outputs.
			return http.ErrUseLastResponse
		}
		if len(via) > maxRedirects {
			return errTooManyRedirects
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, requestError(ctx, err, base.Host)
	}
	defer func() { _ = resp.Body.Close() }()
	outputs, err := responseOutputs(r, method, resp)
	if err != nil {
		return nil, err
	}
	return &sdk.Result{Outputs: outputs}, nil
}

func invalid(reason, message string) *sdk.Error {
	return &sdk.Error{Code: sdk.CodeInvalidInput, Reason: reason, Message: message}
}

// baseURL returns spec.baseURL, which must be an http or https URL with a
// host and without a user, a query or a fragment.
func baseURL(spec map[string]any) (*url.URL, error) {
	s, _ := spec["baseURL"].(string)
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, invalid(ReasonInvalidBaseURL, fmt.Sprintf("baseURL %q is not an http or https URL with a host and without a user, a query or a fragment", s))
	}
	return u, nil
}

// sameOrigin reports whether u has the scheme, host and port of base.
func sameOrigin(base, u *url.URL) bool {
	return u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host)
}

// credential is the resolved auth of an HttpApi. A nil credential sends
// nothing.
type credential struct {
	kind, name, value string
}

// credentialOf resolves spec.auth of the target of r, and has the kernel
// mask the forms of the value that the request carries.
func credentialOf(ctx context.Context, r *sdk.Request) (*credential, error) {
	auth, ok := r.Object.Spec["auth"].(map[string]any)
	if !ok {
		return nil, nil
	}
	ref, ok := sdk.SecretRefOf(auth["value"])
	if !ok {
		return nil, invalid(ReasonInvalidAuth, "auth.value is not a reference {secret, key}")
	}
	v, err := r.ResolveSecret(ctx, ref)
	if err != nil {
		return nil, err
	}
	c := &credential{value: v}
	c.kind, _ = auth["type"].(string)
	c.name, _ = auth["name"].(string)
	derived := []string{url.PathEscape(v), url.QueryEscape(v)}
	if c.kind == "basic" {
		derived = append(derived, base64.StdEncoding.EncodeToString([]byte(v)))
		if _, password, ok := strings.Cut(v, ":"); ok {
			derived = append(derived, password)
		}
	}
	var masks []string
	for _, d := range derived {
		if d != "" && d != v {
			masks = append(masks, d)
		}
	}
	if len(masks) > 0 {
		if err := r.Mask(ctx, masks...); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// authorize puts the credential in the headers of req; a credential of the
// query or the path is already in its URL.
func (c *credential) authorize(req *http.Request) {
	if c == nil {
		return
	}
	switch c.kind {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+c.value)
	case "basic":
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.value)))
	case "header":
		req.Header.Set(c.name, c.value)
	}
}

// target returns the URL of the request: the input path under base, with
// the query of the path and of the input query. A path that would leave
// base, by an origin of its own or by .., is refused.
func target(base *url.URL, cred *credential, inputs map[string]any) (*url.URL, error) {
	p, _ := inputs["path"].(string)
	rel, err := url.Parse(p)
	if err != nil || rel.Scheme != "" || rel.Host != "" || rel.User != nil || strings.HasPrefix(p, "//") {
		return nil, invalid(ReasonPathOutsideBaseURL, fmt.Sprintf("path %q is not a path under baseURL; write it relative to baseURL, such as /items/1", p))
	}
	basePath := strings.TrimSuffix(base.Path, "/")
	full := base.Path
	if rel.Path != "" {
		// The path is decoded here, so an encoded .. counts as one.
		joined := basePath + "/" + strings.TrimPrefix(rel.Path, "/")
		full = path.Clean(joined)
		if strings.HasSuffix(joined, "/") && full != "/" {
			full += "/"
		}
		if full != basePath && !strings.HasPrefix(full, basePath+"/") {
			return nil, invalid(ReasonPathOutsideBaseURL, fmt.Sprintf("path %q leaves baseURL", p))
		}
	}
	if cred != nil && cred.kind == "pathSegment" {
		rest := strings.TrimPrefix(strings.TrimPrefix(full, basePath), "/")
		full = basePath + "/" + cred.value
		if rest != "" {
			full += "/" + rest
		}
	}
	u := *base
	u.Path, u.RawPath = full, ""
	q := rel.Query()
	if extra, ok := inputs["query"].(map[string]any); ok {
		for k, v := range extra {
			s, _ := v.(string)
			q.Set(k, s)
		}
	}
	if cred != nil && cred.kind == "query" {
		q.Set(cred.name, cred.value)
	}
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	}
	return &u, nil
}

// newRequest returns the request with the headers and body of inputs. A
// body that is a string is sent as it is; any other as JSON.
func newRequest(ctx context.Context, method string, u *url.URL, inputs map[string]any) (*http.Request, error) {
	var body io.Reader
	contentType := ""
	switch b := inputs["body"].(type) {
	case nil:
	case string:
		body = strings.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return nil, invalid(ReasonInvalidBody, "body cannot be written as JSON: "+err.Error())
		}
		body, contentType = bytes.NewReader(data), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, sdk.Errorf(ReasonRequestFailed, err.Error())
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if headers, ok := inputs["headers"].(map[string]any); ok {
		for k, v := range headers {
			s, _ := v.(string)
			req.Header.Set(k, s)
		}
	}
	return req, nil
}

// requestError returns the error a request that got no response fails
// with.
func requestError(ctx context.Context, err error, host string) error {
	if ctx.Err() != nil {
		return err
	}
	if cv, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return sdk.Errorf(ReasonTLSVerificationFailed, "the TLS certificate of "+host+" could not be verified: "+cv.Err.Error())
	}
	if errors.Is(err, errTooManyRedirects) {
		return sdk.Errorf(ReasonTooManyRedirects, "the request was redirected more than 10 times")
	}
	return sdk.Errorf(ReasonRequestFailed, err.Error())
}
