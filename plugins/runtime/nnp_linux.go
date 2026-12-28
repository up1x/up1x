package runtime

import (
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// start starts cmd with no_new_privs, as a program of a Service runs with
// privilege user. no_new_privs belongs to the thread that sets it, and the
// program inherits it from the thread that starts it: the goroutine never
// unlocks its thread, which so ends with it.
func start(cmd *exec.Cmd) error {
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			errc <- err
			return
		}
		errc <- cmd.Start()
	}()
	return <-errc
}
