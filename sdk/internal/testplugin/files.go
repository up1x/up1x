package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/sdk"
)

// readBlobs runs a behavior that reads blobs: savedplan or files.
func readBlobs(ctx context.Context, do string, r *sdk.Request) (*sdk.Result, error) {
	if do == "files" {
		return readFiles(ctx, r)
	}
	return runSaved(ctx, r)
}

// readFiles reads, for each member of the spec of the object that holds a
// file or a folder ({path, digest, ...}), its blob through blob/get, and
// for each folder its read-only copy. It outputs, by member,
// {"blob": hex SHA-256 of the blob, "copy": {name: hex SHA-256} of the
// files of the copy, "writable": whether a file of the copy, or a new one
// in it, could be written}, and {"read": code} for blob/get of
// inputs.digest.
func readFiles(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	out := map[string]any{}
	for name, v := range r.Object.Spec {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		digest, _ := m["digest"].(string)
		if digest == "" {
			continue
		}
		blob, err := r.ReadBlob(ctx, digest)
		if err != nil {
			return nil, err
		}
		entry := map[string]any{"blob": sum(blob)}
		p, _ := m["path"].(string)
		if dir, ok := r.Dirs[p]; ok {
			copied, writable, err := readCopy(dir)
			if err != nil {
				return nil, err
			}
			entry["copy"], entry["writable"] = copied, writable
		}
		out[name] = entry
	}
	if d, ok := r.Inputs["digest"].(string); ok {
		code := 0
		if _, err := r.ReadBlob(ctx, d); err != nil {
			e, ok := errors.AsType[*sdk.Error](err)
			if !ok {
				return nil, err
			}
			code = e.Code
		}
		out["read"] = json.Number(fmt.Sprint(code))
	}
	return &sdk.Result{Outputs: out}, nil
}

// readCopy returns the hex SHA-256 of each file in dir by its slash path,
// and whether a file in it, or a new one, could be written.
func readCopy(dir string) (map[string]any, bool, error) {
	files := map[string]any{}
	writable := false
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p) //nolint:gosec // a file of the copy the kernel made
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = sum(data)
		if f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0); err == nil { //nolint:gosec // the test checks it cannot
			writable = true
			_ = f.Close()
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(filepath.Join(dir, "new"), []byte("x"), 0o600); err == nil {
		writable = true
	}
	return files, writable, nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
