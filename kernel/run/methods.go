package run

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// kernelStatus are the members of a status that only the kernel writes.
var kernelStatus = []string{"results", "convergedGeneration", "ownership", "deletionRequested"}

// kernelConditions are the conditions that only the kernel writes.
var kernelConditions = []string{"DeletionBlocked", "PruneDenied", "PruneRejected"}

// unknownMember marks a value the kernel does not know yet; only the kernel
// writes it.
const unknownMember = "up1x.dev/unknown"

// Handle answers a call of a plugin instance to the kernel. It is the
// Handler of a plugin.Manager. Methods the kernel does not support yet are
// answered with CodeMethodNotFound.
func (iv *Invoker) Handle(ctx context.Context, method string, params jsontext.Value) (any, error) {
	inst := plugin.InstanceFrom(ctx)
	if inst == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeInternalError, "", "call from no plugin instance")
	}
	if inst.Outdated() && !iv.holdsToken(inst, params) {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, ReasonInstanceReplaced,
			fmt.Sprintf("another version of plugin %s is installed; this instance only ends the Runs it has", inst.Plugin()))
	}
	switch method {
	case plugin.MethodRunLog:
		var p plugin.LogParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return nil, iv.log(ctx, inst, p)
	case plugin.MethodRunProgress:
		var p plugin.ProgressParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		b, err := iv.binding(inst, p.RunToken)
		if err != nil {
			return nil, err
		}
		if b.resolves {
			// What it reports may hold the value before the kernel
			// knows it.
			return nil, nil
		}
		p.Message = b.masker.String(p.Message)
		b.mu.Lock()
		b.progress = p
		b.mu.Unlock()
		iv.opts.Follow(b.run, "progress", p.Message)
		return nil, nil
	case plugin.MethodObjectStatus:
		return decodeThen(params, func(p plugin.StatusParams) (any, error) { return iv.writeStatus(ctx, inst, p) })
	case plugin.MethodSecretResolve:
		return decodeThen(params, func(p plugin.SecretResolveParams) (any, error) { return iv.resolveSecret(ctx, inst, p) })
	case plugin.MethodPrivilegeAccepted:
		var p plugin.PrivilegeAcceptedParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return iv.privilegeAccepted(inst, p)
	case plugin.MethodSecretMask:
		var p plugin.SecretMaskParams
		if err := decodeParams(params, &p); err != nil {
			return nil, err
		}
		return iv.maskSecrets(inst, p)
	case plugin.MethodInputRequest:
		return decodeThen(params, func(p plugin.InputRequestParams) (any, error) { return iv.requestInput(ctx, inst, p) })
	case plugin.MethodObjectGet:
		return decodeThen(params, func(p plugin.ObjectGetParams) (any, error) { return iv.getObject(ctx, inst, p) })
	case plugin.MethodObjectList:
		return decodeThen(params, func(p plugin.ObjectListParams) (any, error) { return iv.listObjects(ctx, inst, p) })
	case plugin.MethodObjectWatch:
		return decodeThen(params, func(p plugin.ObjectWatchParams) (any, error) { return iv.watchObjects(ctx, inst, p) })
	case plugin.MethodBlobGet:
		return decodeThen(params, func(p plugin.BlobGetParams) (any, error) { return iv.getBlob(ctx, inst, p) })
	case plugin.MethodRunCheckpoint:
		return decodeThen(params, func(p plugin.CheckpointParams) (any, error) { return iv.keepCheckpoint(ctx, inst, p) })
	case plugin.MethodRunCreate:
		return decodeThen(params, func(p plugin.RunCreateParams) (any, error) { return iv.createRun(ctx, inst, p) })
	case plugin.MethodEventEmit:
		return decodeThen(params, func(p plugin.EventEmitParams) (any, error) { return iv.emitEvent(ctx, inst, p) })
	case plugin.MethodEventWatch:
		return decodeThen(params, func(p plugin.EventWatchParams) (any, error) { return iv.watchEvents(ctx, inst, p) })
	}
	return nil, jsonrpc.NewError(jsonrpc.CodeMethodNotFound, "NotSupported", "method "+method+" is not supported yet")
}

// holdsToken reports whether params carry a runToken live on inst.
func (iv *Invoker) holdsToken(inst *plugin.Instance, params jsontext.Value) bool {
	var p struct {
		RunToken string `json:"runToken"`
	}
	if err := jsonv2.Unmarshal(params, &p); err != nil || p.RunToken == "" {
		return false
	}
	_, err := iv.binding(inst, p.RunToken)
	return err == nil
}

