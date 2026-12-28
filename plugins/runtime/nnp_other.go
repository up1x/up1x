//go:build !linux

package runtime

import "os/exec"

func start(cmd *exec.Cmd) error { return cmd.Start() }
