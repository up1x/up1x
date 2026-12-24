package files

import (
	"path"
	"strings"
)

// The files whose patterns leave files out of the snapshot of a folder.
// Both follow the rules of gitignore; in one folder the patterns of
// .up1xignore come after those of .gitignore, so they win.
var ignoreFiles = []string{".gitignore", ".up1xignore"}

// pattern is one line of an ignore file.
type pattern struct {
	// base is the folder of the ignore file, relative to the workspace,
	// "." at its root.
	base    string
	negate  bool
	dirOnly bool
	// segs are the segments of the pattern, split at "/". A pattern that
	// matches at any depth below base starts with "**".
	segs []string
}

// parseIgnore returns the patterns of the ignore file in the folder base
// that holds data.
func parseIgnore(base string, data []byte) []pattern {
	var out []pattern
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		line = trimTrailingSpaces(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := pattern{base: base}
		switch {
		case strings.HasPrefix(line, "!"):
			p.negate, line = true, line[1:]
		case strings.HasPrefix(line, `\!`), strings.HasPrefix(line, `\#`):
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			p.dirOnly, line = true, strings.TrimRight(line, "/")
		}
		if line == "" || strings.HasSuffix(line, `\`) && !strings.HasSuffix(line, `\\`) {
			// A pattern of slashes alone, or one that ends in a lone
			// backslash, never matches.
			continue
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		p.segs = strings.Split(line, "/")
		if !anchored {
			p.segs = append([]string{"**"}, p.segs...)
		}
		out = append(out, p)
	}
	return out
}

// trimTrailingSpaces removes the spaces at the end of line, except one
// that a backslash quotes.
func trimTrailingSpaces(line string) string {
	for strings.HasSuffix(line, " ") {
		rest := line[:len(line)-1]
		if strings.HasSuffix(rest, `\`) && !strings.HasSuffix(rest, `\\`) {
			return rest[:len(rest)-1] + " "
		}
		line = rest
	}
	return line
}

// match reports whether p matches the path rel, relative to the workspace,
// of a folder when dir is set.
func (p pattern) match(rel string, dir bool) bool {
	if p.dirOnly && !dir {
		return false
	}
	if p.base != "." {
		if !strings.HasPrefix(rel, p.base+"/") {
			return false
		}
		rel = rel[len(p.base)+1:]
	}
	return matchSegs(p.segs, strings.Split(rel, "/"))
}

// whole reports whether p names the folder dir, relative to the workspace, and
// ignores it as a whole: it matches dir itself, or does without the segments "*"
// and "**" at its end, as dist/*, dist/** and dist/**/* do for dist, and the last
// segment before those is a name. One that ends in a wildcard, such as * or d*,
// says nothing of dir: it is meant for whatever it matches.
func (p pattern) whole(dir string) bool {
	for i := len(p.segs) - 1; ; i-- {
		if i < 0 {
			return false
		}
		if p.segs[i] == "*" || p.segs[i] == "**" {
			continue
		}
		if strings.ContainsAny(p.segs[i], "*?[") {
			return false
		}
		break
	}
	for !p.negate {
		if p.match(dir, true) {
			return true
		}
		n := len(p.segs) - 1
		// One for folders only, such as dist/*/, leaves the files in dir.
		if n < 0 || p.dirOnly || (p.segs[n] != "*" && p.segs[n] != "**") {
			return false
		}
		p.segs = p.segs[:n]
	}
	return false
}

// matchSegs matches the segments of a path against those of a pattern: "**"
// matches any number of segments, and a trailing "**" at least one.
func matchSegs(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		if len(pat) == 1 {
			return len(segs) > 0
		}
		for i := 0; i <= len(segs); i++ {
			if matchSegs(pat[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(glob(pat[0]), segs[0])
	return err == nil && ok && matchSegs(pat[1:], segs[1:])
}

// glob returns a segment of a gitignore pattern as path.Match writes it: a
// bracket expression may start with "!" as well as "^".
func glob(seg string) string {
	return strings.ReplaceAll(seg, "[!", "[^")
}

// ignored reports whether the path rel, relative to the workspace, of a
// folder when dir is set, is ignored by pats, the patterns of the ignore
// files of its folders from the root down. The last pattern that matches
// decides.
func ignored(pats []pattern, rel string, dir bool) bool {
	out := false
	for _, p := range pats {
		if p.match(rel, dir) {
			out = !p.negate
		}
	}
	return out
}
