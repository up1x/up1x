package main

import (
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

// getFunc reads an object the target of a Run refers to.
type getFunc func(ctx context.Context, ref sdk.ObjectRef) (sdk.Object, error)

// serviceApply runs the container of r.Object, or runs it again when what
// it is run with changed, and starts it when it stopped.
func (p *plugin) serviceApply(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	return ready(ctx, r)(p.ensureService(ctx, r, r.GetObject, false))
}

// serviceAdopt runs the container again with the mark of this Store when
// another Store marked it.
func (p *plugin) serviceAdopt(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	return ready(ctx, r)(p.ensureService(ctx, r, r.GetObject, true))
}

// ready writes the condition Ready True once the container runs, which
// the controller would otherwise write only at its next reconcile.
func ready(ctx context.Context, r *sdk.Request) func(*sdk.Result, error) (*sdk.Result, error) {
	return func(res *sdk.Result, err error) (*sdk.Result, error) {
		if err != nil || res.Outputs["container"] == nil {
			return res, err
		}
		if _, err := r.SetStatus(ctx, r.Object.Ref(), withReady(r.Object.Status, "True", "Running")); err != nil {
			return nil, err
		}
		return res, nil
	}
}

func (p *plugin) ensureService(ctx context.Context, r *sdk.Request, get getFunc, adopt bool) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	name := r.Object.Name()
	c, err := find(ctx, p.docker, "container", name)
	if err != nil {
		return nil, err
	}
	if c != nil {
		if adopt {
			err = adoptable(c, "container", name, r)
		} else {
			err = owned(c, "container", name, &r.Object, scope)
		}
		if err != nil {
			return nil, err
		}
	}
	if adopt && c == nil {
		// Nothing to take over: the converge runs it.
		return &sdk.Result{}, nil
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
	// moved, runs the container again.
	sum := sha256.Sum256([]byte(scope + "\x00" + id + "\x00" + strings.Join(args, "\x00")))
	config := hex.EncodeToString(sum[:])
	if c != nil && c.labels()[configLabel] == config {
		if !c.State.Running {
			if _, err := p.docker(ctx, "container", "start", "--", c.ID); err != nil {
				return nil, err
			}
		}
		return serviceResult(name, c.ID), nil
	}
	if c != nil {
		// Never --volumes: the volumes of a Service outlive its container.
		if _, err := p.docker(ctx, "container", "rm", "--force", "--", c.ID); err != nil {
			return nil, err
		}
	}
	run := append([]string{
		"container", "run", "--detach", "--name=" + name,
		"--label=" + scopeLabel + "=" + scope, "--label=" + configLabel + "=" + config,
	}, keptVolumes(c, args)...)
	run = append(run, args...)
	out, err := p.docker(ctx, run...)
	if err != nil {
		return nil, err
	}
	return serviceResult(name, strings.TrimSpace(string(out))), nil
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
	for _, p := range stringsOf(spec["ports"]) {
		args = append(args, "--publish="+p)
	}
	if u, _ := spec["user"].(string); u != "" {
		args = append(args, "--user="+u)
	}
	restart, _ := spec["restart"].(string)
	if restart == "" || restart == "never" {
		restart = "no"
	}
	args = append(args, "--restart="+restart)
	args = append(args, healthArgs(mapOf(spec["healthcheck"]))...)
	for _, ref := range stringsOf(spec["networks"]) {
		n, err := referred(ctx, get, "Network", ref)
		if err != nil {
			return nil, err
		}
		args = append(args, "--network="+n)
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

// serviceRemove removes the container of r.Object, never its volumes. A
// container that is gone already is fine.
func (p *plugin) serviceRemove(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	name := r.Object.Name()
	c, err := find(ctx, p.docker, "container", name)
	if err != nil || c == nil {
		return &sdk.Result{}, err
	}
	if err := owned(c, "container", name, &r.Object, scope); err != nil {
		return nil, err
	}
	_, err = p.docker(ctx, "container", "rm", "--force", "--", c.ID)
	return &sdk.Result{}, err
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
