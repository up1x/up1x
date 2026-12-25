package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
)

// pollInterval is how often a command looks at a Run it waits for.
const pollInterval = 100 * time.Millisecond

func cmdApply(ctx context.Context, s *session, f *flags) error {
	if len(f.args) > 0 {
		return usage("apply takes no arguments: the kernel reads the workspace files itself")
	}
	layer, err := s.layer(f)
	if err != nil {
		return err
	}
	p := api.ApplyWorkspaceParams{
		Entry: s.entry.Name, Layer: layer, NoLayer: f.noLayer, Locked: f.locked, Offline: f.offline, Force: f.force, DryRun: f.dryRun,
		SaveOnly: f.saveOnly, NoPrune: f.noPrune, RetryPrune: f.retryPrune, NoSudoCache: f.noSudoCache,
	}
	if err := s.tellServer(ctx); err != nil {
		return err
	}
	var res apply.WorkspaceResult
	if err := s.call(ctx, api.MethodApplyWorkspace, p, &res); err != nil {
		return err
	}
	var warned []string
	// What an item stands for may change between the question and the apply,
	// as with a new tag: the new table is another question.
	for res.NeedsConfirmation != nil && !f.dryRun {
		// What the user confirms may be what a warning is about.
		printWarnings(s, unsaid(res.Warnings, warned))
		warned = append(warned, res.Warnings...)
		switch {
		case s.agent:
			return errors.New(msg(msgAgentNoConfirm))
		case !s.interactive():
			printTable(s, res.NeedsConfirmation)
			return usage("%s", msg(msgNeedsConfirm))
		}
		printTable(s, res.NeedsConfirmation)
		if !s.ask(msg(msgConfirmQuestion)) {
			return &exitError{code: ExitFailed}
		}
		p.Confirm = res.NeedsConfirmation.Digest
		res = apply.WorkspaceResult{}
		if err := s.call(ctx, api.MethodApplyWorkspace, p, &res); err != nil {
			return err
		}
	}
	if f.output != "" {
		return s.print(res, f.output)
	}
	printChanges(s, res.Changes)
	if res.PrunePostponed > 0 {
		say(s.env.Stdout, "%s\n", msg(msgPrunePostponed, res.PrunePostponed))
	}
	printWarnings(s, unsaid(res.Warnings, warned))
	if f.dryRun {
		return nil
	}
	return s.awaitAll(ctx, res.Runs, f.wait)
}

// layer returns the layer that --layer or UP1X_LAYER names, or none.
func (s *session) layer(f *flags) (string, error) {
	switch {
	case len(f.layers) > 1:
		return "", usage("--layer is given %d times; at most one layer is active", len(f.layers))
	case len(f.layers) == 1 && f.noLayer:
		return "", usage("--layer and --no-layer cannot both be given")
	case len(f.layers) == 1:
		return f.layers[0], nil
	case f.noLayer:
		return "", nil
	}
	return s.env.getenv("UP1X_LAYER"), nil
}

func printChanges(s *session, changes []apply.Change) {
	shown := 0
	for _, c := range changes {
		if c.Op == apply.OpNone && c.Converge == nil && c.Prune == nil && len(c.Warnings) == 0 {
			continue
		}
		shown++
		line := fmt.Sprintf("%s %s/%s", c.Op, c.Target.Kind, c.Target.Name)
		if c.Converge != nil {
			line += fmt.Sprintf(" (%s)", c.Converge.Action)
		}
		if c.Prune != nil {
			line += fmt.Sprintf(" (prune, %s)", c.Prune.Traits.Reversibility)
		}
		say(s.env.Stdout, "%s\n", line)
		for _, w := range c.Warnings {
			say(s.env.Stdout, "  warning: %s\n", sudoers.Printable(w))
		}
	}
	if shown == 0 {
		say(s.env.Stdout, "%s\n", msg(msgNoChanges))
	}
}

// unsaid returns the warnings that said does not hold.
func unsaid(warnings, said []string) []string {
	return slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return slices.Contains(said, w) })
}

func printWarnings(s *session, warnings []string) {
	for _, w := range warnings {
		say(s.env.Stderr, "warning: %s\n", sudoers.Printable(w))
	}
}

func cmdTrust(ctx context.Context, s *session, f *flags) error {
	if len(f.args) > 0 {
		return usage("trust takes no arguments")
	}
	var res apply.TrustResult
	if err := s.call(ctx, api.MethodTrust, api.TrustParams{Entry: s.entry.Name, Offline: f.offline}, &res); err != nil {
		return err
	}
	if f.output != "" {
		return s.print(res, f.output)
	}
	printWarnings(s, res.Warnings)
	if res.Table != nil {
		printTable(s, res.Table)
	}
	where := s.entry.Dir
	if s.remote != nil {
		where = "of the server " + s.remote.Name
	}
	say(s.env.Stdout, "%s\n", msg(msgTrusted, where))
	return nil
}

