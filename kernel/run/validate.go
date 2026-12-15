package run

import (
	"context"

	"github.com/up1x/up1x/kernel/plugin"
)

// Validate asks the plugin named name, outside any Run, whether the object
// of p is valid. The instance asked is never the one that keeps root. A ctx
// without a deadline gives the plugin the default time of a call.
func (iv *Invoker) Validate(ctx context.Context, name string, p plugin.ValidateParams) (plugin.ValidateResult, error) {
	var res plugin.ValidateResult
	inst, err := iv.opts.Plugins.Get(ctx, name)
	if err != nil {
		return res, err
	}
	err = inst.Call(ctx, plugin.MethodObjectValidate, p, &res)
	return res, err
}
