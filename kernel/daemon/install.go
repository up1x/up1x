package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/kernel/internal/atomicfile"
	"github.com/up1x/up1x/kernel/internal/rootfile"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/kernel/workspace"
)

// ServiceEnvFile is the file in the store folder that keeps the values of the variables
// that env.allow names for the kernel service, which the service file,
// readable by any program of the user's, never holds.
const ServiceEnvFile = "service-env.json"

// InstallService is up1x kernel install-service.
type InstallService struct {
	Entry   workspace.Entry
	Version string
	// Program is the path of the up1x program the service runs, as the
	// user called it, so that a link keeps following upgrades.
	Program string
	// Uninstall removes the service and stops the kernel instead.
	Uninstall      bool
	Stdout, Stderr io.Writer
	// Service locates and runs the service manager.
	Service ServiceOptions
}

// Do installs the service of the kernel of the workspace, or removes it.
// Installing twice changes nothing. It warns when systemd does not keep
// the services of the user running without a login.
func (i *InstallService) Do(ctx context.Context) error {
	loc, err := storeloc.Find(i.Entry.Dir)
	if err != nil {
		return err
	}
	svc := NewService(loc.ID, i.Service)
	if svc.Path == "" {
		return ErrNoService
	}
	if i.Uninstall {
		return i.uninstall(ctx, loc)
	}
	if err := refuseServerStore(ctx, loc); err != nil {
		return err
	}
	allow, err := envAllow()
	if err != nil {
		return err
	}
	kept, envChanged, err := writeServiceEnv(loc.Dir, allow)
	if err != nil {
		return err
	}
	// A kernel that a client started stops when idle, so it never stands
	// for the service; nor does one that holds values no longer kept.
	if err := stopKernelIf(ctx, loc, func(st Status) bool { return !st.Service || envChanged }); err != nil {
		return err
	}
	spec := ServiceSpec{
		Args:      []string{i.Program, "kernel", "--service", "-C", loc.Workspace, "-f", i.Entry.Name},
		Env:       KernelEnv(os.Environ(), nil),
		Workspace: loc.Workspace,
		Log:       filepath.Join(loc.Dir, LogFile),
	}
	stop := func() error { return stopKernelIf(ctx, loc, func(Status) bool { return true }) }
	if _, err := svc.Install(ctx, spec, stop); err != nil {
		return fmt.Errorf("install the kernel service %s: %w; see %s", svc.Name, err, svc.LogHint(loc.Dir))
	}
	wctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	c, err := serviceKernel(wctx, loc, svc, nil)
	if err != nil {
		return err
	}
	st := c.Status
	_ = c.Close()
	if !st.Service {
		return fmt.Errorf("kernel %d holds the store, not the kernel service %s", st.PID, svc.Name)
	}
	if _, err := fmt.Fprintf(i.Stdout, "kernel service %s installed at %s; kernel %s runs (pid %d)\n", svc.Name, svc.Path, st.Version, st.PID); err != nil {
		return err
	}
	if len(kept) > 0 {
		if _, err := fmt.Fprintf(i.Stdout, "kept for the kernel service, until it is installed again: %s\n", strings.Join(kept, ", ")); err != nil {
			return err
		}
	}
	if !svc.Linger(ctx) {
		_, err = fmt.Fprintln(i.Stderr, "warning: "+LingerWarning)
	}
	return err
}

// refuseServerStore returns ErrServerStore when the store at loc is that of a
// server, which the kernel service, a local kernel, would fail to open again and
// again. It changes nothing.
func refuseServerStore(ctx context.Context, loc *storeloc.Location) error {
	in, ok, err := ReadInfo(loc.Dir)
	if err != nil {
		return err
	}
	if ok {
		// A local kernel does not run on the store of a server.
		if in.Server {
			return ErrServerStore
		}
		return nil
	}
	if _, err := os.Stat(loc.Database()); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("look for the store: %w", err)
	}
	s, err := store.Open(ctx, loc.Database(), store.Options{Workspace: loc.Workspace})
	if err != nil {
		return sayRemake(loc, err)
	}
	return errors.Join(claim(ctx, s, false), s.Close())
}

