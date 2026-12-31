package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/sdk"
)

const (
	// scopeLabel marks what the plugin created with the fencingScope of the
	// Store it created it for.
	scopeLabel = "dev.up1x.scope"
	// configLabel holds a digest of what a container was run with, so that
	// a converge runs it again only when that changed.
	configLabel = "dev.up1x.config"
	// objectLabel names the object, as <Kind>/<name>, that a network, volume or
	// container was created for, so that two objects that name one resource
	// in Docker never share it, and an adopt finds the containers of a Service.
	objectLabel = "dev.up1x.object"
)

// dockerFunc runs the docker program with args and returns its standard
// output.
type dockerFunc func(ctx context.Context, args ...string) ([]byte, error)

// dockerEnvKey is the key of the variables that withDockerEnv keeps in a context.
type dockerEnvKey struct{}

// withDockerEnv returns ctx with variables, as KEY=value, that the docker program gets
// in its environment, for a --env that names one alone: in the arguments every user of
// the machine could read the value.
func withDockerEnv(ctx context.Context, env []string) context.Context {
	return context.WithValue(ctx, dockerEnvKey{}, env)
}

func dockerEnv(ctx context.Context) []string {
	env, _ := ctx.Value(dockerEnvKey{}).([]string)
	return env
}

// runDocker runs the docker program found on the PATH.
func runDocker(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // the arguments come from the plugin, each a flag=value or past --
	// An attestation tells when the image was built, so with one each build of the
	// same folder has an id of its own, and would make its container again.
	cmd.Env = append(os.Environ(), "BUILDX_NO_DEFAULT_ATTESTATIONS=1")
	cmd.Env = append(cmd.Env, dockerEnv(ctx)...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, &sdk.Error{Code: sdk.CodeInternalError, Reason: "DockerMissing", Message: "the docker program is not on the PATH"}
		}
		return nil, fmt.Errorf("docker %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

// resource is what docker inspect tells of a network, volume or container.
type resource struct {
	ID       string            `json:"Id"`
	Name     string            `json:"Name"`
	Driver   string            `json:"Driver"`
	Internal bool              `json:"Internal"`
	Labels   map[string]string `json:"Labels"`
	Options  map[string]string `json:"Options"`
	Config   struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		// Status is the state in a word, such as running or removing.
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		Restarting bool   `json:"Restarting"`
		ExitCode   int    `json:"ExitCode"`
		Health     *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	HostConfig struct {
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	Mounts []mount `json:"Mounts"`
}

// mount is what docker inspect tells of a mount of a container.
type mount struct {
	Type        string `json:"Type"`
	Name        string `json:"Name"`
	Destination string `json:"Destination"`
}

// policy returns the restart policy of a container.
func (r *resource) policy() string { return cmp.Or(r.HostConfig.RestartPolicy.Name, "no") }

// labels returns the labels of a network or volume, or of the config of a
// container.
func (r *resource) labels() map[string]string {
	if r.Config.Labels != nil {
		return r.Config.Labels
	}
	return r.Labels
}

// removalLooks bounds how often find looks again, every 100ms, at a container that
// Docker is removing.
const removalLooks = 100

// find returns the network, volume or container (what) whose name is
// name, or nil when there is none. A container that is being removed can be
// neither started nor removed, so it is waited for until it is gone.
func find(ctx context.Context, docker dockerFunc, what, name string) (*resource, error) {
	for n := 1; ; n++ {
		r, err := look(ctx, docker, what, name)
		if r == nil || r.State.Status != "removing" || n == removalLooks {
			return r, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// look is find without the wait. The name filter of docker ls matches
// parts of names, so the list is read for the exact name before inspect,
// which cannot tell a missing resource from another failure.
func look(ctx context.Context, docker dockerFunc, what, name string) (*resource, error) {
	format := "{{.Name}}"
	ls := []string{what, "ls", "--filter=name=" + name}
	if what == "container" {
		format = "{{.Names}}"
		ls = append(ls, "--all")
	}
	listed := func() (bool, error) {
		out, err := docker(ctx, append(ls, "--format="+format)...)
		return slices.Contains(strings.Split(strings.TrimSpace(string(out)), "\n"), name), err
	}
	if there, err := listed(); err != nil || !there {
		return nil, err
	}
	out, err := docker(ctx, what, "inspect", "--", name)
	if err != nil {
		if there, lerr := listed(); lerr == nil && !there {
			// It went since.
			return nil, nil
		}
		return nil, err
	}
	var rs []resource
	if err := json.Unmarshal(out, &rs); err != nil {
		return nil, fmt.Errorf("read docker %s inspect of %s: %w", what, name, err)
	}
	if len(rs) != 1 {
		return nil, fmt.Errorf("docker %s inspect of %s gave %d results", what, name, len(rs))
	}
	return &rs[0], nil
}

// owned says whether r, found by the name that the object o names, may be
// changed by a Run of the Store whose fencingScope is scope: only when it
// carries the mark of that Store, and, for a network or volume, was
// created for o. A resource without a mark was made outside up1x, and is a
// Conflict too.
func owned(r *resource, what, name string, o *sdk.Object, scope string) error {
	if err := marked(r, what, name); err != nil {
		return err
	}
	if err := sdk.CheckScope(r.labels()[scopeLabel], scope); err != nil {
		return err
	}
	return sameObject(r, what, name, o)
}

// adoptable says whether the adopt of req may take over r, which must
// carry the mark of a Store: up1x never takes over what it did not create.
func adoptable(r *resource, what, name string, req *sdk.Request) error {
	if err := marked(r, what, name); err != nil {
		return err
	}
	if err := sdk.CheckAdopt(r.labels()[scopeLabel], req); err != nil {
		return err
	}
	return sameObject(r, what, name, &req.Object)
}

func marked(r *resource, what, name string) error {
	if r.labels()[scopeLabel] != "" {
		return nil
	}
	return &sdk.Error{
		Code: sdk.CodeConflict, Reason: "NotCreatedByUp1x",
		Message: fmt.Sprintf("docker %s %s exists and up1x did not create it; refer to it with the annotation up1x.dev/ownership: observed, or remove it", what, name),
	}
}

func sameObject(r *resource, what, name string, o *sdk.Object) error {
	found := r.labels()[objectLabel]
	if found == "" || found == objectID(o) {
		return nil
	}
	return &sdk.Error{
		Code: sdk.CodeConflict, Reason: "OtherObject",
		Message: fmt.Sprintf("docker %s %s belongs to %s, not %s", what, name, found, objectID(o)),
	}
}

// objectID names o in objectLabel.
func objectID(o *sdk.Object) string { return o.Kind + "/" + o.Name() }

// sameDriver says whether the driver Docker reports is want: Docker gives
// the driver of a plugin with its tag, such as vieux/sshfs:latest.
func sameDriver(got, want string) bool {
	return got == want || !strings.Contains(want[strings.LastIndex(want, "/")+1:], ":") && got == want+":latest"
}

// scopeOf returns the fencingScope of the Run, which every resource it
// creates is marked with.
func scopeOf(r *sdk.Request) (string, error) {
	if r.FencingScope == "" {
		return "", sdk.Errorf("NoFencingScope", "the Run holds no lease on its target, so it has no fencingScope to mark what it creates with")
	}
	return r.FencingScope, nil
}

// labelArgs returns a --label argument for each label, sorted, the mark
// of scope, and the label that names o.
func labelArgs(labels map[string]any, scope string, o *sdk.Object) []string {
	var out []string
	for _, k := range sortedKeys(labels) {
		out = append(out, "--label="+k+"="+fmt.Sprint(labels[k]))
	}
	return append(out, "--label="+scopeLabel+"="+scope, "--label="+objectLabel+"="+objectID(o))
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// sameLabels says whether the labels of a resource, less those of up1x,
// are want.
func sameLabels(got map[string]string, want map[string]any) bool {
	n := 0
	for k, v := range got {
		if strings.HasPrefix(k, "dev.up1x.") {
			continue
		}
		n++
		if w, ok := want[k]; !ok || fmt.Sprint(w) != v {
			return false
		}
	}
	return n == len(want)
}

// dockerName returns the name of the resource of o in Docker: spec.name,
// or the name of the object.
func dockerName(o *sdk.Object) string {
	if n, _ := o.Spec["name"].(string); n != "" {
		return n
	}
	return o.Name()
}
