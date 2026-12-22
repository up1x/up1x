package run

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"strconv"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// The fields of a plan that carry content the kernel keeps as blobs.
const (
	// planRefField holds what the plugin can run exactly as planned. Its
	// content is always sensitive.
	planRefField = "planRef"
	// planBlobsField holds other content of the plan, each marked
	// sensitive or not.
	planBlobsField = "blobs"
)

// ReasonBlobNotGiven refuses blob/get of a digest the Run was not given.
const ReasonBlobNotGiven = "BlobNotGiven"

// Plan is the plan of a dry run as the kernel keeps it. Doc is the plan,
// masked, with the content of its planRef and blobs replaced by their
// addresses. Keep keeps the content for the Run.
type Plan struct {
	Doc map[string]any
	// owner is the UID of the Run the plan is for.
	owner string
	blobs []planBlob
	// sealer seals the sensitive content; it is nil when there is none.
	sealer *secret.Sealer
}

// planBlob is content of a plan, and where it goes in it.
type planBlob struct {
	content   []byte
	sensitive bool
	addr      store.Blob
}

// sensitive reports whether p has content the kernel keeps sealed.
func (p *Plan) sensitive() bool {
	for _, b := range p.blobs {
		if b.sensitive {
			return true
		}
	}
	return false
}

// ApprovedPlanDigest returns the digest of the planRef of the plan doc, as
// the kernel keeps it, or "" when it has none.
func ApprovedPlanDigest(doc map[string]any) string {
	ref, _ := doc[planRefField].(map[string]any)
	d, _ := ref["digest"].(string)
	return d
}

// approvedPlan returns the digest of the planRef of the plan that the
// approvals of c, all satisfied, were given for, or "" when there is none. It
// reads every Input of c, as its obligations are only what it asked for last,
// such as a password: by name, <run>-<index> from 0 on, since a list by label
// reads the Inputs of every Run.
func approvedPlan(ctx context.Context, tx *store.Tx, c Created) (string, error) {
	for i := 0; ; i++ {
		rec, err := tx.Get(ctx, inputKey(c.Record.Object.Metadata.Name+"-"+strconv.Itoa(i)))
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("read the approvals: %w", err)
		}
		in, err := decodeInput(rec)
		if err != nil {
			return "", err
		}
		if in.Spec.Type != kinds.InputApproval || in.Status.Phase != kinds.InputSatisfied {
			continue
		}
		if d := ApprovedPlanDigest(in.Spec.Plan); d != "" {
			return d, nil
		}
	}
}

// holdsSecret reports whether content holds a value the masker m masks,
// in any form it knows, as a whole or within a line.
func holdsSecret(m *secret.Masker, content []byte) bool {
	s := string(content)
	return m.String(s) != s || m.Text(s) != s
}

// splitPlan takes the content of the planRef and blobs out of plan, a plan
// that fits its schema, and returns the rest and the content. The rest
// can then be masked without touching the content.
func splitPlan(plan map[string]any) (map[string]any, []planBlob, error) {
	rest := maps.Clone(plan)
	delete(rest, planRefField)
	delete(rest, planBlobsField)
	var out []planBlob
	if ref, ok := plan[planRefField].(map[string]any); ok {
		b, err := decodeBlob(ref, planRefField)
		if err != nil {
			return nil, nil, err
		}
		b.sensitive = true
		out = append(out, b)
	}
	list, _ := plan[planBlobsField].([]any)
	for i, v := range list {
		m, _ := v.(map[string]any)
		b, err := decodeBlob(m, fmt.Sprintf("%s[%d]", planBlobsField, i))
		if err != nil {
			return nil, nil, err
		}
		b.sensitive, _ = m["sensitive"].(bool)
		out = append(out, b)
	}
	return rest, out, nil
}

// decodeBlob reads the base64 content of the blob m of a plan, at where.
func decodeBlob(m map[string]any, where string) (planBlob, error) {
	s, _ := m["data"].(string)
	content, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return planBlob{}, errorf(CodeInvalidInput, ReasonInvalidPlan, "the data of %s of the plan is not base64: %v", where, err)
	}
	return planBlob{content: content, addr: secret.BlobDigest(content)}, nil
}

