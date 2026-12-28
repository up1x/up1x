package runtime

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/up1x/up1x/sdk"
)

// apiVersion is the apiVersion of the kinds of the plugin.
const apiVersion = "runtime.up1x.dev/v1alpha1"

// nextSuffix follows the name of the container of a Service in that of the one
// that is to replace it. No object has a name with an underscore.
const nextSuffix = "_up1x_next"

// containerName returns the name of the container of the Service name of the Store
// whose fencingScope is scope, as every workspace of a machine shares one Docker.
//
// shortcut: with a name of more than 54 characters it is no label that DNS takes,
// so others reach it by the name of the Service alone; cut it with a hash once
// someone needs outputs.host of such a Service.
func containerName(name, scope string) string { return name + "-" + sdk.ScopeShort(scope) }

// getFunc reads an object the target of a Run refers to.
type getFunc func(ctx context.Context, ref sdk.ObjectRef) (sdk.Object, error)

// isSuspended says whether o keeps what runs its program, with the program
// stopped.
func isSuspended(o *sdk.Object) bool { return o.Spec["suspend"] == true }

// serviceApply runs the program of r.Object in its backend, or runs it
// again when what it is run with changed, and starts it when it stopped. One
// that is suspended it stops.
func (p *plugin) serviceApply(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	backend, system, err := checkedPlace(&r.Object)
	if err != nil {
		return nil, err
	}
	var res *sdk.Result
	switch {
	case isSuspended(&r.Object):
		res, err = p.serviceSuspend(ctx, r, backend, system)
	case backend == backendLaunchd, backend == backendSystemd:
		res, err = p.unitApply(ctx, r, backend, system)
	case backend == backendProcess:
		res, err = p.processApply(ctx, r)
	default:
		res, err = p.ensureService(ctx, r, r.GetObject, false)
	}
	if err != nil {
		return nil, err
	}
	return res, writeReady(ctx, r, res)
}

// serviceSuspend stops the program of r.Object, so that only an apply without
// suspend starts it again. What runs it stays as it is, whatever else the spec
// says since, and is not made when it is not there.
func (p *plugin) serviceSuspend(ctx context.Context, r *sdk.Request, backend string, system bool) (*sdk.Result, error) {
	switch backend {
	case backendLaunchd, backendSystemd:
		return p.unitSuspend(ctx, r, backend, system)
	case backendProcess:
		p.procs.stop(r.Object.Name())
		return &sdk.Result{Outputs: mapOf(r.Object.Status["outputs"])}, nil
	default:
		return p.containerSuspend(ctx, r)
	}
}

// serviceAdopt runs the program again with the mark of this Store when
// another Store marked it, or for one that is suspended only makes what runs it.
// A process carries no mark, as it ends with the kernel of its Store.
func (p *plugin) serviceAdopt(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	backend, system, err := checkedPlace(&r.Object)
	if err != nil {
		return nil, err
	}
	var res *sdk.Result
	switch backend {
	case backendLaunchd, backendSystemd:
		res, err = p.unitAdopt(ctx, r, backend, system)
	case backendProcess:
		return &sdk.Result{}, nil
	default:
		res, err = p.ensureService(ctx, r, r.GetObject, true)
	}
	if err != nil {
		return nil, err
	}
	return res, writeReady(ctx, r, res)
}

// checkedPlace returns where the spec of o runs its program, once nothing
// refuses to run it there.
func checkedPlace(o *sdk.Object) (backend string, system bool, err error) {
	if err := invalid(o); err != nil {
		return "", false, err
	}
	backend, system = placeOf(o.Spec)
	// Nothing would stop the program in its old place.
	if was, wasSystem := placeOf(o.Status); was != "" && (was != backend || wasSystem != system) {
		return "", false, &sdk.Error{
			Code: sdk.CodeConflict, Reason: "BackendChanged",
			Message: "the Service runs with another backend or scope; delete it first, then apply it with the new one",
		}
	}
	return backend, system, nil
}

