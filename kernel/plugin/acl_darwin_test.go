package plugin

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAnACLThatAllowsWhatTheModeRefusesIsRefused(t *testing.T) {
	dir := t.TempDir()
	for name, entry := range map[string]string{
		"plain": "", "denies": "everyone deny write", "allows": "everyone allow write", "folder": "staff allow add_file",
	} {
		p := filepath.Join(dir, name)
		var err error
		if name == "folder" {
			err = os.Mkdir(p, 0o755)
		} else {
			err = os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
		if entry != "" {
			if out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", entry, p).CombinedOutput(); err != nil {
				t.Fatalf("chmod +a %q: %v: %s", entry, err, out)
			}
		}
		err = aclGrants(p)
		if want := name == "allows" || name == "folder"; (err != nil) != want {
			t.Errorf("%s: aclGrants = %v, want an error %t", name, err, want)
		}
	}
}

// filesec returns what getattrlist writes for a list of entries of kinds,
// at the offset off from the reference, with the length n, 0 for the
// right one, and the count of entries count, -1 for the right one.
func filesec(kinds []uint32, off int32, n, count int) []byte {
	sec := binary.LittleEndian.AppendUint32(nil, kauthFilesecMagic)
	sec = append(sec, make([]byte, 32)...)
	if count < 0 {
		count = len(kinds)
	}
	sec = binary.LittleEndian.AppendUint32(sec, uint32(count))
	sec = binary.LittleEndian.AppendUint32(sec, 0)
	for _, k := range kinds {
		sec = append(sec, make([]byte, 16)...)
		sec = binary.LittleEndian.AppendUint32(sec, k)
		sec = binary.LittleEndian.AppendUint32(sec, 4)
	}
	buf := make([]byte, refAt)
	binary.LittleEndian.PutUint32(buf[4:], attrCmnReturnedAttrs|attrCmnExtendedSecurity)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(off))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(sec)))
	buf = append(buf, sec...)
	if n == 0 {
		n = len(buf)
	}
	binary.LittleEndian.PutUint32(buf, uint32(n))
	return buf
}

func TestParseFilesecFailsClosed(t *testing.T) {
	none := make([]byte, refAt)
	binary.LittleEndian.PutUint32(none, refAt)
	for name, tc := range map[string]struct {
		buf    []byte
		allows bool
	}{
		"no extended security":     {none, false},
		"entries that deny":        {filesec([]uint32{2, 2}, refSize, 0, -1), false},
		"an entry that allows":     {filesec([]uint32{2, 1}, refSize, 0, -1), true},
		"empty":                    {nil, true},
		"length 0":                 {make([]byte, 64), true},
		"length 4":                 {binary.LittleEndian.AppendUint32(nil, 4), true},
		"length beyond the buffer": {filesec([]uint32{2}, refSize, 4096, -1), true},
		"offset before the data":   {filesec([]uint32{2}, -8, 0, -1), true},
		"offset beyond the data":   {filesec([]uint32{2}, 4096, 0, -1), true},
		"more entries than held":   {filesec([]uint32{2}, refSize, 0, 9), true},
	} {
		if err := parseFilesec(tc.buf); (err != nil) != tc.allows {
			t.Errorf("%s: parseFilesec = %v, want an error %t", name, err, tc.allows)
		}
	}
}

func FuzzParseFilesec(f *testing.F) {
	f.Add(filesec([]uint32{2, 1}, refSize, 0, -1))
	f.Add(filesec(nil, refSize, 0, -1))
	f.Fuzz(func(_ *testing.T, buf []byte) {
		_ = parseFilesec(buf)
	})
}
