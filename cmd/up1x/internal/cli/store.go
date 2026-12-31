package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
)

// cmdStoreBackup runs up1x store backup <file> [--with-key].
func cmdStoreBackup(ctx context.Context, s *session, f *flags) error {
	path, err := filepath.Abs(f.args[0])
	if err != nil {
		return err
	}
	return s.backup(ctx, path, f.withKey)
}

// cmdStoreRestore runs up1x store restore <file> [--fork].
func cmdStoreRestore(ctx context.Context, s *session, f *flags) error {
	path, err := filepath.Abs(f.args[0])
	if err != nil {
		return err
	}
	return s.restore(ctx, path, f.fork)
}

// cmdStoreRelink runs up1x store relink <id>.
func cmdStoreRelink(ctx context.Context, s *session, f *flags) error {
	if err := s.refuseAgent(); err != nil {
		return err
	}
	return s.relink(ctx, f.args[0])
}

// cmdStoreFork runs up1x store fork.
func cmdStoreFork(_ context.Context, s *session, _ *flags) error {
	if err := s.refuseAgent(); err != nil {
		return err
	}
	return s.forkStore()
}

// refuseAgent refuses an agent: which store a workspace uses is the owner's to
// change.
func (s *session) refuseAgent() error {
	if !s.agent {
		return nil
	}
	say(s.env.Stderr, "up1x: %s\n", msg(msgAgentCannotLink))
	return &exitError{code: ExitDenied}
}

func (s *session) relink(ctx context.Context, id string) error {
	loc, err := daemon.Relink(ctx, s.entry.Dir, id)
	switch {
	case errors.Is(err, daemon.ErrRunning):
		return usage("a kernel holds the store %s, or the store this workspace has now; relink once it has stopped", id)
	case errors.Is(err, storeloc.ErrNoStore):
		return usage("%v", err)
	case err != nil:
		return err
	}
	say(s.env.Stdout, "%s\n", msg(msgRelinked, loc.Workspace, loc.Dir))
	return nil
}

func (s *session) forkStore() error {
	loc, scope, err := daemon.Fork(s.entry.Dir)
	switch {
	case errors.Is(err, daemon.ErrRunning):
		return usage("a kernel runs on the store of this workspace; fork once it has stopped")
	case errors.Is(err, daemon.ErrStoreChanged):
		return usage("%v", err)
	case err != nil:
		return err
	}
	if scope == "" {
		say(s.env.Stdout, "%s\n", msg(msgForkedNoScope, loc.Workspace, loc.ID))
	} else {
		say(s.env.Stdout, "%s\n", msg(msgForked, loc.Workspace, loc.ID, scope))
	}
	return nil
}

func (s *session) backup(ctx context.Context, path string, withKey bool) error {
	p := api.BackupParams{Path: path}
	if withKey {
		pass, err := s.readPassphrase(ctx, true)
		if err != nil {
			return err
		}
		p.Passphrase = string(pass)
		clear(pass)
	}
	var res api.BackupResult
	if err := s.call(ctx, api.MethodBackup, p, &res); err != nil {
		return err
	}
	say(s.env.Stdout, "%s\n", msg(msgBackupWritten, res.Path))
	if len(res.Folders) > 0 {
		say(s.env.Stderr, "warning: %s\n", msg(msgBackupFolders, folderList(res.Folders)))
	}
	if !res.WithKey {
		say(s.env.Stderr, "warning: %s\n", msg(msgBackupWithoutKey))
	}
	return nil
}

func (s *session) restore(ctx context.Context, path string, fork bool) error {
	loc, missing, err := storeloc.Missing(s.entry.Dir)
	if err == nil && !missing {
		loc, err = storeloc.Find(s.entry.Dir)
	}
	if err != nil {
		return err
	}
	if _, err := os.Lstat(loc.Database()); err == nil {
		return usage("%v", daemon.ErrHasStore)
	}
	if !fork {
		if !s.interactive() {
			return usage("%s", msg(msgRestoreNeedsConfirm))
		}
		if yes, err := s.ask(ctx, msg(msgRestoreQuestion)); err != nil {
			return err
		} else if !yes {
			return &exitError{code: ExitFailed}
		}
	}
	owner, err := principal.Owner(true)
	if err != nil {
		return err
	}
	p, err := principal.FromCaller(owner, s.markers, principal.CLI)
	if err != nil {
		return err
	}
	out, err := daemon.Restore(ctx, loc, path, daemon.RestoreOptions{
		Fork:       fork,
		Passphrase: func() ([]byte, error) { return s.readPassphrase(ctx, false) },
		Keyring:    s.env.Keyring, Principal: p.String(), Surface: string(principal.CLI),
	})
	_, another := errors.AsType[*store.SchemaVersionError](err)
	switch {
	case another, errors.Is(err, daemon.ErrHasStore), errors.Is(err, store.ErrNotABackup), errors.Is(err, daemon.ErrStoreChanged), errors.Is(err, daemon.ErrRunning):
		return usage("%v", err)
	case err != nil:
		return err
	}
	say(s.env.Stdout, "%s\n", msg(msgRestored, path, out.Scope, out.Stale, out.Unknown))
	if !out.Secrets {
		say(s.env.Stderr, "warning: %s\n", msg(msgRestoredWithoutKey))
	}
	if fork {
		say(s.env.Stdout, "%s\n", msg(msgRestoredFork, out.From))
	}
	return nil
}

// readPassphrase reads the passphrase of the key of a backup: at a hidden
// prompt on a terminal, twice when it is new, or else from standard input
// to its end, without one line end at the end.
func (s *session) readPassphrase(ctx context.Context, confirm bool) ([]byte, error) {
	if !s.env.stdinTerminal() || s.agent {
		b, err := readAllClearing(s.env.Stdin)
		if err != nil {
			return nil, err
		}
		b = trimLineEnd(b)
		if len(b) == 0 {
			return nil, usage("the passphrase is empty")
		}
		return b, nil
	}
	say(s.env.Stderr, "%s", msg(msgPassphrasePrompt))
	b, err := s.env.readHidden(ctx)
	say(s.env.Stderr, "\n")
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, usage("the passphrase is empty")
	}
	if !confirm {
		return b, nil
	}
	say(s.env.Stderr, "%s", msg(msgPassphraseAgain))
	again, err := s.env.readHidden(ctx)
	say(s.env.Stderr, "\n")
	defer clear(again)
	if err != nil {
		clear(b)
		return nil, err
	}
	if string(again) != string(b) {
		clear(b)
		return nil, usage("the two passphrases differ")
	}
	return b, nil
}
