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
// interpreter of a script that gives it arg, with path as its PATH: the
// name arg gives, itself when it is an absolute path, or else the first
// file of that name in a folder of path that env can execute, as execvp
// finds it: a regular file, once symbolic links are followed, with at
// least one execute bit. It also returns the files of that name that env
// passes over before it, such as a folder, a file without an execute bit
// or a link that leads nowhere, as one may come to be what env runs. arg
// is one name alone, or -S and a string that env splits at spaces and
// tabs, whose first word that is neither an option nor NAME=value names
// the program. Any other option, PATH=value, which changes where env
// looks for the program, and a string with quotes, escapes, variables,
// control bytes other than spaces and tabs or bytes beyond ASCII, which
// env would read otherwise than as split here, is refused, and so is a
// path that is not absolute.
func envProgram(arg, path string) (program string, passed []string, err error) {
	name, err := envName(arg)
	if err != nil {
		return "", nil, err
	}
	switch {
	case filepath.IsAbs(name):
		return name, nil, nil
	case strings.Contains(name, "/"):
		return "", nil, fmt.Errorf("env is given %q, a path that is not absolute", name)
	}
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return "", nil, err
		}
		info, err := os.Stat(p)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return p, passed, nil
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", nil, err
		}
		passed = append(passed, p)
	}
	return "", nil, fmt.Errorf("env finds no %s in the PATH %s", name, path)
}

// envName returns the name of the program that env runs when it is given
// arg, as envProgram says.
func envName(arg string) (string, error) {
	split, ok := strings.CutPrefix(arg, "-S")
	if !ok {
		split, ok = strings.CutPrefix(arg, "--split-string=")
	}
	words := []string{arg}
	if ok {
		if strings.ContainsAny(split, `"'\$`) {
			return "", fmt.Errorf("env -S is given %q, with quotes, escapes or variables, which are not read here", split)
		}
		// env splits at other control bytes too, such as \r, \v and \f.
		if i := strings.IndexFunc(split, func(r rune) bool { return r != ' ' && r != '\t' && (r < 0x20 || r >= 0x7f) }); i >= 0 {
			return "", fmt.Errorf("env -S is given %q, with the byte %#02x, which env may split at or read otherwise: only printable ASCII, spaces and tabs are read here", split, split[i])
		}
		words = strings.FieldsFunc(split, func(r rune) bool { return r == ' ' || r == '\t' })
	}
	for _, w := range words {
		switch {
		case w == "":
			continue
		case strings.HasPrefix(w, "-"):
			return "", fmt.Errorf("env is given the option %q, which is not read here: only -S is", w)
		case strings.HasPrefix(w, "PATH="):
			return "", fmt.Errorf("env is given %q, which sets the PATH that env looks for the program in, which is not read here", w)
		case ok && strings.Contains(w, "="):
			continue
		case strings.ContainsAny(w, "= \t"):
			return "", fmt.Errorf("env is given %q, which is not the name of a program alone", w)
		}
		return w, nil
	}
	return "", errors.New("env is given no program")
}
