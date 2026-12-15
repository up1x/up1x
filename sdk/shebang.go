// This file is a copy of kernel/internal/shebang/read.go, as the SDK does
// not import the kernel; a test keeps the two the same.

package sdk

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// maxScripts is the most scripts a program may lead through, one
	// naming the next as its interpreter, as Linux allows.
	maxScripts = 4
	// lineSize is how much of a script Linux reads for its first line.
	lineSize = 256
)

// readShebang returns the interpreter that the first line of file names
// when it starts with #!, and the one argument that follows it, as Linux
// takes them, or "" and "" when file is not a script.
func readShebang(file string) (interp, arg string, err error) {
	f, err := os.Open(file) //nolint:gosec // only the first line is read, to check the program
	if err != nil {
		return "", "", err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, lineSize)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", "", err
	}
	line, ok := bytes.CutPrefix(buf[:n], []byte("#!"))
	if !ok {
		return "", "", nil
	}
	line, _, found := bytes.Cut(line, []byte("\n"))
	if !found && n == lineSize {
		return "", "", fmt.Errorf("its first line is longer than %d bytes", lineSize)
	}
	// Linux takes the interpreter up to a space or a tab, and the rest as
	// one argument.
	line = bytes.Trim(line, " \t")
	end := bytes.IndexAny(line, " \t")
	if end < 0 {
		end = len(line)
	}
	if end == 0 {
		return "", "", errors.New("its first line names no interpreter")
	}
	return string(line[:end]), string(bytes.TrimLeft(line[end:], " \t")), nil
}

// envProgram returns the path of the program that env runs as the
// interpreter of a script that gives it arg, with path as its PATH: arg
// itself when it is an absolute path, or else the first file named arg in
// a folder of path, a link that leads nowhere included, as one may come to
// lead somewhere. What env would read otherwise than as the name of a
// program, such as an option, a variable or more than one word, is
// refused, and so is a path that is not absolute.
func envProgram(arg, path string) (string, error) {
	switch {
	case arg == "":
		return "", errors.New("env is given no program")
	case strings.HasPrefix(arg, "-"), strings.ContainsAny(arg, "= \t"):
		return "", fmt.Errorf("env is given %q, which is not the name of a program alone", arg)
	case filepath.IsAbs(arg):
		return arg, nil
	case strings.Contains(arg, "/"):
		return "", fmt.Errorf("env is given %q, a path that is not absolute", arg)
	}
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, arg)
		_, err := os.Lstat(p)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("env finds no %s in the PATH %s", arg, path)
}
