package principal

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
)

// ErrRoot reports a kernel started as root.
var ErrRoot = errors.New("the kernel does not run as root: run up1x without sudo; actions that need root ask for it themselves")

// Owner returns the name of the owner in local mode: the operating system
// user the kernel runs as. It refuses root.
func Owner() (string, error) {
	return ownerOf(os.Getuid())
}

func ownerOf(uid int) (string, error) {
	if uid == 0 {
		return "", ErrRoot
	}
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return "", fmt.Errorf("look up user %d: %w", uid, err)
	}
	return u.Username, nil
}
