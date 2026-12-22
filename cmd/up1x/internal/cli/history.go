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
	if len(f.args) != 1 {
		return usage("usage: up1x history <kind>/<name> [--revision <n>]")
	}
	ref, err := s.target(ctx, f.args[0])
	if err != nil {
		return err
	}
	var raw jsontext.Value
	p := api.GetParams{Ref: ref, Subresource: api.SubHistory, Revision: f.revision}
	if err := s.call(ctx, api.MethodGet, p, &raw); err != nil {
		return err
	}
	if f.output == "" && f.revision != 0 {
		f.output = "yaml"
	}
	if f.output != "" {
		return s.printRaw(raw, f.output)
	}
	var h api.History
	if err := value.Unmarshal(raw, &h); err != nil {
		return err
	}
	rows := [][]string{{"REVISION", "PRINCIPAL", "FIELDMANAGER", "AT"}}
	for _, r := range h.Revisions {
		rows = append(rows, []string{strconv.FormatInt(r.Revision, 10), r.Principal, r.FieldManager, r.At})
	}
	printRows(s.env.Stdout, rows)
	return nil
}

// cmdRevert applies the declared spec of an earlier revision of an object,
// and waits for the Runs of the converge.
func cmdRevert(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 1 || f.revision == 0 {
		return usage("usage: up1x revert <kind>/<name> --to <n> [--save-only]; up1x history <kind>/<name> lists the revisions")
	}
	ref, err := s.target(ctx, f.args[0])
	if err != nil {
		return err
	}
	var res apply.Result
	if err := s.call(ctx, api.MethodRevert, api.RevertParams{Ref: ref, Revision: f.revision, SaveOnly: f.saveOnly}, &res); err != nil {
		return err
	}
	if f.output != "" {
		return s.print(res, f.output)
	}
	printChanges(s, res.Changes)
	return s.awaitAll(ctx, res.Runs, f.wait)
}