func cmdGet(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 1 {
		return usage("usage: up1x get <kind>/<name> or up1x get <kind>")
	}
	kindText, name, hasName := strings.Cut(f.args[0], "/")
	if hasName && name == "" {
		return usage("%q is not <kind>/<name>", f.args[0])
	}
	if f.rendered && (f.watch || !hasName) {
		return usage("usage: up1x get <kind>/<name> --rendered")
	}
	k, err := s.kind(ctx, kindText)
	if err != nil {
		return err
	}
	if hasName {
		ref := api.Ref{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}
		if k.Names.Kind == kinds.Run {
			if ref.Name, err = s.runName(ctx, name); err != nil {
				return err
			}
		}
		if f.watch {
			return s.watch(ctx, k, ref.Name, f.output)
		}
		if f.rendered {
			return s.rendered(ctx, ref, f.output)
		}
		var raw jsontext.Value
		if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &raw); err != nil {
			return err
		}
		if f.output != "" {
			return s.printRaw(raw, f.output)
		}
		var o object.Object
		if err := value.Unmarshal(raw, &o); err != nil {
			return err
		}
		printObjects(s, k, []object.Object{o})
		return nil
	}
	if f.watch {
		return s.watch(ctx, k, "", f.output)
	}
	list, err := s.listAll(ctx, k.APIVersion, k.Names.Kind)
	if err != nil {
		return err
	}
	if f.output != "" {
		return s.print(list, f.output)
	}
	printObjects(s, k, list.Items)
	return nil
}

// printObjects writes a table of objects, with the columns of their kind.
func printObjects(s *session, k *api.KindInfo, objs []object.Object) {
	rows := [][]string{headOf(k)}
	for _, o := range objs {
		rows = append(rows, rowOf(k, o))
	}
	printRows(s.env.Stdout, rows)
}

// headOf returns the head of a table of objects of the kind k.
func headOf(k *api.KindInfo) []string {
	head := []string{"NAME"}
	for _, c := range k.Columns {
		head = append(head, strings.ToUpper(c.Name))
	}
	return head
}

// rowOf returns the row of o, an object of the kind k, in such a table.
func rowOf(k *api.KindInfo, o object.Object) []string {
	name := o.Metadata.Name
	if o.Kind == kinds.Run || o.Kind == kinds.Input {
		name = shortID(o.Metadata.Name)
	}
	row := []string{name}
	for _, c := range k.Columns {
		row = append(row, field(o, c.Path))
	}
	return row
}

// printRows writes rows as a table whose columns are aligned. Nothing in a
// cell controls the terminal.
func printRows(w io.Writer, rows [][]string) {
	printAligned(w, rows, make([]int, len(rows[0])))
}

// printAligned is printRows with columns of at least widths, which it widens
// to those of rows.
func printAligned(w io.Writer, rows [][]string, widths []int) {
	for _, r := range rows {
		for i, c := range r {
			c = sudoers.Printable(c)
			r[i] = c
			widths[i] = max(widths[i], len(c))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			if i > 0 {
				b.WriteString("   ")
			}
			if i < len(r)-1 {
				fmt.Fprintf(&b, "%-*s", widths[i], c)
			} else {
				b.WriteString(c)
			}
		}
		say(w, "%s\n", b.String())
	}
}

// field returns the value at path, written .spec.image, in o.
func field(o object.Object, path string) string {
	m, err := toMap(o)
	if err != nil {
		return ""
	}
	var v any = m
	for part := range strings.SplitSeq(strings.TrimPrefix(path, "."), ".") {
		mm, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = mm[part]
	}
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case map[string]any, []any:
		b, _ := jcs.Marshal(v)
		return string(b)
	default:
		return fmt.Sprint(v)
	}
}

func toMap(o object.Object) (map[string]any, error) {
	b, err := jcs.Marshal(o)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, value.Unmarshal(b, &m)
}

func cmdDelete(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 1 {
		return usage("usage: up1x delete <kind>/<name>")
	}
	ref, err := s.target(ctx, f.args[0])
	if err != nil {
		return err
	}
	var res apply.Result
	p := api.DeleteParams{Targets: []render.ObjectRef{{APIVersion: ref.APIVersion, Kind: ref.Kind, Name: ref.Name}}, DryRun: f.dryRun}
	if err := s.call(ctx, api.MethodDelete, p, &res); err != nil {
		return err
	}
	if f.output != "" {
		return s.print(res, f.output)
	}
	printChanges(s, res.Changes)
	if f.dryRun {
		return nil
	}
	return s.awaitAll(ctx, res.Runs, f.wait)
}