// decodeThen decodes params and hands them to f.
func decodeThen[P any](params jsontext.Value, f func(P) (any, error)) (any, error) {
	var p P
	if err := decodeParams(params, &p); err != nil {
		return nil, err
	}
	return f(p)
}

func decodeParams(params jsontext.Value, dst any) error {
	if err := value.Unmarshal(params, dst); err != nil {
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", err.Error())
	}
	return nil
}

// binding returns the live binding of token, which must belong to inst.
func (iv *Invoker) binding(inst *plugin.Instance, token string) (*binding, error) {
	iv.mu.Lock()
	b := iv.tokens[token]
	iv.mu.Unlock()
	if b == nil || b.instance != inst {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, "InvalidRunToken", "the runToken is not live on this instance")
	}
	return b, nil
}

func (iv *Invoker) log(ctx context.Context, inst *plugin.Instance, p plugin.LogParams) error {
	b, err := iv.binding(inst, p.RunToken)
	if err != nil {
		return err
	}
	if p.Stream != "stdout" && p.Stream != "stderr" {
		return jsonrpc.NewError(jsonrpc.CodeInvalidParams, "InvalidParams", "stream is stdout or stderr, not "+p.Stream)
	}
	return iv.writeLog(ctx, b, p.Stream, b.complete(p.Stream, p.Data))
}

// maxPartialLine is how much of a line without its end the kernel holds
// back before it masks and writes it all the same.
const maxPartialLine = 64 << 10

// maxHeldLog is how much of each stream of its log a child Run that
// resolves a value holds until its invoke ends; the rest is dropped.
const maxHeldLog = 1 << 20

// maxLogEntry is the most an entry of a log holds, so that one message holds
// it, however much a plugin writes at once.
const maxLogEntry = 1 << 20

// complete returns the part of the log of stream, data with what came
// before it, that may be masked and written now: whole lines that end
// before the last bytes a secret could still be cut in, as long as no
// secret spans the cut. The rest waits for more, so that a secret is
// masked even when the plugin sends it in pieces, across lines or not.
// A line that grows past maxPartialLine is cut anyway, never inside a
// secret.
func (b *binding) complete(stream, data string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := b.partial[stream] + data
	if b.partial == nil {
		b.partial = map[string]string{}
	}
	if b.resolves {
		// The log may hold the value before the kernel knows it: it is
		// written once the invoke ended, masked, up to maxHeldLog.
		b.partial[stream] = text[:characterAt(text, maxHeldLog)]
		return ""
	}
	limit := len(text) - b.masker.Hold()
	end := lineEnd(text, limit)
	for end > 0 {
		c := b.masker.Cut(text, end)
		if c == end {
			break
		}
		end = lineEnd(text, c)
	}
	if len(text)-end > maxPartialLine {
		// A secret begins with a character, so Cut still ends at one.
		end = b.masker.Cut(text, characterAt(text, limit))
	}
	b.partial[stream] = text[end:]
	return text[:end]
}

// characterAt returns at, or where the character of text begins that at would cut
// in two, or the end of text when that comes first.
func characterAt(text string, at int) int {
	if at >= len(text) {
		return len(text)
	}
	at = max(at, 0)
	for at > 0 && !utf8.RuneStart(text[at]) {
		at--
	}
	return at
}

// lineEnd returns where the last line of text that ends before limit
// ends, or 0.
func lineEnd(text string, limit int) int {
	if limit <= 0 {
		return 0
	}
	return strings.LastIndexByte(text[:min(limit, len(text))], '\n') + 1
}

// flushLog writes what the log of b holds back without a line end, once
// the invoke ended.
func (iv *Invoker) flushLog(ctx context.Context, b *binding) {
	b.mu.Lock()
	partial := b.partial
	b.partial = nil
	b.mu.Unlock()
	if b.resolves {
		for stream, text := range partial {
			// A log that was cut at maxHeldLog may end within a secret, which the
			// kernel did not know then.
			if len(text) > maxHeldLog-utf8.UTFMax {
				partial[stream] = text[:b.masker.Cut(text, characterAt(text, len(text)-b.masker.Hold()))]
			}
		}
	}
	for _, stream := range []string{"stdout", "stderr"} {
		// The invoke ended: a log that cannot be written now is lost, as
		// a run/log notification that fails is.
		_ = iv.writeLog(ctx, b, stream, partial[stream])
	}
}

