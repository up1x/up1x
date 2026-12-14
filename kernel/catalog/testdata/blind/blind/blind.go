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
	// The secret source is the one official Interface the kernel names,
	// and words such as a connection or an example group are no group.
	_ = "secretsource."
	_ = "close the connection"
	_ = "such as notify.example.com/v1"
	return exec.CommandContext(ctx, "true").Run()
}
