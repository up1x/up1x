package api

import (
	"context"
	"errors"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
)

// Source tells where the kinds of an answer come from.
type Source string

// Sources of kinds.
const (
	// SourceInstalled is what the latest apply installed.
	SourceInstalled Source = "installed"
	// SourceFiles is what the files of the workspace would install, as nothing was applied yet.
	SourceFiles Source = "files"
	// SourceBuiltIn is up1x itself, as nothing was applied yet and the files do not load.
	SourceBuiltIn Source = "builtIn"
)

// Described tells where the kinds of an answer come from.
type Described struct {
	Source Source `json:"source"`
	// FileError is why an apply of the files would be refused, or that it has to fetch a Package,
	// before the first one.
	FileError *FileError `json:"fileError,omitzero"`
}

// FileError is an error as the call that gives it would fail with it.
type FileError struct {
	Code    jsonrpc.Code `json:"code,omitzero"`
	Reason  string       `json:"reason,omitzero"`
	Message string       `json:"message"`
	Details any          `json:"details,omitzero"`
}

// Err returns e as the error that it tells of.
func (e *FileError) Err() error {
	return &jsonrpc.Error{Code: e.Code, Message: e.Message, Data: &jsonrpc.ErrorData{Reason: e.Reason, Details: e.Details}}
}

// DescribeParams are the params of api/discover and api/filesSchema.
type DescribeParams struct {
	// Entry is that of ExpandParams, for a workspace that was never applied.
	Entry string `json:"entry,omitzero"`
}

// describing returns what describes the kinds: what is installed, or before the first apply
// what the files, read from entry, would install.
func (s *Server) describing(ctx context.Context, c Caller, entry string) (*apply.Installed, Described, error) {
	in, err := s.installed()
	if err == nil {
		return in, Described{Source: SourceInstalled}, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, perr := s.Workspace.Preview(ctx, apply.CheckRequest{Entry: entry, Layer: &apply.Layer{None: true}, Owner: s.owner(c)})
	if perr != nil {
		return nil, Described{}, perr
	}
	if p == nil {
		// The first apply may have ended since.
		in, err = s.installed()
		return in, Described{Source: SourceInstalled}, err
	}
	d := Described{Source: SourceBuiltIn}
	if p.FromFiles {
		d.Source = SourceFiles
	}
	if p.Problem != nil {
		d.FileError = fileError(p.Problem)
	}
	return p.Installed, d, nil
}

func fileError(err error) *FileError {
	je, ok := errors.AsType[*jsonrpc.Error](wireError(err))
	if !ok {
		return &FileError{Message: err.Error()}
	}
	e := &FileError{Code: je.Code, Message: je.Message}
	if je.Data != nil {
		e.Reason, e.Details = je.Data.Reason, je.Data.Details
	}
	return e
}

// Installed returns the error of a call that needs what the workspace installs, when the kinds
// of d are of a workspace that was never applied.
func (d *Discovery) Installed() error {
	if d.Source != SourceFiles && d.Source != SourceBuiltIn {
		return nil
	}
	return notLoaded(d.NotLoaded)
}

func notLoaded(msg string) *jsonrpc.Error {
	return &jsonrpc.Error{Code: jsonrpc.CodeWaiting, Message: msg, Data: &jsonrpc.ErrorData{Reason: ReasonNotLoaded, Retryable: true}}
}
