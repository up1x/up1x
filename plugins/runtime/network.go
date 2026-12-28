package runtime

import (
	"context"
	"fmt"

	"github.com/up1x/up1x/sdk"
)

// writesOutputs returns apply, the converge of a Network or a Volume, made to
// write its outputs to the status too, where other objects read them.
func writesOutputs(apply sdk.ActionFunc) sdk.ActionFunc {
	return func(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
		res, err := apply(ctx, r)
		if err != nil {
			return nil, err
		}
		st := withReady(r.Object.Status, "True", "Found")
		st["outputs"] = res.Outputs
		_, err = r.SetStatus(ctx, r.Object.Ref(), st)
		return res, err
	}
}

// networkApply creates the network of r.Object, or creates it again when
// its driver, internal or labels changed. Docker refuses to remove a
// network that a container is on, and the Run then fails.
func (p *plugin) networkApply(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	return p.ensureNetwork(ctx, r, false)
}

// networkAdopt creates the network again with the mark of this Store when
// another Store marked it.
func (p *plugin) networkAdopt(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	return p.ensureNetwork(ctx, r, true)
}

func (p *plugin) ensureNetwork(ctx context.Context, r *sdk.Request, adopt bool) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	name := dockerName(&r.Object)
	spec := r.Object.Spec
	driver, _ := spec["driver"].(string)
	internal, _ := spec["internal"].(bool)
	labels, _ := spec["labels"].(map[string]any)
	out := &sdk.Result{Outputs: map[string]any{"name": name}}
	n, err := find(ctx, p.docker, "network", name)
	if err != nil {
		return nil, err
	}
	if n != nil {
		if adopt {
			err = adoptable(n, "network", name, r)
		} else {
			err = owned(n, "network", name, &r.Object, scope)
		}
		if err != nil {
			return nil, err
		}
		if n.Labels[scopeLabel] == scope && n.Labels[objectLabel] == objectID(&r.Object) &&
			sameDriver(n.Driver, driver) && n.Internal == internal && sameLabels(n.Labels, labels) {
			return out, nil
		}
		if _, err := p.docker(ctx, "network", "rm", "--", name); err != nil {
			return nil, err
		}
	} else if adopt {
		// Nothing to take over: the converge creates it.
		return out, nil
	}
	args := []string{"network", "create", "--driver=" + driver}
	if internal {
		args = append(args, "--internal")
	}
	args = append(append(args, labelArgs(labels, scope, &r.Object)...), "--", name)
	if _, err := p.docker(ctx, args...); err != nil {
		return nil, err
	}
	return out, nil
}

// networkRemove removes the network of r.Object, which up1x must have
// created for this Store. A network that is gone already is fine.
func (p *plugin) networkRemove(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	return p.remove(ctx, r, "network")
}

// remove removes the network or volume (what) of r.Object.
func (p *plugin) remove(ctx context.Context, r *sdk.Request, what string) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	name := dockerName(&r.Object)
	n, err := find(ctx, p.docker, what, name)
	if err != nil || n == nil {
		return &sdk.Result{}, err
	}
	if err := owned(n, what, name, &r.Object, scope); err != nil {
		return nil, err
	}
	_, err = p.docker(ctx, what, "rm", "--", name)
	return &sdk.Result{}, err
}

// volumeApply creates the volume of r.Object. A volume is never created
// again, as that would lose its data: one whose driver, options or labels
// differ from the spec fails the Run.
func (p *plugin) volumeApply(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	scope, err := scopeOf(r)
	if err != nil {
		return nil, err
	}
	name := dockerName(&r.Object)
	spec := r.Object.Spec
	driver, _ := spec["driver"].(string)
	opts, _ := spec["driverOpts"].(map[string]any)
	labels, _ := spec["labels"].(map[string]any)
	out := &sdk.Result{Outputs: map[string]any{"name": name}}
	v, err := find(ctx, p.docker, "volume", name)
	if err != nil {
		return nil, err
	}
	if v != nil {
		if err := owned(v, "volume", name, &r.Object, scope); err != nil {
			return nil, err
		}
		if !sameDriver(v.Driver, driver) || !sameLabels(v.Options, opts) || !sameLabels(v.Labels, labels) {
			return nil, &sdk.Error{
				Code: sdk.CodeConflict, Reason: "VolumeChanged",
				Message: "docker volume " + name + " exists with another driver, driverOpts or labels; a volume is never created again, so remove it first",
			}
		}
		return out, nil
	}
	args := []string{"volume", "create", "--driver=" + driver}
	for _, k := range sortedKeys(opts) {
		args = append(args, "--opt="+k+"="+fmt.Sprint(opts[k]))
	}
	args = append(append(args, labelArgs(labels, scope, &r.Object)...), "--", name)
	if _, err := p.docker(ctx, args...); err != nil {
		return nil, err
	}
	return out, nil
}

// volumeRemove removes the volume of r.Object and its data.
func (p *plugin) volumeRemove(ctx context.Context, r *sdk.Request) (*sdk.Result, error) {
	return p.remove(ctx, r, "volume")
}