// writeLog masks text and adds it to the log of b, or gives it to the
// followers of an ephemeral Run.
func (iv *Invoker) writeLog(ctx context.Context, b *binding, stream, text string) error {
	if text == "" {
		return nil
	}
	text = b.masker.Text(text)
	if b.logs == kinds.LogsEphemeral {
		iv.opts.Follow(b.run, stream, text)
		return nil
	}
	return iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		for rest := text; rest != ""; {
			n := characterAt(rest, maxLogEntry)
			if _, err := tx.AppendLog(ctx, b.runUID, stream, []byte(rest[:n])); err != nil {
				return err
			}
			rest = rest[n:]
		}
		return nil
	})
}

// logLongError adds the message of err, with which a plugin answered, to the stored
// log of b when the error of the Run does not hold all of it.
func (iv *Invoker) logLongError(ctx context.Context, b *binding, err error) {
	e, ok := errors.AsType[*jsonrpc.Error](err)
	if ok && len(b.masker.Text(e.Message)) > maxErrorText && b.logs != kinds.LogsEphemeral && !b.resolves {
		_ = iv.writeLog(ctx, b, "stderr", e.Message+"\n")
	}
}

// writeStatus writes the status a plugin wants for an object of a kind it
// owns, keeping what the kernel owns.
func (iv *Invoker) writeStatus(ctx context.Context, inst *plugin.Instance, p plugin.StatusParams) (any, error) {
	var masker *secret.Masker
	madeBy := ""
	if p.RunToken != "" {
		b, err := iv.binding(inst, p.RunToken)
		if err != nil {
			return nil, err
		}
		masker, madeBy = b.masker, b.run
	}
	cat := iv.catalog.Load()
	if cat == nil {
		return nil, jsonrpc.NewError(jsonrpc.CodeWaiting, ConditionWorkspaceNotLoaded, ErrWorkspaceNotLoaded.Error())
	}
	k, err := cat.ForObject(p.Object.APIVersion, p.Object.Kind)
	if err != nil || !rbac.PluginMay(inst.Plugin(), k) {
		return nil, jsonrpc.NewError(jsonrpc.CodeDenied, "NotOwner",
			fmt.Sprintf("plugin %s does not own kind %s", inst.Plugin(), p.Object.Kind))
	}
	if err := checkPluginStatus(p.Status); err != nil {
		return nil, err
	}
	// Sensitive outputs are kept in Secrets that go with the object.
	var held heldOutputs
	if outputs, ok := p.Status["outputs"].(map[string]any); ok {
		outputs, held = iv.holdOutputs(ctx, k.StatusOutputs, p.Object.Kind, p.Object.Name, outputs, masker)
		if held.err != nil {
			return nil, jsonrpc.NewError(jsonrpc.CodeInternalError, ReasonSecretKeyUnavailable, held.err.Error())
		}
		p.Status = maps.Clone(p.Status)
		p.Status["outputs"] = outputs
	}
	ns := p.Object.Namespace
	if ns == "" {
		ns = object.DefaultNamespace
	}
	key := object.Key{APIVersion: p.Object.APIVersion, Kind: p.Object.Kind, Namespace: ns, Name: p.Object.Name}
	var out store.Record
	var made []string
	err = iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		tx.MadeBy(madeBy)
		var err error
		out, made, err = iv.storeStatus(ctx, tx, k, key, madeBy, p, masker, held)
		return err
	})
	if err == nil && iv.opts.Submit != nil {
		for _, name := range made {
			iv.opts.Submit(name)
		}
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return nil, jsonrpc.NewError(jsonrpc.Code(e.Code), e.Reason, e.Message)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", fmt.Sprintf("%s/%s not found", p.Object.Kind, p.Object.Name))
	case errors.Is(err, store.ErrConflict):
		return nil, jsonrpc.NewError(jsonrpc.CodeConflict, "Conflict", err.Error())
	case err != nil:
		return nil, err
	}
	return plugin.StatusResult{ResourceVersion: out.Object.Metadata.ResourceVersion}, nil
}

