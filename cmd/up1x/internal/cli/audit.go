package cli

import (
	"context"
	"fmt"

	"github.com/up1x/up1x/kernel/api"
)

// cmdAudit writes the entries of the audit log that the flags select as JSON
// Lines, a page at a time.
func cmdAudit(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 1 || f.args[0] != "export" || f.output != "" {
		return usage("usage: up1x audit export [--since <time>] [--until <time>] [--run <run>] [--privileged]; it always writes JSON Lines and takes no -o")
	}
	p := api.AuditParams{Since: f.since, Until: f.until, Privileged: f.privileged}
	if f.run != "" {
		var err error
		if p.Run, err = s.runName(ctx, f.run); err != nil {
			return err
		}
	}
	for {
		var page api.Audit
		if err := s.call(ctx, api.MethodAudit, p, &page); err != nil {
			return err
		}
		if len(page.Entries) == 0 {
			return nil
		}
		for _, e := range page.Entries {
			// An export that was cut short must not look complete.
			if _, err := fmt.Fprintf(s.env.Stdout, "%s\n", e); err != nil {
				return fmt.Errorf("write the export: %w", err)
			}
		}
		p.After = page.Next
	}
}