// uninstall removes the service of the workspace at loc, and those of other stores that
// belonged to a workspace in the same folder, as before it was made anew.
func (i *InstallService) uninstall(ctx context.Context, loc *storeloc.Location) error {
	stores, err := storeloc.At(loc.Workspace)
	if err != nil {
		return err
	}
	locs := []*storeloc.Location{loc}
	for _, l := range stores {
		if l.ID != loc.ID {
			locs = append(locs, l)
		}
	}
	return i.remove(ctx, locs)
}

// remove removes the services of the stores at locs, also when one of them fails, and
// names each.
func (i *InstallService) remove(ctx context.Context, locs []*storeloc.Location) error {
	var errs []error
	found := false
	for _, loc := range locs {
		svc := NewService(loc.ID, i.Service)
		if svc.Path == "" {
			return ErrNoService
		}
		if !svc.Installed() {
			continue
		}
		found = true
		if err := removeService(ctx, loc, svc); err != nil {
			errs = append(errs, fmt.Errorf("remove the kernel service %s: %w", svc.Name, err))
			continue
		}
		if _, err := fmt.Fprintf(i.Stdout, "kernel service %s removed\n", svc.Name); err != nil {
			errs = append(errs, err)
		}
	}
	if !found {
		_, err := fmt.Fprintln(i.Stdout, "no kernel service is installed for this workspace")
		return err
	}
	return errors.Join(errs...)
}

func removeService(ctx context.Context, loc *storeloc.Location, svc *Service) error {
	err := svc.Uninstall(ctx)
	if rerr := os.Remove(filepath.Join(loc.Dir, ServiceEnvFile)); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		err = errors.Join(err, rerr)
	}
	// A kernel the manager did not stop, and the one it did, until it let
	// go of the store.
	return errors.Join(err, stopKernelIf(ctx, loc, func(Status) bool { return true }))
}

// LingerWarning says that systemd stops the services of the user when the
// user logs out.
const LingerWarning = "linger is off for your user, so systemd starts the kernel service at login and stops it at logout; run loginctl enable-linger to keep it running"

// stopKernelIf asks the kernel at loc to stop, when one runs and stop
// says so, and waits until its process is gone and the store free.
func stopKernelIf(ctx context.Context, loc *storeloc.Location, stop func(Status) bool) error {
	ctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	if c, err := Dial(ctx, loc); err == nil {
		if !stop(c.Status) {
			return c.Close()
		}
		if err := stopService(ctx, c, loc, ""); err != nil {
			return err
		}
	}
	return poll(ctx, "the kernel to let go of the store", func() (bool, error) { return unlocked(loc.Dir) })
}

// writeServiceEnv writes the values of the variables that allow names, of
// those set, to the service env file in the store folder dir, and returns
// their names and whether the file changed.
func writeServiceEnv(dir string, allow []string) (names []string, changed bool, err error) {
	env := map[string]string{}
	for _, name := range allow {
		if v, ok := os.LookupEnv(name); ok && name != principal.EnvAllowRoot {
			env[name] = v
		}
	}
	data, err := json.Marshal(env)
	if err != nil {
		return nil, false, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, false, fmt.Errorf("open the store folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	names = slices.Sorted(maps.Keys(env))
	old, err := rootfile.Read(root, ServiceEnvFile)
	if err == nil && string(old) == string(data) {
		return names, false, nil
	}
	if err := atomicfile.Write(root, ServiceEnvFile, data, 0o600); err != nil {
		return nil, false, fmt.Errorf("write %s: %w", filepath.Join(dir, ServiceEnvFile), err)
	}
	return names, true, nil
}

// readServiceEnv returns what the service env file in the store folder
// dir keeps, or nothing when there is none.
func readServiceEnv(dir string) (map[string]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the store folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	data, err := rootfile.Read(root, ServiceEnvFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(dir, ServiceEnvFile), err)
	}
	var env map[string]string
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(dir, ServiceEnvFile), err)
	}
	return env, nil
}