// cmdAdopt takes over the resources of objects that another Store marked,
// through one Run of the adopt of each, and waits for them.
func cmdAdopt(ctx context.Context, s *session, f *flags) error {
	if len(f.args) == 0 && f.fromScope == "" {
		return usage("usage: up1x adopt <kind>/<name>... | up1x adopt --from-scope <fencingScope> [<kind>/<name>...] [--no-sudo-cache]")
	}
	p := api.AdoptParams{FromScope: f.fromScope, NoSudoCache: f.noSudoCache}
	for _, a := range f.args {
		ref, err := s.target(ctx, a)
		if err != nil {
			return err
		}
		p.Targets = append(p.Targets, render.ObjectRef{APIVersion: ref.APIVersion, Kind: ref.Kind, Name: ref.Name})
	}
	var res apply.AdoptResult
	if err := s.call(ctx, api.MethodAdopt, p, &res); err != nil {
		return err
	}
	for _, sk := range res.Skipped {
		say(s.env.Stdout, "%s\n", msg(msgAdoptSkipped, sk.Message))
	}
	return s.awaitAll(ctx, res.Runs, f.wait)
}

func cmdRun(ctx context.Context, s *session, f *flags) error {
	if len(f.args) > 0 && f.args[0] == "retry" {
		return cmdRetry(ctx, s, f)
	}
	if f.fromStart {
		return usage("--from-start goes with up1x run retry <run>")
	}
	if len(f.args) < 1 || len(f.args) > 2 {
		return usage("usage: up1x run <kind>/<name> [<action>] [--with k=v] [--inputs file] [--dry-run] [--no-sudo-cache] [-- arguments]")
	}
	ref, err := s.target(ctx, f.args[0])
	if err != nil {
		return err
	}
	p := api.RunParams{Target: ref, DryRun: f.dryRun, NoSudoCache: f.noSudoCache}
	if len(f.args) == 2 {
		p.Action = f.args[1]
	}
	if p.Inputs, err = s.inputs(f); err != nil {
		return err
	}
	if f.dashed {
		p.Args = f.afterDash
		if p.Args == nil {
			p.Args = []string{}
		}
	}
	var res api.RunResult
	if err := s.call(ctx, api.MethodRun, p, &res); err != nil {
		return err
	}
	if f.output != "" && f.dryRun {
		return s.print(res, f.output)
	}
	return s.awaitRun(ctx, res.Run.Metadata.Name, f)
}

// awaitRun is awaitAll of the Run named name. With -o the Run is then printed as it
// is, alone on standard output: what the command says meanwhile goes to standard
// error.
func (s *session) awaitRun(ctx context.Context, name string, f *flags) error {
	if f.output == "" {
		return s.awaitAll(ctx, []string{name}, f.wait)
	}
	env, terminal := s.env, s.env.terminal()
	quiet := *env
	quiet.Stdout, quiet.Terminal = env.Stderr, func() bool { return terminal }
	s.env = &quiet
	err := s.awaitAll(ctx, []string{name}, f.wait)
	s.env = env
	if _, ok := errors.AsType[*exitError](err); err != nil && !ok {
		return err
	}
	var raw jsontext.Value
	ref := api.Ref{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &raw); err != nil {
		return err
	}
	if err := s.printRaw(raw, f.output); err != nil {
		return err
	}
	return err
}

// cmdRetry makes a Run that retries a Run that ended other than Succeeded.
func cmdRetry(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 2 || f.dryRun || f.dashed || len(f.with) > 0 || f.inputs != "" {
		return usage("usage: up1x run retry <run> [--from-start] [--no-sudo-cache]")
	}
	name, err := s.runName(ctx, f.args[1])
	if err != nil {
		return err
	}
	var res api.RunResult
	if err := s.call(ctx, api.MethodRun, api.RunParams{RetryOf: name, FromStart: f.fromStart, NoSudoCache: f.noSudoCache}, &res); err != nil {
		return err
	}
	return s.awaitRun(ctx, res.Run.Metadata.Name, f)
}

// inputs returns the inputs that --inputs and --with give. A value of
// --with is read as YAML, so --with n=3 gives a number.
func (s *session) inputs(f *flags) (map[string]any, error) {
	in := map[string]any{}
	if f.inputs != "" {
		data, err := os.ReadFile(f.inputs)
		if err != nil {
			return nil, usage("read %s: %v", f.inputs, err)
		}
		if err := yaml.Unmarshal(data, &in); err != nil {
			return nil, usage("read %s: %v", f.inputs, err)
		}
	}
	for _, kv := range f.with {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, usage("--with takes key=value, not %q", kv)
		}
		var parsed any
		if err := yaml.Unmarshal([]byte(v), &parsed); err != nil || parsed == nil {
			parsed = v
		}
		in[k] = parsed
	}
	if len(in) == 0 {
		return nil, nil
	}
	// The inputs travel as JSON values.
	b, err := jcs.Marshal(in)
	if err != nil {
		return nil, usage("inputs: %v", err)
	}
	var out map[string]any
	return out, value.Unmarshal(b, &out)
}

