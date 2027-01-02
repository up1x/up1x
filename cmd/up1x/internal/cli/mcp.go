package cli

import (
	"context"

	"github.com/up1x/up1x/cmd/up1x/internal/mcp"
	"github.com/up1x/up1x/kernel/principal"
)

// cmdMCP serves the Model Context Protocol on standard input and output,
// as an agent, until standard input ends.
func cmdMCP(ctx context.Context, s *session, f *flags) error {
	s.surface, s.agent = principal.MCP, true
	return mcp.Serve(ctx, s.env.Stdin, s.env.Stdout, mcp.Options{
		Version: s.env.Version, Call: s.call, Kind: s.kind, DescribedKind: s.describedKind, Entry: s.entry.Name, RunName: s.runName, ActionTools: f.actionTools,
		CallerDir: func(ctx context.Context) (string, error) { return s.callerDir(ctx, f) },
	})
}