// storeStatus writes, within tx, the status of p into the object of key, of the
// kind k, masked by masker, and keeps the sensitive outputs held. madeBy is the
// name of the Run that p has the token of. It returns the object and the Runs that
// this makes outside a Run.
func (iv *Invoker) storeStatus(ctx context.Context, tx *store.Tx, k *catalog.Kind, key object.Key, madeBy string, p plugin.StatusParams, masker *secret.Masker, held heldOutputs) (store.Record, []string, error) {
	rec, err := tx.Get(ctx, key)
	if err != nil {
		return store.Record{}, nil, err
	}
	if p.RunToken == "" {
		if err := iv.checkReconciled(rec); err != nil {
			return store.Record{}, nil, err
		}
	}
	if err := checkGivenRefs(ctx, tx, k, rec, held.given); err != nil {
		return store.Record{}, nil, err
	}
	if err := keepSecrets(ctx, tx, held.sealer, rec.Object, "/status/outputs", "", held.held); err != nil {
		return store.Record{}, nil, err
	}
	before := rec.Object.Status["outputs"]
	rec.Object.Status, rec.HeldReady = mergeStatus(rec.Object.Status, maskStatus(masker, k.StatusOutputs, p.Status))
	out, err := tx.Update(ctx, rec, nil)
	if err != nil {
		return store.Record{}, nil, err
	}
	if p.RunToken != "" {
		if !reflect.DeepEqual(before, out.Object.Status["outputs"]) {
			err = outputsChanged(ctx, tx, madeBy, out)
		}
		return out, nil, err
	}
	// Outputs that change outside a Run are drift: the objects that refer to
	// them render again, in the same transaction.
	var made []string
	if iv.opts.OutsideRun != nil {
		if made, err = iv.opts.OutsideRun(ctx, tx, key); err != nil {
			return store.Record{}, nil, err
		}
	}
	iv.wroteReconciled(out)
	return out, made, nil
}

// outputsChanged notes, within tx, that the Run named name changed the outputs of
// rec, so that the objects that refer to them render again once it has ended.
// Those of a Run of a lifecycle always do, and those of an object other than its
// target do not.
func outputsChanged(ctx context.Context, tx *store.Tx, name string, rec store.Record) error {
	c, err := Get(ctx, tx, name)
	if err != nil || c.Spec.Target.UID != rec.Object.Metadata.UID || c.Lifecycle() != "" || c.Spec.DryRun ||
		c.Status.Phase.Final() || c.Record.Object.Metadata.Labels[LabelSettle] != "" {
		return err
	}
	run := c.Record
	run.Object.Metadata.Labels = maps.Clone(run.Object.Metadata.Labels)
	run.Object.Metadata.Labels[LabelSettle] = SettleOutputs
	_, err = tx.Update(ctx, run, nil)
	return err
}

// checkPluginStatus refuses a status that writes what the kernel owns, or
// whose outputs break the number rule or carry the kernel's unknown
// marker.
func checkPluginStatus(st map[string]any) error {
	for _, k := range kernelStatus {
		if _, ok := st[k]; ok {
			return jsonrpc.NewError(jsonrpc.CodeDenied, "KernelOwnedStatus", "status."+k+" is written by the kernel only")
		}
	}
	if conds, ok := st["conditions"].([]any); ok {
		for _, c := range conds {
			m, _ := c.(map[string]any)
			if t, _ := m["type"].(string); slices.Contains(kernelConditions, t) {
				return jsonrpc.NewError(jsonrpc.CodeDenied, "KernelOwnedStatus", "condition "+t+" is written by the kernel only")
			}
		}
	}
	if out, ok := st["outputs"]; ok {
		if err := checkNumbers(out, "/status/outputs"); err != nil {
			return jsonrpc.NewError(jsonrpc.CodeInvalidInput, "InvalidOutput", err.Error())
		}
		if hasMember(out, unknownMember) {
			return jsonrpc.NewError(jsonrpc.CodeInvalidInput, "InvalidOutput", "status.outputs may not hold "+unknownMember+", which only the kernel writes")
		}
	}
	return nil
}

func hasMember(v any, name string) bool {
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x[name]; ok {
			return true
		}
		for _, e := range x {
			if hasMember(e, name) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if hasMember(e, name) {
				return true
			}
		}
	}
	return false
}

// mergeStatus returns the status a plugin wants, with what the kernel owns
// in old kept: its members and its conditions, and the condition Ready while the
// kernel says with it that a webhook takes no requests. That of the plugin is
// then returned apart, for when the webhook takes them.
func mergeStatus(old, want map[string]any) (status, heldReady map[string]any) {
	out := maps.Clone(want)
	if out == nil {
		out = map[string]any{}
	}
	for _, k := range kernelStatus {
		if v, ok := old[k]; ok {
			out[k] = v
		}
	}
	oldConds, _ := old["conditions"].([]any)
	var kept []any
	for _, c := range oldConds {
		m, _ := c.(map[string]any)
		if t, _ := m["type"].(string); slices.Contains(kernelConditions, t) || ofWebhook(m) {
			kept = append(kept, c)
		}
	}
	if len(kept) > 0 {
		conds, _ := out["conditions"].([]any)
		if slices.ContainsFunc(kept, ofWebhook) {
			conds, heldReady = withoutReady(conds)
		}
		out["conditions"] = append(slices.Clone(conds), kept...)
	}
	return out, heldReady
}