// invalid returns what validate says of o as an error. The kernel asks no
// plugin about the objects of a Package that the same apply installs.
func invalid(o *sdk.Object) error {
	var why []string
	for _, p := range validate(o) {
		why = append(why, p.Field+": "+p.Message)
	}
	if why == nil {
		return nil
	}
	return &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidSpec", Message: strings.Join(why, "; ")}
}

// placeOf returns the backend of m, the spec or the status of a Service, and
// whether the program is one of the machine, not of the user.
func placeOf(m map[string]any) (backend string, system bool) {
	backend, _ = m["backend"].(string)
	return backend, m["scope"] == "system"
}

// writeReady writes the condition Ready True once the program runs, as res
// says, or False for one that is suspended, which the controller would
// otherwise write only at its next reconcile, the outputs of res, which other
// objects read, and where it runs: its backend and scope, and the name of its
// unit, which holds the scope of the Store and so is not known outside a Run.
func writeReady(ctx context.Context, r *sdk.Request, res *sdk.Result) error {
	value, reason := "True", "Running"
	if isSuspended(&r.Object) {
		value, reason = "False", reasonSuspended
	} else if res.Outputs == nil {
		return nil
	}
	st := withReady(r.Object.Status, value, reason)
	if res.Outputs != nil {
		st["outputs"] = res.Outputs
		st["backend"], st["scope"] = r.Object.Spec["backend"], r.Object.Spec["scope"]
	}
	if u := res.Outputs["unit"]; u != nil {
		st["unit"] = u
	}
	_, err := r.SetStatus(ctx, r.Object.Ref(), st)
	return err
}

func (p *plugin) ensureService(ctx context.Context, r *sdk.Request, get getFunc, adopt bool) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	name := containerName(r.Object.Name(), scope)
	c, next, mine, err := p.containers(ctx, r, scope, adopt)
	if err != nil {
		return nil, err
	}
	if adopt && c == nil && next == nil {
		// Nothing to take over: the converge runs it.
		return &sdk.Result{}, nil
	}
	secrets, err := p.secretEnv(ctx, r)
	if err != nil {
		return nil, err
	}
	image, err := p.build(ctx, r, scope)
	if err != nil {
		return nil, err
	}
	id, err := p.imageID(ctx, image)
	if err != nil {
		return nil, err
	}
	args, err := runArgs(ctx, r, get, image)
	if err != nil {
		return nil, err
	}
	// The image id counts, so that an image built again, or a tag that
	// moved, runs the container again. So do the values of the secrets, of which args
	// have the names alone.
	sum := sha256.Sum256([]byte(scope + "\x00" + id + "\x00" + strings.Join(slices.Concat(args, secrets), "\x00")))
	config := hex.EncodeToString(sum[:])
	restart := func() int {
		return slices.IndexFunc(args, func(a string) bool { return strings.HasPrefix(a, "--restart=") })
	}
	if r.FromAgent {
		// It comes after the variables of the spec, as the last of a name counts.
		args = slices.Insert(args, restart(), "--env="+sdk.AgentEnv+"=1")
	}
	if isSuspended(&r.Object) {
		// The digest is that of the container as it runs: suspend alone never
		// makes another one.
		args[restart()] = "--restart=no"
	}
	switch {
	case next == nil:
	case c == nil:
		// A replacement stopped half way: this one alone still names the
		// anonymous volumes.
		if _, err := p.docker(ctx, "container", "rename", "--", next.ID, name); err != nil {
			return nil, err
		}
		c = next
	default:
		if _, err := p.docker(ctx, "container", "rm", "--force", "--", next.ID); err != nil {
			return nil, err
		}
	}
	if c != nil && c.labels()[configLabel] == config && strings.TrimPrefix(c.Name, "/") == name {
		if isSuspended(&r.Object) {
			return serviceResult(name, c.ID), p.stopContainer(ctx, c)
		}
		err := p.startContainer(ctx, c, restartPolicy(r.Object.Spec))
		if err == nil {
			return serviceResult(name, c.ID), nil
		}
		// One that someone removed since is made again, with what it held.
		if now, ferr := find(ctx, p.docker, "container", name); ferr != nil || now != nil {
			return nil, err
		}
		args = append(keptVolumes(c, args), args...)
		c = nil
	}
	return p.newContainer(withDockerEnv(ctx, secrets), name, c, mine, !isSuspended(&r.Object), append([]string{
		"--label=" + scopeLabel + "=" + scope, "--label=" + objectLabel + "=" + objectID(&r.Object), "--label=" + configLabel + "=" + config,
	}, args...))
}

