package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/up1x/up1x/sdk"
)

// maxBody is the largest response body the outputs hold.
const maxBody = 1 << 20

// pointerToken escapes a member name as a token of a JSON Pointer.
var pointerToken = strings.NewReplacer("~", "~0", "/", "~1")

// maxSafeInteger is the largest magnitude a number of the outputs may
// have; beyond it a 64-bit float does not hold every integer.
const maxSafeInteger = 1<<53 - 1

// responseOutputs returns the outputs {status, headers, body} of resp.
func responseOutputs(r *sdk.Request, method string, resp *http.Response) (map[string]any, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, sdk.Errorf(ReasonRequestFailed, fmt.Sprintf("read the response of %s: %v; the request was sent and may have had its effect", method, err))
	}
	if len(data) > maxBody {
		return nil, sdk.Errorf(ReasonResponseTooLarge, fmt.Sprintf("the response of %s is larger than %d MiB; the request was sent and may have had its effect", method, maxBody>>20))
	}
	headers := map[string]any{}
	for k, vs := range resp.Header {
		headers[strings.ToLower(k)] = strings.Join(vs, ", ")
	}
	out := map[string]any{"status": resp.StatusCode, "headers": headers}
	if len(data) > 0 {
		body, err := bodyValue(r, resp.Header.Get("Content-Type"), data)
		if err != nil {
			return nil, err
		}
		out["body"] = body
	}
	return out, nil
}

// bodyValue returns the body of a response: decoded when its content type
// is JSON and it is valid JSON, otherwise as text. A number of the JSON that
// the outputs cannot hold exactly becomes a string, and the log says so.
func bodyValue(r *sdk.Request, contentType string, data []byte) (any, error) {
	if !isJSON(contentType) {
		return string(data), nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || !errors.Is(dec.Decode(new(any)), io.EOF) {
		return string(data), nil
	}
	var changed []string
	v = exactNumbers(v, "", &changed)
	for _, c := range changed {
		if err := r.Log("stderr", c+"\n"); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func isJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mt == "application/json" || strings.HasSuffix(mt, "+json"))
}

// exactNumbers replaces each number of v that is not exact (see exact) with
// its text, and adds a line for it to changed. ptr is the JSON Pointer of v.
func exactNumbers(v any, ptr string, changed *[]string) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = exactNumbers(e, ptr+"/"+pointerToken.Replace(k), changed)
		}
	case []any:
		for i, e := range x {
			x[i] = exactNumbers(e, ptr+"/"+strconv.Itoa(i), changed)
		}
	case json.Number:
		if !exact(string(x)) {
			*changed = append(*changed, fmt.Sprintf("the number %s at %s of the body cannot be held exactly; it is written as a string", x, pointerOrRoot(ptr)))
			return string(x)
		}
	}
	return v
}

func pointerOrRoot(ptr string) string {
	if ptr == "" {
		return "the root"
	}
	return ptr
}

// exact reports whether the JSON number text keeps its value as a 64-bit
// float, written in its shortest form, and its magnitude is at most
// maxSafeInteger.
func exact(text string) bool {
	f, err := strconv.ParseFloat(text, 64)
	if err != nil || math.Abs(f) > maxSafeInteger {
		return false
	}
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		// A huge exponent would make the exact value costly to compute.
		if e, err := strconv.Atoi(text[i+1:]); err != nil || e < -400 || e > 400 {
			return false
		}
	}
	written, ok1 := new(big.Rat).SetString(text)
	kept, ok2 := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
	return ok1 && ok2 && written.Cmp(kept) == 0
}
