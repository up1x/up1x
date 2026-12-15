package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/kinds"
)

// cmdSecret runs up1x secret set <name> [--key K]. The value comes from a
// hidden prompt on a terminal, or else from standard input up to its end,
// without one line end at the end; never from an argument.
func cmdSecret(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 2 || f.args[0] != "set" {
		return usage("usage: up1x secret set <name> [--key K]; the value is read from a hidden prompt or standard input")
	}
	name := f.args[1]
	key := f.key
	if key == "" {
		key = kinds.DefaultSecretKey
	}
	v, err := s.readSecretValue(name, key)
	if err != nil {
		return err
	}
	var res api.SetSecretValueResult
	if err := s.call(ctx, api.MethodSetSecretValue, api.SetSecretValueParams{Name: name, Key: f.key, Value: v}, &res); err != nil {
		return err
	}
	say(s.env.Stdout, "%s\n", msg(msgSecretSet, "secret/"+res.Secret.Name, res.Key))
	return nil
}

// readSecretValue reads the value for key of the Secret name.
func (s *session) readSecretValue(name, key string) (string, error) {
	var b []byte
	defer func() { clear(b[:cap(b)]) }()
	if s.env.stdinTerminal() {
		if s.agent {
			return "", usage("an agent gives the value of a Secret on standard input, not at a prompt")
		}
		say(s.env.Stderr, "%s", msg(msgSecretPrompt, "secret/"+name, key))
		var err error
		b, err = s.env.readHidden()
		say(s.env.Stderr, "\n")
		if err != nil {
			return "", err
		}
	} else {
		var err error
		if b, err = readAllClearing(s.env.Stdin); err != nil {
			return "", err
		}
		b = trimLineEnd(b)
	}
	if len(b) == 0 {
		return "", usage("the value is empty")
	}
	if !utf8.Valid(b) {
		return "", usage("the value is not UTF-8 text")
	}
	// The value goes on as a string, as the API takes it, which Go cannot
	// clear.
	return string(b), nil
}

// readAllClearing reads r to its end, as io.ReadAll does, but clears with
// zeros each buffer that it outgrows, and what it read when it fails, so
// that no copy of a secret stays behind in memory but the one it returns.
func readAllClearing(r io.Reader) ([]byte, error) {
	b := make([]byte, 0, 512)
	for {
		if len(b) == cap(b) {
			grown := make([]byte, len(b), 2*cap(b))
			copy(grown, b)
			clear(b)
			b = grown
		}
		n, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if errors.Is(err, io.EOF) {
			return b, nil
		}
		if err != nil {
			clear(b[:cap(b)])
			return nil, err
		}
	}
}

// trimLineEnd drops one line end, \n or \r\n, from the end of b.
func trimLineEnd(b []byte) []byte {
	if b, ok := bytes.CutSuffix(b, []byte("\n")); ok {
		b, _ = bytes.CutSuffix(b, []byte("\r"))
		return b
	}
	return b
}