// startContainer starts c when it does not run, with the restart policy back
// that a suspend took from it.
func (p *plugin) startContainer(ctx context.Context, c *resource, policy string) error {
	if c.policy() != policy {
		if _, err := p.docker(ctx, "container", "update", "--restart="+policy, "--", c.ID); err != nil {
			return err
		}
	}
	if c.State.Running {
		return nil
	}
	_, err := p.docker(ctx, "container", "start", "--", c.ID)
	return err
}

// stopContainer stops c so that it stays stopped. The restart policy goes first:
// with one, Docker starts a container that was stopped again when its daemon does.
func (p *plugin) stopContainer(ctx context.Context, c *resource) error {
	if c.policy() != "no" {
		if _, err := p.docker(ctx, "container", "update", "--restart=no", "--", c.ID); err != nil {
			return err
		}
	}
	if !c.State.Running && !c.State.Restarting {
		return nil
	}
	_, err := p.docker(ctx, "container", "stop", "--", c.ID)
	return err
}

// containerSuspend stops the container of r.Object, and the one that a failed
// apply left beside it.
func (p *plugin) containerSuspend(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	c, next, _, err := p.containers(ctx, r, scope, false)
	if err != nil {
		return nil, err
	}
	for _, half := range []*resource{c, next} {
		if half == nil {
			continue
		}
		if err := p.stopContainer(ctx, half); err != nil {
			return nil, err
		}
	}
	if c = cmp.Or(c, next); c == nil {
		return &sdk.Result{}, nil
	}
	return serviceResult(containerName(r.Object.Name(), scope), c.ID), nil
}

// containers returns the container that the Service of r has, or that adopt takes over,
// and next, the one that is to replace it. mine is the one of this Store that gives way
// to one that is adopted.
func (p *plugin) containers(ctx context.Context, r *sdk.Request, scope string, adopt bool) (c, next, mine *resource, err error) {
	// own finds a container that the Run may change.
	own := func(name string) (*resource, error) {
		c, err := find(ctx, p.docker, "container", name)
		switch {
		case err != nil || c == nil:
			return nil, err
		case adopt:
			err = adoptable(c, "container", name, r)
		default:
			err = owned(c, "container", name, &r.Object, scope)
		}
		return c, err
	}
	c, next, err = pair(own, containerName(r.Object.Name(), scope))
	if err != nil || !adopt {
		return c, next, nil, err
	}
	from := r.FromScope
	if from == "" || from == scope {
		if c == nil {
			// One that has the name of the Service alone.
			c, err = own(r.Object.Name())
		}
		if err != nil || c != nil || next != nil || from == scope {
			return c, next, nil, err
		}
		if from, err = p.otherScope(ctx, &r.Object); err != nil || from == "" {
			return nil, nil, nil, err
		}
	}
	old, oldNext, err := pair(own, containerName(r.Object.Name(), from))
	if err != nil || old == nil && oldNext == nil {
		return c, next, nil, err
	}
	// It holds the data: what an apply of this Store ran beside it since goes, and so
	// does next, which is not whole while the old one is there.
	taken := cmp.Or(old, oldNext)
	for _, half := range []*resource{next, oldNext} {
		if half == nil || half == taken {
			continue
		}
		if _, err := p.docker(ctx, "container", "rm", "--force", "--", half.ID); err != nil {
			return nil, nil, nil, err
		}
	}
	return taken, nil, c, nil
}