func cmdLogs(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 1 {
		return usage("usage: up1x logs <run> [--follow]")
	}
	name, err := s.runName(ctx, f.args[0])
	if err != nil {
		return err
	}
	var after int64
	for {
		logs, err := s.printLog(ctx, name, &after)
		if err != nil {
			return err
		}
		if logs.Ended || (!f.follow && len(logs.Entries) == 0) {
			return nil
		}
		if len(logs.Entries) == 0 {
			if err := sleep(ctx, pollInterval); err != nil {
				return err
			}
		}
	}
}

// printLog prints a page of the log of the Run named name, the entries after
// after, and moves after to the last one.
func (s *session) printLog(ctx context.Context, name string, after *int64) (api.Logs, error) {
	var logs api.Logs
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name, Subresource: api.SubLogs, After: *after}
	if err := s.call(ctx, api.MethodGet, p, &logs); err != nil {
		return logs, err
	}
	for _, e := range logs.Entries {
		w := s.env.Stdout
		if e.Stream == "stderr" {
			w = s.env.Stderr
		}
		say(w, "%s", e.Data)
	}
	*after = logs.Next
	return logs, nil
}

// printHeld prints what the log of the Run named name holds after what l says
// was printed. The logs of a Run that are ephemeral are gone soon after it
// ended.
func (s *session) printHeld(ctx context.Context, name string, l *shownLog) error {
	for !l.done {
		logs, err := s.printLog(ctx, name, &l.after)
		if err != nil {
			return err
		}
		l.done = logs.Ended
		if len(logs.Entries) == 0 {
			break
		}
	}
	return nil
}

func cmdApprove(ctx context.Context, s *session, f *flags) error {
	value := kinds.AnswerApprove
	if f.reject {
		value = kinds.AnswerReject
	}
	var runs []string
	switch {
	case f.applyID != "" && len(f.args) == 0:
		var err error
		if runs, err = s.runsOfApply(ctx, f.applyID); err != nil {
			return err
		}
	case f.applyID == "" && len(f.args) == 1:
		name, err := s.runName(ctx, f.args[0])
		if err != nil {
			return err
		}
		runs = []string{name}
	default:
		return usage("usage: up1x approve <run> [--reject] or up1x approve --apply <id>")
	}
	awaiting := false
	for _, name := range runs {
		waits, err := s.answerRun(ctx, name, value, f.reject)
		if err != nil {
			return err
		}
		awaiting = awaiting || waits
	}
	if awaiting {
		return &exitError{code: ExitAwaiting}
	}
	if err := s.uncounted(); err != nil {
		return err
	}
	if s.answered == 0 {
		return usage("no Input awaits an answer")
	}
	if f.reject {
		return nil
	}
	return s.awaitAll(ctx, runs, f.wait)
}

func cmdCancel(ctx context.Context, s *session, f *flags) error {
	if len(f.args) != 1 {
		return usage("usage: up1x cancel <run>")
	}
	name, err := s.runName(ctx, f.args[0])
	if err != nil {
		return err
	}
	var res api.RunResult
	if err := s.call(ctx, api.MethodCancel, api.CancelParams{Run: name}, &res); err != nil {
		return err
	}
	// A Run being invoked is only asked to stop, and one the caller may not
	// read has no status.
	id := msgCancelRequested
	if res.Run.Status["phase"] == string(kinds.PhaseCancelled) {
		id = msgRunCancelled
	}
	say(s.env.Stdout, "%s\n", msg(id, shortID(name)))
	return nil
}

// shownLog is how much of the log of a Run a command has printed.
type shownLog struct {
	after int64
	// prints is set once the Run is known to be one whose log is printed, and done
	// once nothing of its log is left to print here: it is only stored, or printed
	// to its end.
	prints, done bool
}

// printsLog reports whether a command that waits for r prints its log.
func printsLog(r runObject) bool {
	return r.Status.Logs == kinds.LogsEphemeral || r.Status.Orchestrator
}

