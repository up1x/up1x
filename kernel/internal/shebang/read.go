package shebang

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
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
