package cli

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"net"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
)

func TestTheEndOfALogTakesNoMoreThanItsBoundOnceItIsPrintable(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{
		"control characters in one line": strings.Repeat("\x01", 40<<10),
		"control characters in lines":    strings.Repeat(strings.Repeat("\x01", 1000)+"\n", 30),
		"characters of many bytes":       "a" + strings.Repeat("日", 20<<10),
		"what fits":                      strings.Repeat("line\n", 30),
		"a cut between two lines":        "first\n" + strings.Repeat(strings.Repeat("l", 1023)+"\n", 16),
	} {
		near, far := net.Pipe()
		answer := jsonrpc.HandlerFunc(func(context.Context, string, jsontext.Value) (any, error) {
			return api.Logs{Entries: []api.LogEntry{{Seq: 1, Stream: "stdout", Data: data}}, Next: 1, Ended: true}, nil
		})
		server, client := jsonrpc.New(far, far, jsonrpc.Options{Handler: answer}), jsonrpc.New(near, near, jsonrpc.Options{})
		go func() { _ = server.Serve(t.Context()) }()
		go func() { _ = client.Serve(t.Context()) }()
		t.Cleanup(func() { _, _ = near.Close(), far.Close() })
		var out bytes.Buffer
		s := &session{env: &Env{Stdout: &out, Stderr: &out}, client: &daemon.Client{Conn: client}}
		if err := s.printTail(t.Context(), "019c0000-0000-7000-8000-00001a2b3c4d", ""); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if len(got) > tailBytes+1 || got == "" || !utf8.ValidString(got) || strings.Contains(name, "many bytes") && strings.Contains(got, "\ufffd") {
			t.Errorf("%s: printed %d bytes, %.40q", name, len(got), got)
		}
		if name == "what fits" && got != strings.Repeat("line\n", tailLines) {
			t.Errorf("printed %q, want the last lines", got)
		}
		if name == "a cut between two lines" && strings.Count(got, "\n") != 16 {
			t.Errorf("%s: printed %d lines, want the 16 that fit", name, strings.Count(got, "\n"))
		}
	}
}