// printWaiting prints what the Runs named names, which the command waits for
// later, wrote so far when their logs are ephemeral, which may be gone by then,
// or tell of the steps of an orchestrator, which must be read as they come.
func (s *session) printWaiting(ctx context.Context, names []string, shown map[string]*shownLog) error {
	for _, name := range names {
		l := shown[name]
		if l.done {
			continue
		}
		if !l.prints {
			var r runObject
			err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r)
			if err != nil {
				return err
			}
			if l.prints = printsLog(r); !l.prints {
				l.done = true
				continue
			}
		}
		if err := s.printHeld(ctx, name, l); err != nil {
			return err
		}
	}
	return nil
}

// awaitAll waits for each Run and returns the exit code they give.
func (s *session) awaitAll(ctx context.Context, runs []string, wait time.Duration) error {
	codes := []int{}
	shown := map[string]*shownLog{}
	for _, name := range runs {
		shown[name] = &shownLog{}
	}
	for i := range runs {
		code, err := s.await(ctx, runs[i:], wait, shown)
		if err != nil {
			return err
		}
		codes = append(codes, code)
	}
	c := worst(codes)
	if c == ExitAwaiting {
		if err := s.uncounted(); err != nil {
			return err
		}
	}
	if c != ExitSucceeded {
		return &exitError{code: c}
	}
	return nil
}

// uncounted fails the command with the first refusal of an answer when none
// counted. Each refusal has been told.
func (s *session) uncounted() error {
	if s.answered > 0 || s.refused == nil {
		return nil
	}
	return &exitError{code: errorCode(s.refused)}
}

// await waits for the first of runs to end, or to await an Input, and
// returns its exit code. On a terminal, a person is asked to approve; an
// agent, a command without a terminal, or a person who gave every answer
// that is theirs to give, waits up to wait for someone else to answer. It
// prints what each of runs with ephemeral logs, or of an orchestrator, writes
// meanwhile, after what shown says was printed, and what the plan of a dry run
// warns of.
func (s *session) await(ctx context.Context, runs []string, wait time.Duration, shown map[string]*shownLog) (int, error) {
	name := runs[0]
	deadline := time.Now().Add(wait)
	cut := false
	for {
		var r runObject
		p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}
		err := s.call(ctx, api.MethodGet, p, &r)
		if err == nil && printsLog(r) {
			err = s.printHeld(ctx, name, shown[name])
		}
		if err == nil {
			err = s.printWaiting(ctx, runs[1:], shown)
		}
		if errors.Is(err, jsonrpc.ErrClosed) && !cut {
			// The kernel stopped before it answered. The next one goes on with the Run.
			cut = true
			continue
		}
		if err != nil {
			return 0, err
		}
		cut = false
		phase := r.Status.Phase
		switch {
		case phase.Final():
			s.printEnd(name, r)
			return phaseCode(phase), nil
		case phase == kinds.PhaseUnknown:
			say(s.env.Stdout, "%s\n", msg(msgRunEnded, shortID(name), phase))
			return ExitUnknown, nil
		case phase == kinds.PhaseAwaitingInput:
			others := true
			if s.interactive() {
				var err error
				if others, err = s.askInputs(ctx, name); err != nil {
					return 0, err
				}
			}
			if others && !time.Now().Before(deadline) {
				say(s.env.Stdout, "%s\n", msg(msgAwaitingApproval, shortID(name), name))
				return ExitAwaiting, nil
			}
		}
		if err := sleep(ctx, pollInterval); err != nil {
			return 0, err
		}
	}
}

// printEnd prints how the Run r, named name, ended: what the plan of a dry run
// warns of, and the error of one that did not succeed.
func (s *session) printEnd(name string, r runObject) {
	phase := r.Status.Phase
	say(s.env.Stdout, "%s\n", msg(msgRunEnded, shortID(name), phase))
	if r.Spec.DryRun {
		list, _ := r.Status.Plan["warnings"].([]any)
		for _, w := range list {
			text, _ := w.(string)
			printWarnings(s, []string{text})
		}
	}
	if r.Status.Error != nil && phase != kinds.PhaseSucceeded {
		say(s.env.Stderr, "%s: %s\n", r.Status.Error.Reason, r.Status.Error.Message)
	}
}

