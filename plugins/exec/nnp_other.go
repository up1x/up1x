//go:build !linux

package exec

import "errors"

const noNewPrivsSupported = false

func setNoNewPrivs() error { return errors.ErrUnsupported }