// otherScope returns the scope of the one Store that has containers of o, or ""
// when none has: with several it is not known which holds what o is to go on with.
func (p *plugin) otherScope(ctx context.Context, o *sdk.Object) (string, error) {
	out, err := p.docker(ctx, "container", "ls", "--filter=label="+objectLabel+"="+objectID(o), "--all", `--format={{.Label "`+scopeLabel+`"}}`)
	if err != nil {
		return "", err
	}
	scopes := strings.Fields(string(out))
	slices.Sort(scopes)
	switch scopes = slices.Compact(scopes); len(scopes) {
	case 0:
		return "", nil
	case 1:
		return scopes[0], nil
	}
	return "", &sdk.Error{
		Code: sdk.CodeConflict, Reason: "SeveralScopes",
		Message: "the stores " + strings.Join(scopes, " and ") + " each have a container of " + objectID(o) + "; name the one to take over with --from-scope",
	}
}

// pair returns the container name and the one that is to replace it, as own finds
// them.
func pair(own func(name string) (*resource, error), name string) (c, next *resource, err error) {
	if c, err = own(name); err != nil {
		return nil, nil, err
	}
	next, err = own(name + nextSuffix)
	return c, next, err
}

// newContainer makes the container name with args in place of old, nil when
// there is none, and starts it when start is set. It starts last, as old may
// hold its ports, and is there before old goes, so that at any time a container
// names the anonymous volumes. mine, when not nil, holds the name now, and goes
// before old.
func (p *plugin) newContainer(ctx context.Context, name string, old, mine *resource, start bool, args []string) (*sdk.Result, error) {
	as := name
	if old != nil {
		as += nextSuffix
	}
	out, err := p.docker(ctx, slices.Concat([]string{"container", "create", "--name=" + as}, keptVolumes(old, args), args)...)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(string(out))
	var steps [][]string
	if old != nil {
		// Never --volumes: the volumes of a Service outlive its container.
		steps = [][]string{{"rm", "--force", "--", old.ID}, {"rename", "--", id, name}}
	}
	if start {
		steps = append(steps, []string{"start", "--", id})
	}
	if mine != nil {
		steps = slices.Insert(steps, 0, []string{"rm", "--force", "--", mine.ID})
	}
	for _, s := range steps {
		if _, err := p.docker(ctx, append([]string{"container"}, s...)...); err != nil {
			return nil, err
		}
	}
	return serviceResult(name, id), nil
}

// keptVolumes returns a --mount for each anonymous volume of the container
// c, such as one of a VOLUME of its image, at a path that args do not
// mount, so that the container run again keeps its data, as Compose does.
// They stay out of the digest: they come from the container, not the spec.
func keptVolumes(c *resource, args []string) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, m := range c.Mounts {
		if m.Type != "volume" || !anonymous(m.Name) || slices.ContainsFunc(args, func(a string) bool {
			return strings.HasPrefix(a, "--mount=") && strings.Contains(a+",", ",target="+m.Destination+",")
		}) {
			continue
		}
		out = append(out, "--mount=type=volume,source="+m.Name+",target="+m.Destination)
	}
	return out
}

