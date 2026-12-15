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
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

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

var errTooManyRedirects = fmt.Errorf("more than %d redirects", maxRedirects)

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

// sameOrigin reports whether u has the scheme, host and port of base. An
// ASCII host is compared without case; any other only byte for byte, as
// folding case would take two hosts for one that IDNA tells apart.
func sameOrigin(base, u *url.URL) bool {
	if !strings.EqualFold(u.Scheme, base.Scheme) || u.Port() != base.Port() {
		return false
	}
	a, b := u.Hostname(), base.Hostname()
	if isASCII(a) && isASCII(b) {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// credential is the resolved auth of an HttpApi. A nil credential sends
// nothing.
type credential struct {
	kind, name, value string
}

// String keeps the value out of anything that prints a credential.
func (c *credential) String() string { return "[REDACTED]" }

// LogValue keeps the value out of logs.
func (c *credential) LogValue() slog.Value { return slog.StringValue("[REDACTED]") }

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

// scheme matches a path that starts with a scheme and an authority, as an
// absolute URL does.
var scheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// target returns the URL of the request: the input path under base, with
// the query of the path and the input query after it. A path that would
// leave base, by an origin of its own or by .., also once decoded, is
// refused. The path is sent as it is escaped, so %2F stays within its
// segment.
func target(base *url.URL, cred *credential, inputs map[string]any) (*url.URL, error) {
	p, _ := inputs["path"].(string)
	rawPath, rawQuery, _ := strings.Cut(p, "?")
	rawPath, _, _ = strings.Cut(rawPath, "#")
	rawQuery, _, _ = strings.Cut(rawQuery, "#")
	if strings.HasPrefix(p, "//") || scheme.MatchString(p) {
		return nil, invalid(ReasonPathOutsideBaseURL, fmt.Sprintf("path %q is not a path under baseURL; write it relative to baseURL, such as /items/1", p))
	}
	if _, err := url.PathUnescape(rawPath); err != nil {
		return nil, invalid(ReasonPathOutsideBaseURL, fmt.Sprintf("path %q is not a valid escaped path", p))
	}
	var segs []string
	if cred != nil && cred.kind == "pathSegment" {
		segs = append(segs, url.PathEscape(cred.value))
	}
	fixed := len(segs)
	parts := strings.Split(strings.TrimPrefix(rawPath, "/"), "/")
	for i, raw := range parts {
		dec, _ := url.PathUnescape(raw)
		switch {
		case dec == "." || (dec == "" && i < len(parts)-1):
		case dec == "..":
			if len(segs) == fixed {
				return nil, invalid(ReasonPathOutsideBaseURL, fmt.Sprintf("path %q leaves baseURL", p))
			}
			segs = segs[:len(segs)-1]
		default:
			segs = append(segs, escapeSegment(raw, dec))
		}
	}
	escaped := base.EscapedPath()
	if rawPath == "" {
		// No path is baseURL itself.
		segs = segs[:len(segs)-1]
	}
	if len(segs) > 0 {
		escaped = strings.TrimSuffix(escaped, "/") + "/" + strings.Join(segs, "/")
	}
	u := *base
	u.RawPath = escaped
	var err error
	if u.Path, err = url.PathUnescape(escaped); err != nil {
		return nil, invalid(ReasonPathOutsideBaseURL, fmt.Sprintf("path %q is not a valid escaped path", p))
	}
	// A server may decode the path, %2F as /, before it resolves .., so
	// the path as sent, once decoded, must stay under baseURL too.
	basePath := strings.TrimSuffix(base.Path, "/")
	if clean := path.Clean("/" + u.Path); clean != basePath && !strings.HasPrefix(clean, basePath+"/") {
		return nil, invalid(ReasonPathOutsideBaseURL, fmt.Sprintf("path %q leaves baseURL", p))
	}
	extra := url.Values{}
	if q, ok := inputs["query"].(map[string]any); ok {
		for k, v := range q {
			s, _ := v.(string)
			extra.Set(k, s)
		}
	}
	if cred != nil && cred.kind == "query" {
		extra.Set(cred.name, cred.value)
	}
	u.RawQuery = rawQuery
	if e := extra.Encode(); e != "" {
		if u.RawQuery != "" {
			u.RawQuery += "&"
		}
		u.RawQuery += e
	}
	return &u, nil
}

// escapeSegment returns raw, a segment of a path as written, when it is
// validly escaped, and otherwise dec, its decoded form, escaped.
func escapeSegment(raw, dec string) string {
	if (&url.URL{Path: dec, RawPath: raw}).EscapedPath() == raw {
		return raw
	}
	return url.PathEscape(dec)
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
		return sdk.Errorf(ReasonTooManyRedirects, fmt.Sprintf("the request was redirected more than %d times", maxRedirects))
	}
	// The URL of the request, which may hold the credential, stays out of
	// the message.
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return sdk.Errorf(ReasonRequestFailed, fmt.Sprintf("%s %s: %v", ue.Op, host, ue.Err))
	}
	return sdk.Errorf(ReasonRequestFailed, err.Error())
}
