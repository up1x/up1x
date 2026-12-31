package api

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// ReasonAgentCannotBackUp refuses an agent a backup: the kernel writes it
// to a path the caller names, and with the key it opens every value of a
// Secret.
const ReasonAgentCannotBackUp = "AgentCannotBackUp"

// BackupParams are the params of api/backup.
type BackupParams struct {
	// Path is the absolute path of the new backup file.
	Path string `json:"path"`
	// Passphrase, when set, seals the key of the store that goes in the
	// backup. It is never kept.
	Passphrase string `json:"passphrase,omitzero"`
}

// BackupResult is the result of api/backup.
type BackupResult struct {
	Path string `json:"path"`
	// WithKey reports that the backup holds the key of the store.
	WithKey bool `json:"withKey,omitzero"`
	// Folders are the folders of objects that hold something, which the backup does not
	// have.
	Folders []store.ObjectFolder `json:"folders,omitzero"`
}

func (s *Server) backup(ctx context.Context, c Caller, p BackupParams) (BackupResult, error) {
	if c.Principal.IsAgent() {
		return BackupResult{}, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonAgentCannotBackUp,
			"an agent cannot back up the store; ask the owner to run up1x store backup in their own terminal")
	}
	if !filepath.IsAbs(p.Path) {
		return BackupResult{}, invalid("path %q is not an absolute path", p.Path)
	}
	// Checked before the key is sealed, which may make a key for a store
	// that has none; Store.Backup checks again for a file made meanwhile.
	if _, err := os.Lstat(p.Path); err == nil {
		return BackupResult{}, invalid("%s exists already; a backup goes to a new file", p.Path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return BackupResult{}, err
	}
	sealed := ""
	if p.Passphrase != "" {
		pass := []byte(p.Passphrase)
		var err error
		sealed, err = s.Secrets.SealKey(ctx, pass)
		clear(pass)
		if ke, ok := errors.AsType[*secret.KeyError](err); ok {
			return BackupResult{}, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretKey, ke.Error())
		}
		if err != nil {
			return BackupResult{}, err
		}
	}
	err := s.Store.Backup(ctx, p.Path, sealed)
	if errors.Is(err, fs.ErrExist) {
		return BackupResult{}, invalid("%s exists already; a backup goes to a new file", p.Path)
	}
	if err != nil {
		return BackupResult{}, err
	}
	return BackupResult{Path: p.Path, WithKey: sealed != "", Folders: s.Store.ObjectFolders()}, nil
}
