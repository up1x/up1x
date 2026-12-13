package main

import "golang.org/x/sys/unix"

const noNewPrivsSupported = true

func setNoNewPrivs() error { return unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) }
