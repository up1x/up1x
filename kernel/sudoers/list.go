package sudoers

import (
	"regexp"
	"slices"
	"strings"
)

var (
	// listTag is a tag before a command in what sudo -l prints, such as
	// NOPASSWD:, and listOption an option, such as CWD=/tmp.
	listTag    = regexp.MustCompile(`^([A-Z_]+):\s*`)
	listOption = regexp.MustCompile(`^[A-Z_]+=\S*\s+`)
)

// PasswordlessAll reports whether listing, what sudo -l prints in English,
// lets the user run every command as root without a password. As for sudo, the
// last rule that is for every command counts.
func PasswordlessAll(listing string) bool {
	found := false
	for line := range strings.Lines(listing) {
		head, commands, _ := strings.Cut(strings.TrimSpace(line), ")")
		if users, ok := strings.CutPrefix(head, "("); !ok || !asRoot(users) {
			continue
		}
		passwordless := false
		for c := range strings.SplitSeq(strings.ReplaceAll(commands, `\,`, ""), ",") {
			c = strings.TrimSpace(c)
			for {
				if opt := listOption.FindString(c); opt != "" {
					c = c[len(opt):]
					continue
				}
				tag := listTag.FindStringSubmatch(c)
				if tag == nil {
					break
				}
				switch tag[1] {
				case "NOPASSWD":
					passwordless = true
				case "PASSWD":
					passwordless = false
				}
				c = c[len(tag[0]):]
			}
			if c == "ALL" {
				found = passwordless
			}
		}
	}
	return found
}

// asRoot reports whether the users of a rule, "<users> : <groups>", hold
// root.
func asRoot(users string) bool {
	users, _, _ = strings.Cut(users, ":")
	return slices.ContainsFunc(strings.Split(users, ","), func(u string) bool {
		u = strings.TrimSpace(u)
		return u == "ALL" || u == "root" || u == "#0"
	})
}
