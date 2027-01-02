package mcp

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
)

// Resources are named up1x://objects/<group>/<version>/<Kind>/<name> and
// up1x://schemas/<group>/<version>/<Kind>.
const (
	objectsURI = "up1x://objects/"
	schemasURI = "up1x://schemas/"

	mimeJSON   = "application/json"
	mimeSchema = "application/schema+json"
)

// resourcePage is how many resources a page of the list holds.
const resourcePage = 100

var resourceTemplates = []any{
	map[string]any{
		"uriTemplate": objectsURI + "{group}/{version}/{kind}/{name}", "name": "object",
		"description": "An object of an installed kind.", "mimeType": mimeJSON,
	},
	map[string]any{
		"uriTemplate": schemasURI + "{group}/{version}/{kind}", "name": "schema",
		"description": "The JSON Schemas of the objects of an installed kind.", "mimeType": mimeSchema,
	},
}

// listResources lists the schema of each kind and its objects. Runs and
// Inputs, which every call may add to, are read but not listed. The cursor is
// the kind to go on with, by its place, and the continue of its objects.
func (s *server) listResources(ctx context.Context, params map[string]any) (map[string]any, error) {
	var d api.Discovery
	if err := s.Call(ctx, api.MethodDiscover, nil, &d); err != nil {
		return nil, err
	}
	if err := d.Installed(); err != nil {
		return nil, err
	}
	next, cont := 0, ""
	if c, ok := params["cursor"]; ok {
		text, _ := c.(string)
		place, rest, ok := strings.Cut(text, ":")
		n, err := strconv.Atoi(place)
		if !ok || err != nil || n < 0 || n >= len(d.Kinds) {
			return nil, invalid("the cursor is not one that resources/list gave")
		}
		next, cont = n, rest
	}
	out := []any{}
	for ; next < len(d.Kinds) && len(out) < resourcePage; next++ {
		k := d.Kinds[next]
		at := k.APIVersion + "/" + k.Names.Kind
		if cont == "" {
			out = append(out, map[string]any{"uri": schemasURI + at, "name": "schema of " + k.Names.Kind, "mimeType": mimeSchema})
		}
		if k.Abstract || k.APIVersion == kinds.APIVersion && (k.Names.Kind == kinds.Run || k.Names.Kind == kinds.Input) {
			continue
		}
		var page api.List
		// A page holds at least one object, so that each page goes on.
		p := api.ListParams{APIVersion: k.APIVersion, Kind: k.Names.Kind, Limit: max(resourcePage-len(out), 1), Continue: cont}
		if err := s.Call(ctx, api.MethodList, p, &page); err != nil {
			return nil, err
		}
		for _, o := range page.Items {
			out = append(out, map[string]any{
				"uri": objectsURI + at + "/" + url.PathEscape(o.Metadata.Name), "name": k.Names.Kind + "/" + o.Metadata.Name, "mimeType": mimeJSON,
			})
		}
		if cont = page.Continue; cont != "" {
			break
		}
	}
	res := map[string]any{"resources": out}
	if next < len(d.Kinds) {
		res["nextCursor"] = strconv.Itoa(next) + ":" + cont
	}
	return res, nil
}

func (s *server) readResource(ctx context.Context, params map[string]any) (map[string]any, error) {
	uri, _ := params["uri"].(string)
	v, mime, err := s.resource(ctx, uri)
	switch jsonrpc.CodeOf(err) {
	case jsonrpc.CodeNotFound, jsonrpc.CodeInvalidParams:
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Resource not found", Raw: map[string]any{"uri": uri}}
	default:
	}
	if err != nil {
		return nil, err
	}
	body, err := encode(v)
	if err != nil {
		return nil, err
	}
	return map[string]any{"contents": []any{map[string]any{"uri": uri, "mimeType": mime, "text": body}}}, nil
}

// resource returns what uri names, and its media type.
func (s *server) resource(ctx context.Context, uri string) (any, string, error) {
	path, object := strings.CutPrefix(uri, objectsURI)
	if !object {
		var ok bool
		if path, ok = strings.CutPrefix(uri, schemasURI); !ok {
			return nil, "", invalid("not a URI of this server")
		}
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		var err error
		if parts[i], err = url.PathUnescape(p); err != nil {
			return nil, "", invalid(err.Error())
		}
	}
	switch {
	case object && len(parts) == 4:
		v, err := s.read(ctx, api.GetParams{APIVersion: parts[0] + "/" + parts[1], Kind: parts[2], Name: parts[3]})
		return v, mimeJSON, err
	case !object && len(parts) == 3:
		var doc api.Schema
		if err := s.Call(ctx, api.MethodSchema, api.SchemaParams{APIVersion: parts[0] + "/" + parts[1], Kind: parts[2]}, &doc); err != nil {
			return nil, "", err
		}
		v, err := toValue(doc)
		if err == nil && doc.Object == nil {
			v = markSchema(v)
		}
		return v, mimeSchema, err
	}
	return nil, "", invalid("not a URI of this server")
}