// anonymous says whether name is one Docker gave a volume: 64 hex digits.
func anonymous(name string) bool {
	if len(name) != 64 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

// imageID returns the id of image, pulled when it is not there yet.
func (p *plugin) imageID(ctx context.Context, image string) (string, error) {
	out, err := p.docker(ctx, "image", "inspect", "--format={{.Id}}", "--", image)
	if err != nil {
		if _, err := p.docker(ctx, "image", "pull", "--quiet", "--", image); err != nil {
			return "", err
		}
		if out, err = p.docker(ctx, "image", "inspect", "--format={{.Id}}", "--", image); err != nil {
			return "", err
		}
	}
	return strings.TrimSpace(string(out)), nil
}

func serviceResult(name, id string) *sdk.Result {
	return &sdk.Result{Outputs: map[string]any{"host": name, "container": id}}
}

// build builds the image of spec.build, when there is one, and returns
// the image to run. Its default tag names the Store, as the images of a
// Docker daemon are shared by every workspace.
func (p *plugin) build(ctx context.Context, r *sdk.Request, scope string) (string, error) {
	spec := r.Object.Spec
	image, _ := spec["image"].(string)
	b, _ := spec["build"].(map[string]any)
	if b == nil {
		return image, nil
	}
	if image == "" {
		image = "up1x-" + r.Object.Name() + "-" + sdk.ScopeShort(scope)
	}
	snap, _ := b["context"].(map[string]any)
	path, _ := snap["path"].(string)
	dir := r.Dirs[path]
	if dir == "" {
		return "", sdk.Errorf("NoBuildContext", "the folder "+path+" of build.context did not reach the plugin")
	}
	args := []string{"image", "build", "--tag=" + image}
	if f, _ := b["dockerfile"].(string); f != "" {
		if !filepath.IsLocal(f) {
			return "", &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidSpec", Message: "build.dockerfile " + f + " leaves build.context"}
		}
		args = append(args, "--file="+filepath.Join(dir, f))
	}
	if _, err := p.docker(ctx, append(args, "--", dir)...); err != nil {
		return "", err
	}
	return image, nil
}

// runArgs returns the arguments of docker container run for the spec of
// r.Object, past the name and the marks of up1x.
func runArgs(ctx context.Context, r *sdk.Request, get getFunc, image string) ([]string, error) {
	spec := r.Object.Spec
	var args []string
	for _, k := range sortedKeys(mapOf(spec["labels"])) {
		args = append(args, "--label="+k+"="+fmt.Sprint(mapOf(spec["labels"])[k]))
	}
	for _, k := range sortedKeys(mapOf(spec["env"])) {
		args = append(args, "--env="+k+"="+fmt.Sprint(mapOf(spec["env"])[k]))
	}
	for _, k := range sortedKeys(mapOf(spec["secrets"])) {
		args = append(args, "--env="+k)
	}
	for _, p := range stringsOf(spec["ports"]) {
		args = append(args, "--publish="+p)
	}
	if u, _ := spec["user"].(string); u != "" {
		args = append(args, "--user="+u)
	}
	args = append(args, "--restart="+restartPolicy(spec))
	args = append(args, healthArgs(mapOf(spec["healthcheck"]))...)
	for _, ref := range stringsOf(spec["networks"]) {
		n, err := referred(ctx, get, "Network", ref)
		if err != nil {
			return nil, err
		}
		args = append(args, networkArg(n, r.Object.Name()))
	}
	mounts, err := mountArgs(ctx, r, get)
	if err != nil {
		return nil, err
	}
	args = append(args, mounts...)
	rest := stringsOf(spec["command"])
	if ep := stringsOf(spec["entrypoint"]); len(ep) > 0 {
		args = append(args, "--entrypoint="+ep[0])
		rest = append(ep[1:len(ep):len(ep)], rest...)
	}
	return append(append(args, "--", image), rest...), nil
}

// restartPolicy returns the restart policy of the spec of a Service as Docker
// names it.
func restartPolicy(spec map[string]any) string {
	if restart, _ := spec["restart"].(string); restart != "" && restart != "never" {
		return restart
	}
	return "no"
}

// networkArg returns the argument that puts the container of the Service name on
// network, where the others reach it by name. Docker takes no other name on the
// networks that it has from the start.
func networkArg(network, name string) string {
	if slices.Contains([]string{"bridge", "host", "none", "default"}, network) {
		return "--network=" + network
	}
	return "--network=name=" + network + ",alias=" + name
}

func healthArgs(h map[string]any) []string {
	if h == nil {
		return nil
	}
	args := []string{"--health-cmd=" + fmt.Sprint(h["test"])}
	for field, flag := range map[string]string{"interval": "--health-interval=", "timeout": "--health-timeout=", "startPeriod": "--health-start-period="} {
		if v, ok := h[field]; ok {
			args = append(args, flag+fmt.Sprint(v))
		}
	}
	if v, ok := h["retries"]; ok {
		args = append(args, "--health-retries="+fmt.Sprint(v))
	}
	// The map is read in no fixed order, and the arguments make a digest.
	head, flags := args[0], args[1:]
	slices.Sort(flags)
	return append([]string{head}, flags...)
}

// mountArgs returns a --mount for each item of spec.volumes: a Volume by
// its name in Docker, or a path of the live workspace that does not leave
// it.
func mountArgs(ctx context.Context, r *sdk.Request, get getFunc) ([]string, error) {
	items, _ := r.Object.Spec["volumes"].([]any)
	var args []string
	for i, it := range items {
		m := mapOf(it)
		target, _ := m["path"].(string)
		var src string
		typ := "volume"
		if ref, _ := m["volume"].(string); ref != "" {
			n, err := referred(ctx, get, "Volume", ref)
			if err != nil {
				return nil, err
			}
			src = n
		} else {
			typ = "bind"
			p, err := bindSource(r.Workspace, fmt.Sprint(m["bind"]))
			if err != nil {
				return nil, fmt.Errorf("volumes[%d]: %w", i, err)
			}
			src = p
		}
		arg := "--mount=type=" + typ + ",source=" + src + ",target=" + target
		if ro, _ := m["readOnly"].(bool); ro {
			arg += ",readonly"
		}
		args = append(args, arg)
	}
	return args, nil
}

// bindSource returns the path of rel in the workspace ws, with its
// symbolic links resolved, which must stay in the workspace and hold no
// character that would split the argument of --mount.
func bindSource(ws, rel string) (string, error) {
	bad := func(why string) error {
		return &sdk.Error{Code: sdk.CodeInvalidInput, Reason: "InvalidBind", Message: "bind " + rel + " " + why}
	}
	if ws == "" {
		return "", bad("needs the workspace, which the plugin was not given")
	}
	if !filepath.IsLocal(rel) {
		return "", bad("leaves the workspace")
	}
	root, err := filepath.EvalSymlinks(ws)
	if err != nil {
		return "", err
	}
	p, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	if err != nil {
		return "", bad("cannot be read: " + err.Error())
	}
	if r, err := filepath.Rel(root, p); err != nil || !filepath.IsLocal(r) {
		return "", bad("leads out of the workspace")
	}
	if strings.ContainsAny(p, ",\"") {
		return "", bad("has a comma or a quote in its path")
	}
	return p, nil
}

// referred returns the name in Docker of the Network or Volume (kind) at
// ref, written <kind>/<name>.
func referred(ctx context.Context, get getFunc, kind, ref string) (string, error) {
	_, name, _ := strings.Cut(ref, "/")
	o, err := get(ctx, sdk.ObjectRef{APIVersion: apiVersion, Kind: kind, Name: name})
	if err != nil {
		return "", fmt.Errorf("read %s: %w", ref, err)
	}
	return dockerName(&o), nil
}

// serviceRemove stops the program of r.Object and removes what ran it, where
// it ran last, whatever the spec says since. What is gone already is fine.
func (p *plugin) serviceRemove(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	backend, system := placeOf(r.Object.Status)
	if backend == "" {
		backend, system = placeOf(r.Object.Spec)
	}
	switch backend {
	case backendLaunchd, backendSystemd:
		return p.unitRemove(ctx, r, backend, system)
	case backendProcess:
		p.procs.stop(r.Object.Name())
		return &sdk.Result{}, nil
	default:
		return p.containerRemove(ctx, r)
	}
}

// containerRemove removes the container of r.Object, and the one a failed
// apply left beside it, never their volumes.
func (p *plugin) containerRemove(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	container := containerName(r.Object.Name(), scope)
	for _, name := range []string{container, container + nextSuffix} {
		c, err := find(ctx, p.docker, "container", name)
		if err != nil {
			return nil, err
		}
		if c == nil {
			continue
		}
		if err := owned(c, "container", name, &r.Object, scope); err != nil {
			return nil, err
		}
		if _, err := p.docker(ctx, "container", "rm", "--force", "--", c.ID); err != nil {
			return nil, err
		}
	}
	return &sdk.Result{}, nil
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func stringsOf(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, fmt.Sprint(it))
	}
	return out
}
