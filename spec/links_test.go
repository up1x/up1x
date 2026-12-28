package spec_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	// fenced is a block of code, indented or not, which has no links and no headings.
	fenced = regexp.MustCompile("(?ms)^ *```.*?^ *```$")
	// span is code in a line, which has no links.
	span = regexp.MustCompile("`[^`\n]*`")
	// link is what a link leads to.
	link = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	// heading is the text of a heading.
	heading = regexp.MustCompile(`(?m)^#{1,6} +(.*?) *$`)
	// linked is a link in a heading, of which only the text counts.
	linked = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	// dropped is what GitHub leaves out of an anchor.
	dropped = regexp.MustCompile(`[^\p{L}\p{M}\p{N}_ -]`)
)

// anchors returns the anchors that GitHub gives the headings of page.
func anchors(page string) []string {
	var all []string
	seen := map[string]int{}
	for _, h := range heading.FindAllStringSubmatch(fenced.ReplaceAllString(page, ""), -1) {
		text := linked.ReplaceAllString(h[1], "$1")
		a := strings.ReplaceAll(dropped.ReplaceAllString(strings.ToLower(text), ""), " ", "-")
		n := seen[a]
		seen[a]++
		if n > 0 {
			a += "-" + strconv.Itoa(n)
		}
		all = append(all, a)
	}
	return all
}

// broken returns the relative links of the page file that lead to no file, or to no
// heading of it, and how many it has.
func broken(t *testing.T, file string) (bad []string, n int) {
	t.Helper()
	read := func(name string) string {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	text := span.ReplaceAllString(fenced.ReplaceAllString(read(file), ""), "")
	for _, m := range link.FindAllStringSubmatch(text, -1) {
		if strings.Contains(m[1], ":") {
			continue
		}
		n++
		path, anchor, _ := strings.Cut(m[1], "#")
		target := file
		if path != "" {
			target = filepath.Join(filepath.Dir(file), path)
		}
		if _, err := os.Stat(target); err != nil || anchor != "" && !slices.Contains(anchors(read(target)), anchor) {
			bad = append(bad, m[1])
		}
	}
	return bad, n
}

func TestTheLinksOfTheDocumentationLeadSomewhere(t *testing.T) {
	files := []string{"../README.md", "../CONTRIBUTING.md", "../SECURITY.md"}
	for _, dir := range []string{"../docs", "../examples", "../spec", "../plugins", "../sdk"} {
		err := filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && filepath.Ext(name) == ".md" {
				files = append(files, name)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	total := 0
	for _, file := range files {
		bad, n := broken(t, file)
		total += n
		for _, l := range bad {
			t.Errorf("%s: the link %s leads nowhere", file, l)
		}
	}
	t.Logf("%d links in %d files", total, len(files))
	if total < 50 {
		t.Errorf("found %d links only: they are written in another way now", total)
	}
}

func TestABrokenLinkIsFound(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"page.md": "# A page\n[a](other.md) [b](gone.md) [c](other.md#the-kind-command-x) [d](other.md#gone) [`e`](#a-page) [f](#gone)\n" +
			"[g](other.md#again-1) [h](other.md#again-2) [i](https://example.com/gone) `[j](gone)`\n```\n[k](gone)\n```\n",
		"other.md": "# The kind `Command`: [x](y.md)\n## Again\n```sh\n# gone\n```\n## Again\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, n := broken(t, filepath.Join(dir, "page.md"))
	if want := []string{"gone.md", "other.md#gone", "#gone", "other.md#again-2"}; !slices.Equal(got, want) || n != 8 {
		t.Errorf("broken links = %q of %d, want %q of 8", got, n, want)
	}
}
