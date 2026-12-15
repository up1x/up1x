package run

import (
	"context"
	"errors"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/plugin"
)

// Validate asks the plugin named name, outside any Run, whether the object
// of p is valid. The instance asked is never the one that keeps root. A ctx
// without a deadline gives the plugin the default time of a call. A plugin
// that does not know object/validate finds no problem, as one that validates
// no kind.
func (iv *Invoker) Validate(ctx context.Context, name string, p plugin.ValidateParams) (plugin.ValidateResult, error) {
	var res plugin.ValidateResult
	inst, err := iv.opts.Plugins.Get(ctx, name)
	if err != nil {
		return res, err
	}
	err = inst.Call(ctx, plugin.MethodObjectValidate, p, &res)
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok && e.Code == jsonrpc.CodeMethodNotFound {
		return plugin.ValidateResult{}, nil
	}
	return res, err
}
