package shebang

const (
	// MaxScripts is the most scripts a program may lead through, one
	// naming the next as its interpreter, as Linux allows.
	MaxScripts = maxScripts
	// LineSize is how much of a script Linux reads for its first line.
	LineSize = lineSize
)

// Read returns the interpreter that the first line of file names when it
// starts with #!, and the one argument that follows it, as Linux takes
// them: the interpreter ends at a space or a tab, and the rest of the line,
// without the spaces and tabs around it, is the argument. Both are "" when
// file is not a script.
func Read(file string) (interp, arg string, err error) { return readShebang(file) }

// EnvProgram returns the path of the program that env runs when a script
// names it as its interpreter with arg, and path is its PATH, and the files
// of that name that env passes over before it.
func EnvProgram(arg, path string) (program string, passed []string, err error) {
	return envProgram(arg, path)
}
