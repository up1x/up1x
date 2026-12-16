package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/up1x/up1x/kernel/internal/fileowner"
)

// ownerOf tells who owns the file at a path. Tests replace it.
var ownerOf = func(_ string, info fs.FileInfo) (int64, bool) { return fileowner.UID(info) }

// maxSocketPath is the longest path of a unix socket, in bytes, that the
// system takes: sun_path holds 104 bytes on macOS and 108 on Linux, the
// final NUL included.
func maxSocketPath() int {
	if runtime.GOOS == "linux" {
		return 107
	}
	return 103
}

// socketName returns the file name of the socket of the workspace whose id
// is id: a short hash of the id, so the path stays within maxSocketPath.
func socketName(id string) string { return workspaceHash(id) + ".sock" }

// workspaceHash returns the first 16 hex digits of the SHA-256 of the
// workspace id.
func workspaceHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:8])
}

// SocketPath returns the path of the socket of the workspace whose id is
// id, creating its folder with mode 0700 when it does not exist: up1x under
// XDG_RUNTIME_DIR, else up1x-<uid> under TMPDIR, else up1x-<uid> under
// /tmp. A variable that is not an absolute path is ignored, and so is a
// folder whose socket path would be too long. The folder must belong to
// the user and be closed to other users.
func SocketPath(id string) (string, error) {
	name := socketName(id)
	uid := strconv.Itoa(os.Getuid())
	var dirs []string
	if x := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(x) {
		dirs = append(dirs, filepath.Join(x, "up1x"))
	}
	if x := os.Getenv("TMPDIR"); filepath.IsAbs(x) {
		dirs = append(dirs, filepath.Join(x, "up1x-"+uid))
	}
	dirs = append(dirs, filepath.Join("/tmp", "up1x-"+uid))
	for _, dir := range dirs {
		p := filepath.Join(dir, name)
		if len(p) > maxSocketPath() {
			continue
		}
		if err := privateDir(dir); err != nil {
			return "", err
		}
		return p, nil
	}
	return "", errors.New("find a folder for the kernel socket: every path is too long")
}

// privateDir creates the folder dir with mode 0700 when it does not exist,
// and checks it with checkDir.
func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) { //nolint:gosec // the user's own runtime folder
		return fmt.Errorf("create the socket folder: %w", err)
	}
	return checkDir(dir)
}

// checkDir returns an error unless dir is a folder, not a symbolic link,
// that belongs to the user and is closed to other users.
func checkDir(dir string) error {
	info, err := os.Lstat(dir) //nolint:gosec // the user's own runtime folder
	if err != nil {
		return fmt.Errorf("check the socket folder: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("socket folder %s is not a folder", dir)
	}
	if uid, ok := ownerOf(dir, info); !ok || uid != int64(os.Getuid()) {
		return fmt.Errorf("socket folder %s belongs to another user", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("socket folder %s is open to other users (mode %04o); run chmod 700 %s", dir, perm, dir)
	}
	return nil
}

// checkSocket returns an error unless p, read from the discovery file, is
// a socket of the user in a folder that checkDir accepts, so a client
// never talks to a socket that someone else could have put there.
func checkSocket(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("kernel socket %q is not an absolute path", p)
	}
	if err := checkDir(filepath.Dir(p)); err != nil {
		return err
	}
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("kernel socket %s is not a socket", p)
	}
	if uid, ok := ownerOf(p, info); !ok || uid != int64(os.Getuid()) {
		return fmt.Errorf("kernel socket %s belongs to another user", p)
	}
	return nil
}