// askInputs asks the person at the terminal about each pending approval of
// the Run named name, once. It reports whether the Run waits only for Inputs
// that the command asked about before or that the person answered already, and
// so for someone else. A no denies the Run, so nothing is asked after it.
func (s *session) askInputs(ctx context.Context, name string) (others bool, err error) {
	pending, err := s.pendingInputs(ctx, name)
	if err != nil {
		return false, err
	}
	left, err := s.toAsk(ctx, pending)
	if err != nil {
		return false, err
	}
	if len(left) == 0 {
		return len(pending) > 0, nil
	}
	for _, in := range left {
		p := api.AnswerParams{Input: in.Metadata.Name, ResourceVersion: in.Metadata.ResourceVersion}
		approval := false
		switch {
		case password(in):
			// Asked after the approvals of the same screen; a rejected
			// approval denies the Run, and its password is not asked.
			if done, err := s.runEnded(ctx, name); err != nil || done {
				return false, err
			}
			if p.Value, err = s.readAnswer(in); err != nil {
				return false, err
			}
		case requested(in):
			if p.Value, err = s.readAnswer(in); err != nil {
				return false, err
			}
		default:
			approval = true
			if err := s.showApproval(ctx, name, in); err != nil {
				return false, err
			}
			if in.Spec.Prompt != "" {
				say(s.env.Stdout, "%s\n", in.Spec.Prompt)
			}
			p.Value = kinds.AnswerReject
			if s.ask(msg(msgApproveQuestion, shortID(name))) {
				p.Value = kinds.AnswerApprove
			}
		}
		counted, err := s.give(ctx, p)
		if err != nil {
			return false, err
		}
		if approval && p.Value == kinds.AnswerReject && counted {
			return false, nil
		}
	}
	return false, nil
}

// toAsk returns those of pending that the command has not asked about, and that
// are the caller's to answer.
func (s *session) toAsk(ctx context.Context, pending []inputObject) (left []inputObject, err error) {
	for _, in := range pending {
		name := in.Metadata.Name
		if s.asked[name] || slices.ContainsFunc(in.Status.Answers, func(a kinds.Answer) bool { return a.By == s.principal }) {
			continue
		}
		ok, err := s.mine(ctx, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			s.asked[name] = true
			continue
		}
		left = append(left, in)
	}
	return left, nil
}

// give sends the answer p and reports whether it counted. An approval that a
// server does not count, as it asks someone else, is told: the others that the
// Run waits for may still be the caller's to give.
func (s *session) give(ctx context.Context, p api.AnswerParams) (counted bool, err error) {
	s.asked[p.Input] = true
	err = s.call(ctx, api.MethodAnswer, p, nil)
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		switch je.Reason() {
		case kernelrun.ReasonNotAsked, kernelrun.ReasonSelfApproval, kernelrun.ReasonAlreadyApproved:
			say(s.env.Stderr, "%v\n", err)
			s.refused = cmp.Or(s.refused, err)
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	s.answered++
	return true, nil
}

// showApproval writes, once, what the approvals of the Run named name are
// about, which is the same for each of them, such as in: who asks for which
// action, its effective traits, and the plan or the summary of intent.
func (s *session) showApproval(ctx context.Context, name string, in inputObject) error {
	if s.shown[name] {
		return nil
	}
	s.shown[name] = true
	var r runObject
	if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
		return err
	}
	var n yaml.Node
	toNode(&n, in.Spec.Plan)
	plan, err := yaml.Marshal(&n)
	if err != nil {
		return err
	}
	line := tableLine(s)
	line("%s: %s of %s/%s, asked by %s", shortID(name), r.Spec.Action, r.Spec.Target.Kind, r.Spec.Target.Name, r.Spec.Principal)
	line("traits: %s", traitsText(r.Status.Traits, false))
	for l := range strings.Lines(string(plan)) {
		line("  %s", strings.TrimSuffix(l, "\n"))
	}
	return nil
}

func (s *session) pendingInputs(ctx context.Context, run string) ([]inputObject, error) {
	var all []inputObject
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run, Subresource: api.SubInput}
	if err := s.call(ctx, api.MethodGet, p, &all); err != nil {
		return nil, err
	}
	pending := slices.DeleteFunc(all, func(in inputObject) bool {
		return in.Status.Phase != kinds.InputPending || (in.Spec.Type != kinds.InputApproval && !requested(in) && !password(in))
	})
	// The approvals come first and the password last, on one screen.
	slices.SortStableFunc(pending, func(a, b inputObject) int {
		switch {
		case password(a) == password(b):
			return 0
		case password(a):
			return 1
		}
		return -1
	})
	return pending, nil
}

// password reports whether the Input in asks for the password of a
// privilege.
func password(in inputObject) bool {
	return in.Spec.Type == kinds.InputSecret && in.Spec.Purpose == kinds.PurposePrivilege
}

// runEnded reports whether the Run named name has ended.
func (s *session) runEnded(ctx context.Context, name string) (bool, error) {
	var r runObject
	if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name}, &r); err != nil {
		return false, err
	}
	return r.Status.Phase.Final(), nil
}