// joinPlan puts the addresses of blobs back into rest, where splitPlan
// took their content from.
func joinPlan(rest map[string]any, blobs []planBlob, hadRef bool) map[string]any {
	if len(blobs) == 0 {
		return rest
	}
	out := maps.Clone(rest)
	if out == nil {
		out = map[string]any{}
	}
	if hadRef {
		out[planRefField] = map[string]any{"digest": blobs[0].addr.Digest, "size": blobs[0].addr.Size}
		blobs = blobs[1:]
	}
	if len(blobs) > 0 {
		list := make([]any, 0, len(blobs))
		for _, b := range blobs {
			list = append(list, map[string]any{"digest": b.addr.Digest, "size": b.addr.Size, "sensitive": b.sensitive})
		}
		out[planBlobsField] = list
	}
	return out
}

// Keep keeps the content of the plan within tx for its Run: sensitive
// content sealed, the rest as plain blobs the Run refers to. With
// plainOnly, sensitive content is not kept at all, as for a Run that ends
// with the plan.
func (p *Plan) Keep(ctx context.Context, tx *store.Tx, plainOnly bool) error {
	if p == nil {
		return nil
	}
	for _, b := range p.blobs {
		switch {
		case b.sensitive && plainOnly:
			continue
		case b.sensitive:
			if p.sealer == nil {
				return errors.New("keep a sensitive blob of the plan: no sealer")
			}
			if _, err := p.sealer.PutBlob(ctx, tx, p.owner, b.content); err != nil {
				return fmt.Errorf("keep the plan: %w", err)
			}
		default:
			if _, err := tx.PutBlob(ctx, bytes.NewReader(b.content)); err != nil {
				return fmt.Errorf("keep the plan: %w", err)
			}
			if err := tx.AddBlobRef(ctx, p.owner, b.addr.Digest); err != nil {
				return fmt.Errorf("keep the plan: %w", err)
			}
		}
	}
	return nil
}

// getBlob answers blob/get: a part of a blob the Run of the token wrote,
// such as the planRef it was approved with. Any other digest is refused
// before a byte of it is read.
func (iv *Invoker) getBlob(ctx context.Context, inst *plugin.Instance, p plugin.BlobGetParams) (any, error) {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return nil, err
	}
	if p.Length == 0 {
		p.Length = store.MaxBlobRead
	}
	if p.Offset < 0 || p.Length < 0 || p.Length > store.MaxBlobRead {
		return nil, jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams",
			fmt.Sprintf("offset must not be negative, and length must be between 0 and %d", store.MaxBlobRead))
	}
	notGiven := jsonrpc.NewError(jsonrpc.CodeDenied, ReasonBlobNotGiven,
		fmt.Sprintf("blob %s was not given to run %s", p.Digest, b.run))
	if p.Digest == "" {
		return nil, notGiven
	}
	if addr, ok, err := iv.opts.Store.HasBlobRef(ctx, b.runUID, p.Digest); err != nil {
		return nil, fmt.Errorf("blob/get of run %s: %w", b.run, err)
	} else if ok {
		if p.Offset > addr.Size {
			return nil, offsetPastEnd(p.Offset, addr.Size)
		}
		data, err := iv.opts.Store.GetBlob(ctx, p.Digest, p.Offset, p.Length)
		if err != nil {
			return nil, fmt.Errorf("blob/get of run %s: %w", b.run, err)
		}
		return plugin.BlobGetResult{Data: base64.StdEncoding.EncodeToString(data), Size: addr.Size}, nil
	}
	reader, ok := iv.opts.Secrets.(interface {
		ReadBlob(ctx context.Context, owner, digest string) ([]byte, error)
	})
	if !ok || reader == nil {
		return nil, notGiven
	}
	content, err := reader.ReadBlob(ctx, b.runUID, p.Digest)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notGiven
	}
	if err != nil {
		return nil, fmt.Errorf("blob/get of run %s: %w", b.run, err)
	}
	size := int64(len(content))
	if p.Offset > size {
		return nil, offsetPastEnd(p.Offset, size)
	}
	part := content[p.Offset:min(p.Offset+p.Length, size)]
	return plugin.BlobGetResult{Data: base64.StdEncoding.EncodeToString(part), Size: size}, nil
}

// offsetPastEnd refuses blob/get from an offset past the end of a blob of
// size bytes.
func offsetPastEnd(offset, size int64) error {
	return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams",
		fmt.Sprintf("offset %d is past the end of the blob at %d", offset, size))
}
