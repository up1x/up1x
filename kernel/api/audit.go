package api

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"time"

	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// auditPage is the size, in bytes, that ends a page of api/audit, well under
// the largest message.
const auditPage = 1 << 20

// AuditParams are the params of api/audit. Those given all select.
type AuditParams struct {
	// Since selects the entries added at that time or later, and Until
	// those added before that time.
	Since time.Time `json:"since,omitzero"`
	Until time.Time `json:"until,omitzero"`
	// Run selects the entries of the Run of that full name.
	Run string `json:"run,omitzero"`
	// Privileged selects the entries of Runs with privilege root.
	Privileged bool `json:"privileged,omitzero"`
	// After is the Next of the page before; zero reads from the start.
	After int64 `json:"after,omitzero"`
}

// Audit is the result of api/audit: a page of the audit log, oldest entry
// first. Only the page after the last entry is empty.
type Audit struct {
	Entries []jsontext.Value `json:"entries"`
	// Next is the After of the next page.
	Next int64 `json:"next"`
}

func (s *Server) audit(ctx context.Context, p AuditParams) (Audit, error) {
	var b bytes.Buffer
	err := s.Store.ExportAudit(ctx, &b, store.AuditFilter{
		Since: p.Since, Until: p.Until, Run: p.Run, Privileged: p.Privileged, After: p.After, MaxBytes: auditPage,
	})
	if err != nil {
		return Audit{}, err
	}
	out := Audit{Entries: []jsontext.Value{}, Next: p.After}
	for line := range bytes.Lines(b.Bytes()) {
		out.Entries = append(out.Entries, jsontext.Value(bytes.TrimSuffix(line, []byte("\n"))))
	}
	if n := len(out.Entries); n > 0 {
		var last store.AuditEntry
		if err := value.Unmarshal(out.Entries[n-1], &last); err != nil {
			return Audit{}, err
		}
		out.Next = last.Seq
	}
	return out, nil
}
