package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/internal/rootfile"
)

// Files of the kernel in the store folder.
const (
	// InfoFile is the discovery file of the kernel.
	InfoFile = "kernel.json"
	// LockFile is held by the kernel of the store while it runs.
	LockFile = "kernel.lock"
	// LogFile receives what a kernel started by a client writes.
	LogFile = "kernel.log"
)

// Info is the content of the discovery file.
type Info struct {
	// Socket is the path of the socket the kernel listens on.
	Socket string `json:"socket"`
	// PID is the process id of the kernel.
	PID int `json:"pid"`
	// Version is the version of the kernel.
	Version string `json:"version"`
	// Server is true for the kernel of a server, and Address then where it
	// listens on the network.
	Server  bool   `json:"server,omitempty"`
	Address string `json:"address,omitempty"`
}

// ReadInfo returns the discovery file in the store folder dir, and whether
// there is one.
func ReadInfo(dir string) (Info, bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Info{}, false, fmt.Errorf("open the store folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	data, err := rootfile.Read(root, InfoFile)
	if errors.Is(err, fs.ErrNotExist) {
		return Info{}, false, nil
	}
	if err != nil {
		return Info{}, false, fmt.Errorf("read %s: %w", filepath.Join(dir, InfoFile), err)
	}
	var in Info
	if err := json.Unmarshal(data, &in); err != nil {
		return Info{}, false, fmt.Errorf("read %s: %w", filepath.Join(dir, InfoFile), err)
	}
	return in, true, nil
}

func writeInfo(dir string, in Info) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the store folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := atomicfile.Write(root, InfoFile, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Join(dir, InfoFile), err)
	}
	return nil
}

// ErrRunning reports that another kernel holds the store.
var ErrRunning = errors.New("another kernel holds the store")

// lockStore takes the lock file of the store folder dir, or returns
// ErrRunning when another process holds it. Closing the file releases it.
func lockStore(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, LockFile), os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // a fixed name in the store folder
	if err != nil {
		return nil, fmt.Errorf("open the kernel lock: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrRunning
		}
		return nil, fmt.Errorf("take the kernel lock: %w", err)
	}
	return f, nil
}

// serviceLockWait is how long a kernel service waits for the lock of the
// store: a client that waits for the service takes the lock for a moment
// to see whether a kernel holds it.
const serviceLockWait = 2 * time.Second

// takeLock takes the lock of the store folder dir as lockStore does; for a
// kernel service, it tries again for up to serviceLockWait while another
// process holds it.
func takeLock(ctx context.Context, dir string, service bool) (*os.File, error) {
	deadline := time.Now()
	if service {
		deadline = deadline.Add(serviceLockWait)
	}
	for {
		f, err := lockStore(dir)
		if !errors.Is(err, ErrRunning) || time.Now().After(deadline) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(10 * time.Millisecond):
		}
	}
}
