package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Create makes the folder dir a workspace: it writes content as its entry file,
// up1x.yaml, and nothing else, and returns the path of the file. It never changes an
// entry file that is there, under either of its names. outer is the entry file of the
// workspace that dir was in until then, or empty, which the commands run in dir no
// longer find. The home folder is never a workspace.
func Create(dir string, content []byte) (file, outer string, err error) {
	if dir, err = filepath.Abs(dir); err != nil {
		return "", "", fmt.Errorf("make the workspace: %w", err)
	}
	if isHome(dir) {
		return "", "", homeError(dir)
	}
	for _, name := range entryNames {
		p := filepath.Join(dir, name)
		if _, err := os.Lstat(p); err == nil {
			return "", "", fmt.Errorf("%s is there already, and stays as it is", p)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("make the workspace: %w", err)
		}
	}
	if e, err := search(dir); err == nil {
		outer = filepath.Join(e.Dir, e.Name)
	}
	file = filepath.Join(dir, entryNames[0])
	// Of two that write it at the same time, one fails.
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) //nolint:gosec // others may read what a workspace declares
	if errors.Is(err, fs.ErrExist) {
		return "", "", fmt.Errorf("%s is there already, and stays as it is", file)
	}
	if err != nil {
		return "", "", fmt.Errorf("make the workspace: %w", err)
	}
	_, err = f.Write(content)
	if err := errors.Join(err, f.Close()); err != nil {
		return "", "", errors.Join(fmt.Errorf("write %s: %w", file, err), os.Remove(file))
	}
	return file, outer, nil
}
