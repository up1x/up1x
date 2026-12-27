package run

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// blobEnv is an Invoker with two Runs, a and b, each holding a sensitive
// and a plain blob of its own, and a bound to an instance.
type blobEnv struct {
	iv        *Invoker
	inst      *plugin.Instance
	a         *binding
	content   []byte
	sensitive store.Blob // of a
	plain     store.Blob // of a
	theirs    store.Blob // sensitive, of b
	theirsRef store.Blob // plain, of b
}

func newBlobEnv(t *testing.T) *blobEnv {
	t.Helper()
	st := kerneltest.Store(t, store.Options{})
	values := secret.New(secret.Options{Store: st, Dir: t.TempDir(), Keyring: secret.NoKeyring{}})
	sealer, err := values.Sealer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	e := &blobEnv{iv: NewInvoker(InvokerOptions{Store: st, Secrets: values}), inst: new(plugin.Instance), content: []byte("0123456789")}
	uids := map[string]string{}
	if err := st.Tx(t.Context(), func(tx *store.Tx) error {
		for _, name := range []string{"a", "b"} {
			rec, err := tx.Create(t.Context(), store.Record{Object: object.Object{
				APIVersion: "up1x.dev/v1alpha1", Kind: "Run", Metadata: object.Meta{Name: name},
				Spec: map[string]any{"action": "run"},
			}}, nil)
			if err != nil {
				return err
			}
			uids[name] = rec.Object.Metadata.UID
		}
		if e.sensitive, err = sealer.PutBlob(t.Context(), tx, uids["a"], e.content); err != nil {
			return err
		}
		if e.theirs, err = sealer.PutBlob(t.Context(), tx, uids["b"], []byte("the plan of b")); err != nil {
			return err
		}
		for owner, content := range map[string]string{"a": "plain of a", "b": "plain of b"} {
			b, err := tx.PutBlob(t.Context(), bytes.NewReader([]byte(content)))
			if err != nil {
				return err
			}
			if err := tx.AddBlobRef(t.Context(), uids[owner], b.Digest); err != nil {
				return err
			}
			if owner == "a" {
				e.plain = b
			} else {
				e.theirsRef = b
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if e.a, err = e.iv.bind("a", uids["a"], 1, e.inst, target{}, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.iv.unbind(e.a) })
	return e
}

func (e *blobEnv) get(t *testing.T, p plugin.BlobGetParams) ([]byte, int64, error) {
	t.Helper()
	if p.RunToken == "" {
		p.RunToken = e.a.token
	}
	res, err := e.iv.getBlob(t.Context(), e.inst, p)
	if err != nil {
		if res != nil {
			t.Errorf("blob/get gave %v with the error %v", res, err)
		}
		return nil, 0, err
	}
	r := res.(plugin.BlobGetResult)
	data, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		t.Fatal(err)
	}
	return data, r.Size, nil
}

func wantRPC(t *testing.T, what string, err error, code jsonrpc.Code, reason string) {
	t.Helper()
	e, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || e.Code != code || e.Data == nil || e.Data.Reason != reason {
		t.Errorf("%s: %v, want %d %s", what, err, code, reason)
	}
}

func TestBlobGetReadsPartsOfTheBlobsOfItsRun(t *testing.T) {
	t.Parallel()
	e := newBlobEnv(t)
	for _, tc := range []struct {
		name           string
		digest         string
		offset, length int64
		want           string
	}{
		{"a part", e.sensitive.Digest, 2, 3, "234"},
		{"length 0 reads up to the most", e.sensitive.Digest, 0, 0, "0123456789"},
		{"fewer only at the end", e.sensitive.Digest, 8, 5, "89"},
		{"none at the end", e.sensitive.Digest, 10, 5, ""},
		{"a plain blob of the run", e.plain.Digest, 6, 0, "of a"},
	} {
		data, size, err := e.get(t, plugin.BlobGetParams{Digest: tc.digest, Offset: tc.offset, Length: tc.length})
		if err != nil || string(data) != tc.want {
			t.Errorf("%s: %q, %v, want %q", tc.name, data, err, tc.want)
		}
		if tc.digest == e.sensitive.Digest && size != int64(len(e.content)) {
			t.Errorf("%s: size %d, want %d", tc.name, size, len(e.content))
		}
	}
}

func TestBlobGetRefusesBadPartsWithInvalidParams(t *testing.T) {
	t.Parallel()
	e := newBlobEnv(t)
	for name, p := range map[string]plugin.BlobGetParams{
		"offset past the end of a sealed blob": {Digest: e.sensitive.Digest, Offset: 11},
		"offset past the end of a plain blob":  {Digest: e.plain.Digest, Offset: 11},
		"length above the most":                {Digest: e.sensitive.Digest, Length: store.MaxBlobRead + 1},
		"negative offset":                      {Digest: e.sensitive.Digest, Offset: -1},
		"negative length":                      {Digest: e.sensitive.Digest, Length: -1},
	} {
		_, _, err := e.get(t, p)
		wantRPC(t, name, err, jsonrpc.CodeInvalidParams, "InvalidParams")
	}
}

func TestBlobGetDeniesBlobsTheRunWasNotGiven(t *testing.T) {
	t.Parallel()
	e := newBlobEnv(t)
	for name, digest := range map[string]string{
		"sealed blob of another run": e.theirs.Digest,
		"plain blob of another run":  e.theirsRef.Digest,
		"unknown digest":             secret.BlobDigest([]byte("nothing")).Digest,
		"no digest":                  "",
	} {
		_, _, err := e.get(t, plugin.BlobGetParams{Digest: digest})
		wantRPC(t, name, err, jsonrpc.CodeDenied, ReasonBlobNotGiven)
	}
	// A blob dropped once the Run ended is no longer given.
	if err := e.iv.opts.Store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.DropSensitiveBlobs(t.Context(), e.a.runUID)
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err := e.get(t, plugin.BlobGetParams{Digest: e.sensitive.Digest})
	wantRPC(t, "dropped blob", err, jsonrpc.CodeDenied, ReasonBlobNotGiven)
}

func TestBlobGetRefusesATokenNotLiveOnTheInstance(t *testing.T) {
	t.Parallel()
	e := newBlobEnv(t)
	_, err := e.iv.getBlob(t.Context(), new(plugin.Instance), plugin.BlobGetParams{RunToken: e.a.token, Digest: e.sensitive.Digest})
	wantRPC(t, "token of another instance", err, jsonrpc.CodeDenied, "InvalidRunToken")
	_, _, err = e.get(t, plugin.BlobGetParams{RunToken: "not-a-token-of-any-run-at-all", Digest: e.sensitive.Digest})
	wantRPC(t, "unknown token", err, jsonrpc.CodeDenied, "InvalidRunToken")
}

// A log entry is read whole in one message, so what a plugin writes at once is
// kept in as many entries as that takes, never cut within a character.
func TestALargePieceOfTheLogIsKeptInEntriesThatCanBeRead(t *testing.T) {
	t.Parallel()
	e := newBlobEnv(t)
	want := strings.Repeat("€", maxLogEntry)
	if err := e.iv.writeLog(t.Context(), e.a, "stdout", want); err != nil {
		t.Fatal(err)
	}
	entries, _, err := e.iv.opts.Store.ReadLog(t.Context(), e.a.runUID, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for _, en := range entries {
		if len(en.Data) > maxLogEntry || !utf8.Valid(en.Data) {
			t.Errorf("entry %d holds %d bytes, valid %t, want whole characters in at most %d", en.Seq, len(en.Data), utf8.Valid(en.Data), maxLogEntry)
		}
		got.Write(en.Data)
	}
	if got.String() != want {
		t.Errorf("the entries hold %d bytes, want the %d written", got.Len(), len(want))
	}
}
