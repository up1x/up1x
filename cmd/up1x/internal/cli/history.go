package cli

import (
	"context"
	"encoding/json/jsontext"
	"strconv"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/value"
)

// cmdHistory lists the revisions of the declared spec of an object, or
// writes one of them, as YAML unless -o says otherwise.
func cmdHistory(ctx context.Context, s *session, f *flags) error {
	ref, err := s.target(ctx, f.args[0])
	if err != nil {
		return err
	}
	s.warnNotLoaded()
	var raw jsontext.Value
	p := api.GetParams{Ref: ref, Subresource: api.SubHistory, Revision: f.revision}
	if err := s.call(ctx, api.MethodGet, p, &raw); err != nil {
		return err
	}
	if f.output != "" || f.revision != 0 {
		return s.printRaw(raw)
	}
	var h api.History
	if err := value.Unmarshal(raw, &h); err != nil {
		return err
	}
	rows := [][]string{{"REVISION", "PRINCIPAL", "FIELDMANAGER", "WHEN"}}
	for _, r := range h.Revisions {
		at := "-"
		if t, ok := timeOf(r.At); ok {
			at = ago(t)
		}
		rows = append(rows, []string{strconv.FormatInt(r.Revision, 10), r.Principal, r.FieldManager, at})
	}
	printRows(s.env.Stdout, rows)
	return nil
}

// cmdRevert applies the declared spec of an earlier revision of an object,
// and waits for the Runs of the converge.
func cmdRevert(ctx context.Context, s *session, f *flags) error {
	return s.answering(ctx, f, func() (*apply.WorkspaceResult, error) { return s.revert(ctx, f) })
}

// revert is cmdRevert, and returns what the API answered.
func (s *session) revert(ctx context.Context, f *flags) (*apply.WorkspaceResult, error) {
	if f.revision == 0 {
		return nil, usage("give the revision to go back to with --to <n>; up1x history %s lists them", f.args[0])
	}
	ref, err := s.target(ctx, f.args[0])
	if err != nil {
		return nil, err
	}
	var res apply.Result
	if err := s.call(ctx, api.MethodRevert, api.RevertParams{Ref: ref, Revision: f.revision, SaveOnly: f.saveOnly}, &res); err != nil {
		return nil, err
	}
	printChanges(s, res.Changes, false)
	return resultOf(res), s.awaitChanges(ctx, res.Runs, res.Changes, f.wait)
}
