package principal

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
)

// EnvAllowRoot is the environment variable that lets the kernel run as
// root when it is 1, as allowRoot in the configuration of the user does.
// Nothing in a workspace can set either.
const EnvAllowRoot = "UP1X_ALLOW_ROOT"

// ErrRoot reports a kernel started as root without leave to run as root.
var ErrRoot = errors.New("the kernel does not run as root: run up1x without sudo; actions that need root ask for it themselves")

// AllowRoot reports whether the value of EnvAllowRoot lets the kernel run
// as root. Only 1 does.
func AllowRoot(env string) bool { return env == "1" }

// Owner returns the name of the owner in local mode: the operating system
// user the kernel runs as. It refuses root unless allowRoot is set; root
// is then the owner.
func Owner(allowRoot bool) (string, error) {
	return ownerOf(os.Getuid(), allowRoot)
}

func ownerOf(uid int, allowRoot bool) (string, error) {
	if uid == 0 && !allowRoot {
		return "", ErrRoot
	}
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return "", fmt.Errorf("look up user %d: %w", uid, err)
	}
	return u.Username, nil
}
