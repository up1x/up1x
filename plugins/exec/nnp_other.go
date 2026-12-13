//go:build !linux

package main

import "errors"

const noNewPrivsSupported = false

func setNoNewPrivs() error { return errors.ErrUnsupported }