// answerRun answers the pending Inputs of the Run named name as up1x
// approve does: its approvals first, then its password, which is read
// again once they are answered, as a rejected approval denies the Run and
// takes its password with it. It reports whether one still waits for an answer
// typed at a terminal.
func (s *session) answerRun(ctx context.Context, name, value string, reject bool) (awaiting bool, err error) {
	for _, passwords := range []bool{false, true} {
		pending, err := s.pendingInputs(ctx, name)
		if err != nil {
			return awaiting, err
		}
		for _, in := range pending {
			if password(in) != passwords {
				continue
			}
			p, ok, err := s.answerOf(ctx, name, in, value, reject)
			if err != nil {
				return awaiting, err
			}
			if !ok {
				awaiting = true
				continue
			}
			counted, err := s.give(ctx, p)
			if err != nil {
				return awaiting, err
			}
			if counted && reject {
				// The Run is Denied and waits for nothing else.
				return awaiting, nil
			}
		}
	}
	return awaiting, nil
}

// answerOf returns the answer that up1x approve gives the Input in of the
// Run named name: value for an approval. The answer to an Input a plugin
// asked for is typed by a person at a terminal, never given on the command
// line; without a terminal there is none, and ok is false.
func (s *session) answerOf(ctx context.Context, name string, in inputObject, value string, reject bool) (p api.AnswerParams, ok bool, err error) {
	p = api.AnswerParams{Input: in.Metadata.Name, Value: value, ResourceVersion: in.Metadata.ResourceVersion}
	if !requested(in) && !password(in) {
		if !reject {
			err = s.showApproval(ctx, name, in)
		}
		return p, true, err
	}
	p.Value, p.Reject = "", reject
	if reject {
		return p, true, nil
	}
	if !s.interactive() {
		say(s.env.Stdout, "%s\n", msg(msgAwaitingInput, shortID(name), name))
		return p, false, nil
	}
	p.Value, err = s.readAnswer(in)
	return p, err == nil, err
}

// requested reports whether a plugin asked for the Input in.
func requested(in inputObject) bool {
	return in.Metadata.Labels[kernelrun.LabelRequested] == "true"
}

