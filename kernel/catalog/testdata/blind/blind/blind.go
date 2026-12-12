package blind

import (
	"context"
	"os/exec"
)

// secret has a source, a field of a kernel kind.
type secret struct {
	Source string `json:"source"`
}

func run(ctx context.Context) error {
	host := "localhost"
	_ = host
	return exec.CommandContext(ctx, "true").Run()
}
