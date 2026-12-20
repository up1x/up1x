//go:build !linux

package main

import "os/exec"

func start(cmd *exec.Cmd) error { return cmd.Start() }