// readAnswer asks the person at the terminal for the answer to the Input
// in that a plugin asked for: a line of text, one of the options of a
// choice, or a secret at a hidden prompt.
func (s *session) readAnswer(in inputObject) (string, error) {
	if in.Spec.Type == kinds.InputSecret {
		if !s.env.stdinTerminal() {
			return "", usage("a secret is answered at a hidden prompt; run up1x approve in a terminal")
		}
		say(s.env.Stderr, "%s", msg(msgInputPrompt, in.Spec.Prompt))
		b, err := s.env.readHidden()
		defer clear(b)
		say(s.env.Stderr, "\n")
		if err != nil {
			return "", err
		}
		// The answer goes on as a string, as the API takes it, which Go
		// cannot clear.
		return string(b), nil
	}
	if enum, _ := in.Spec.Schema["enum"].([]any); in.Spec.Type == kinds.InputChoice && len(enum) > 0 {
		opts := make([]string, len(enum))
		for i, o := range enum {
			opts[i] = fmt.Sprint(o)
		}
		say(s.env.Stdout, "%s", msg(msgChoicePrompt, in.Spec.Prompt, strings.Join(opts, "/")))
	} else {
		say(s.env.Stdout, "%s", msg(msgInputPrompt, in.Spec.Prompt))
	}
	line, err := bufio.NewReader(s.env.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("read the answer: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// ask asks a yes or no question at the terminal.
func (s *session) ask(question string) bool {
	say(s.env.Stdout, "%s", question)
	line, _ := bufio.NewReader(s.env.Stdin).ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

func phaseCode(p kinds.Phase) int {
	switch p {
	case kinds.PhaseSucceeded:
		return ExitSucceeded
	case kinds.PhaseDenied:
		return ExitDenied
	case kinds.PhaseStale, kinds.PhaseExpired, kinds.PhaseCancelled:
		return ExitEnded
	case kinds.PhaseUnknown:
		return ExitUnknown
	case kinds.PhaseAwaitingInput:
		return ExitAwaiting
	default:
		return ExitFailed
	}
}

// runsOfApply returns the Runs that the apply whose id ref names made.
func (s *session) runsOfApply(ctx context.Context, ref string) ([]string, error) {
	list, err := s.listAll(ctx, kinds.APIVersion, kinds.Run)
	if err != nil {
		return nil, err
	}
	byApply := map[string][]string{}
	var applyIDs []string
	for _, o := range list.Items {
		var r runObject
		if err := convert(o, &r); err != nil {
			return nil, err
		}
		if c := r.Spec.CausedBy; c != nil && c.Apply != nil {
			if _, ok := byApply[c.Apply.ID]; !ok {
				applyIDs = append(applyIDs, c.Apply.ID)
			}
			byApply[c.Apply.ID] = append(byApply[c.Apply.ID], o.Metadata.Name)
		}
	}
	id, err := ids.Resolve(ref, applyIDs)
	if err != nil {
		return nil, usage("apply %s: %v", ref, err)
	}
	return byApply[id], nil
}

// runName returns the full name of the Run that ref names: its full id, a
// tail of at least 6 hex digits, or a unique prefix.
func (s *session) runName(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "run/"), "…")
	if ids.Valid(ref) {
		return ref, nil
	}
	list, err := s.listAll(ctx, kinds.APIVersion, kinds.Run)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(list.Items))
	for _, o := range list.Items {
		names = append(names, o.Metadata.Name)
	}
	name, err := ids.Resolve(ref, names)
	if err != nil {
		return "", usage("run %s: %v", ref, err)
	}
	return name, nil
}

// shortID shows a Run id as run/…<last 8 hex digits>.
func shortID(id string) string { return "run/…" + ids.Short(id, nil) }

func (s *session) listAll(ctx context.Context, apiVersion, kind string) (*api.List, error) {
	out := &api.List{}
	p := api.ListParams{APIVersion: apiVersion, Kind: kind, Limit: 500}
	for {
		var page api.List
		if err := s.call(ctx, api.MethodList, p, &page); err != nil {
			return nil, err
		}
		out.Items = append(out.Items, page.Items...)
		out.ResourceVersion = page.ResourceVersion
		if page.Continue == "" {
			return out, nil
		}
		p.Continue = page.Continue
	}
}

// kind returns the kind that text names: its kind, singular, plural or
// short name, ignoring case, or <plural>.<group>.
func (s *session) kind(ctx context.Context, text string) (*api.KindInfo, error) {
	var d api.Discovery
	if err := s.call(ctx, api.MethodDiscover, nil, &d); err != nil {
		return nil, err
	}
	k, err := findKind(d.Kinds, text)
	if err == nil && k == nil {
		err = usage("no kind is named %q", text)
	}
	return k, err
}

// findKind returns the one of all that text names, as session.kind does, or
// nil when none does.
func findKind(all []api.KindInfo, text string) (*api.KindInfo, error) {
	var found []*api.KindInfo
	for i := range all {
		k := &all[i]
		names := append([]string{k.Names.Kind, k.Names.Singular, k.Names.Plural}, k.Names.ShortNames...)
		if slices.ContainsFunc(names, func(n string) bool { return n != "" && strings.EqualFold(n, text) }) ||
			strings.EqualFold(k.Names.Plural+"."+groupOf(k.APIVersion), text) {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		return nil, nil //nolint:nilnil // the caller tries another name, or says which it looked for
	case 1:
		return found[0], nil
	}
	var names []string
	for _, k := range found {
		names = append(names, k.Names.Plural+"."+groupOf(k.APIVersion))
	}
	return nil, usage("%q names more than one kind: %s", text, strings.Join(names, ", "))
}

func groupOf(apiVersion string) string {
	g, _, _ := strings.Cut(apiVersion, "/")
	return g
}

// target returns the object that text, <kind>/<name>, names.
func (s *session) target(ctx context.Context, text string) (api.Ref, error) {
	kindText, name, ok := strings.Cut(text, "/")
	if !ok || name == "" {
		return api.Ref{}, usage("%q is not <kind>/<name>", text)
	}
	k, err := s.kind(ctx, kindText)
	if err != nil {
		return api.Ref{}, err
	}
	return api.Ref{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}, nil
}

// print writes v as -o asks.
func (s *session) print(v any, format string) error {
	b, err := jcs.Marshal(v)
	if err != nil {
		return err
	}
	return s.printRaw(b, format)
}

// printRaw writes the JSON value raw as JSON, exactly, or as YAML.
func (s *session) printRaw(raw []byte, format string) error {
	if format == "yaml" {
		v, err := value.Decode(raw)
		if err != nil {
			return err
		}
		return s.printYAML(v)
	}
	say(s.env.Stdout, "%s\n", raw)
	return nil
}

// printYAML writes v, in the value model, as YAML.
func (s *session) printYAML(v any) error {
	var n yaml.Node
	toNode(&n, v)
	b, err := yaml.Marshal(&n)
	if err != nil {
		return err
	}
	say(s.env.Stdout, "%s", b)
	return nil
}

func convert(from, to any) error {
	b, err := jcs.Marshal(from)
	if err != nil {
		return err
	}
	return value.Unmarshal(b, to)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// runObject is a Run as the API gives it.
type runObject struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Metadata   object.Meta     `json:"metadata"`
	Spec       kinds.RunSpec   `json:"spec"`
	Status     kinds.RunStatus `json:"status"`
}

// inputObject is an Input as the API gives it.
type inputObject struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   object.Meta       `json:"metadata"`
	Spec       kinds.InputSpec   `json:"spec"`
	Status     kinds.InputStatus `json:"status"`
}
