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
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/cmd/up1x/internal/rules"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	kernelrun "github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/similar"
	"github.com/up1x/up1x/kernel/sudoers"
	"github.com/up1x/up1x/kernel/value"
)

// pollInterval is how often a command looks at a Run it waits for.
const pollInterval = 100 * time.Millisecond

// cmdApply applies the files of the workspace, or the manifests of -f, and waits for the
// Runs that this makes.
func cmdApply(ctx context.Context, s *session, f *flags) error {
	return s.answering(f, func() (any, error) {
		if f.manifests != nil {
			return s.applyManifests(ctx, f)
		}
		return s.applyFiles(ctx, f)
	})
}

// applyFiles is cmdApply, and returns what the API answered, or nil when nothing was
// applied.
func (s *session) applyFiles(ctx context.Context, f *flags) (any, error) {
	layer, err := s.layer(f)
	if err != nil {
		return nil, err
	}
	p := api.ApplyWorkspaceParams{
		Entry: s.entry.Name, Layer: layer, NoLayer: f.noLayer, Locked: f.locked, Offline: f.offline, Force: f.force, DryRun: f.dryRun,
		SaveOnly: f.saveOnly, NoPrune: !f.prune, RetryPrune: f.retryPrune, NoSudoCache: f.noSudoCache,
	}
	if err := s.tellServer(ctx); err != nil {
		return nil, err
	}
	var res apply.WorkspaceResult
	if err := s.applyTrusted(ctx, f, p, &res); err != nil {
		return nil, err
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
			return nil, errors.New(msg(msgAgentNoConfirm))
		case !s.interactive():
			printTable(s, res.NeedsConfirmation)
			return nil, usage("%s", msg(msgNeedsConfirm))
		}
		printTable(s, res.NeedsConfirmation)
		if yes, err := s.ask(ctx, msg(msgConfirmQuestion)); err != nil {
			return nil, err
		} else if !yes {
			return nil, &exitError{code: ExitFailed}
		}
		p.Confirm = res.NeedsConfirmation.Digest
		res = apply.WorkspaceResult{}
		if err := s.call(ctx, api.MethodApplyWorkspace, p, &res); err != nil {
			return nil, err
		}
	}
	if f.output == "" {
		printChanges(s, res.Changes, false, res.Held...)
		if res.PrunePostponed > 0 {
			say(s.env.Stdout, "%s\n", msg(msgPrunePostponed, res.PrunePostponed))
		}
		printWarnings(s, unsaid(res.Warnings, warned))
	}
	stop, _ := s.tellWaits(ctx, api.CheckParams{Entry: p.Entry, Layer: p.Layer, NoLayer: p.NoLayer}, res.Changes)
	if f.dryRun {
		return &res, nil
	}
	s.tellServiceLeft(res.NoneActive)
	return &res, s.awaitApply(ctx, f, res.Changes, res.Runs, stop)
}

// awaitApply waits for runs, the Runs of an apply that made changes, sums it up, and offers
// the kernel service for stop, what tellWaits returned.
func (s *session) awaitApply(ctx context.Context, f *flags, changes []apply.Change, runs, stop []string) error {
	codes, err := s.awaitEach(ctx, runs, f.wait)
	if err != nil {
		return err
	}
	printSummary(s, changes, runs, codes)
	if f.output == "" {
		// The kernel stops for it, so no Run is waited for any more.
		if err := s.offerService(ctx, stop); err != nil {
			return err
		}
	}
	return s.exit(codes)
}

// toldByApply are the checks whose findings an apply tells too: what it stored is there, but
// does not do by itself what it looks like.
var toldByApply = []string{check.StopsWithKernel, rules.TriggerWaitsForApproval, rules.ProcessBackend}

// tellWaits warns of what up1x check finds, among toldByApply, in the objects that changes,
// those of an apply, makes or changes, for the files that p names. It returns those that stop with the kernel, and
// that the apply made or started again, or that such an object needs, and all that the check
// found, which is nothing when no object changed.
func (s *session) tellWaits(ctx context.Context, p api.CheckParams, changes []apply.Change) (stop []string, found []check.Finding) {
	started := map[string]bool{} // by the name of each object, whether it is new or goes on again
	for _, c := range changes {
		if c.Op == apply.OpCreate || c.Op == apply.OpUpdate {
			started[c.Target.Kind+"/"+c.Target.Name] = c.Op == apply.OpCreate || c.Started
		}
	}
	if len(started) == 0 {
		return nil, nil
	}
	var res api.CheckResult
	if err := s.call(ctx, api.MethodCheck, p, &res); err != nil {
		return nil, nil // The apply is done, and up1x check says what is wrong.
	}
	for _, x := range res.Findings {
		of := slices.DeleteFunc(append(x.Related, x.Object), func(name string) bool { _, changed := started[name]; return !changed })
		if !slices.Contains(toldByApply, x.Code) || len(of) == 0 {
			continue
		}
		printWarnings(s, []string{x.Message})
		say(s.env.Stderr, "  %s\n", sudoers.Printable(x.Suggestion))
		if x.Code == check.StopsWithKernel && slices.ContainsFunc(of, func(name string) bool { return started[name] }) {
			stop = append(stop, x.Object)
		}
	}
	return stop, res.Findings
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
	res, err := s.trust(ctx, f, "")
	if err != nil {
		return err
	}
	if f.output != "" {
		return s.print(res, f.output)
	}
	s.tellTrust(res)
	trusted, err := s.agentsTrusted()
	switch {
	case err != nil:
		return err
	case trusted != "":
		say(s.env.Stdout, "%s\n", trusted)
	case f.agents != nil && !*f.agents:
		say(s.env.Stdout, "%s\n", msg(msgAgentsNotTrusted))
	}
	s.hint("up1x apply")
	return nil
}

// applyTrusted makes the first call of the apply p. At a terminal it first asks whether
// the user trusts a workspace that they do not trust as it is, again for one that changed
// while the question waited. A trust writes up1x.lock, so an apply with --locked, or a
// dry run, asks nothing.
func (s *session) applyTrusted(ctx context.Context, f *flags, p api.ApplyWorkspaceParams, res *apply.WorkspaceResult) error {
	err := s.call(ctx, api.MethodApplyWorkspace, p, res)
	for d, ok := notTrusted(err); ok && s.interactive() && !f.dryRun && !f.locked; d, ok = notTrusted(err) {
		say(s.env.Stdout, "%s\n", s.whyTrust(d))
		if yes, err := s.ask(ctx, msg(msgTrustQuestion)); err != nil {
			return err
		} else if !yes {
			return &exitError{code: ExitFailed}
		}
		var t apply.TrustResult
		if t, err = s.trust(ctx, f, d.Digest); err == nil {
			s.tellTrust(t)
			err = s.call(ctx, api.MethodApplyWorkspace, p, res)
		}
	}
	return err
}

// trust trusts the workspace as it is now, unless expect, when it is not empty, is no
// longer the digest of what the user was asked about.
func (s *session) trust(ctx context.Context, f *flags, expect string) (res apply.TrustResult, err error) {
	err = s.call(ctx, api.MethodTrust, api.TrustParams{Entry: s.entry.Name, Offline: f.offline, Agents: f.agents, Expect: expect}, &res)
	return res, err
}

// tellTrust shows what the user trusts from now on, as res says.
func (s *session) tellTrust(res apply.TrustResult) {
	printWarnings(s, res.Warnings)
	if res.Table != nil {
		printTable(s, res.Table)
	}
	where := s.entry.Dir
	if s.remote != nil {
		where = "of the server " + s.remote.Name
	}
	say(s.env.Stdout, "%s\n", msg(msgTrusted, where))
}

// notTrusted returns what err tells, when it is that of an apply of a workspace
// that the user does not trust.
func notTrusted(err error) (d apply.NotTrustedDetails, ok bool) {
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || je.Reason() != apply.ReasonWorkspaceNotTrusted || je.Data.Details == nil {
		return d, false
	}
	return d, convert(je.Data.Details, &d) == nil
}

// whyTrust says why the user is asked whether they trust the workspace of d, and
// where its Packages come from.
func (s *session) whyTrust(d apply.NotTrustedDetails) string {
	id := msgNeverTrusted
	if d.LockChanged {
		id = msgLockChanged
	}
	where := "this machine"
	if s.remote != nil {
		where = "the server " + s.remote.Name
	}
	text := msg(id, sudoers.Printable(d.Workspace), where)
	if len(d.Packages) == 0 {
		return text
	}
	text += "\n" + msg(msgTrustPackages, where)
	for _, p := range d.Packages {
		text += "\n  " + sudoers.Printable(p)
	}
	return text
}

// agentsTrusted returns the line that tells that an agent at the command line counts as
// the user in the workspace, or nothing. None does on a server, which hello tells, and with
// the profile serve.
func (s *session) agentsTrusted() (string, error) {
	if s.remote != nil || s.server {
		return "", nil
	}
	folder, err := userFolder()
	if err != nil {
		return "", err
	}
	rec, _, err := folder.Lookup(s.entry.Dir)
	if err != nil || !rec.Agents || rec.Profile == string(kinds.ProfileServe) {
		return "", err
	}
	return msg(msgAgentsTrusted), nil
}

func cmdGet(ctx context.Context, s *session, f *flags) error {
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
	s.warnNotLoaded()
	if hasName {
		ref := api.Ref{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}
		s.typed = append(s.typed, ref)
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

// cmdAdopt takes over the resources of objects that another Store marked,
// through one Run of the adopt of each, and waits for them.
func cmdAdopt(ctx context.Context, s *session, f *flags) error {
	if len(f.args) == 0 && f.fromScope == "" {
		return usage("name the objects to adopt, or give --from-scope <scope>; see up1x adopt --help")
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
		say(s.env.Stdout, "%s\n", sudoers.Printable(msg(msgSkipped, sk.Message)))
	}
	return s.awaitAll(ctx, res.Runs, f.wait)
}

func cmdRun(ctx context.Context, s *session, f *flags) error {
	ref, err := s.runTarget(ctx, f.args[0])
	if err != nil {
		return err
	}
	p := api.RunParams{Target: ref, DryRun: f.dryRun, NoSudoCache: f.noSudoCache}
	if p.CallerDir, err = s.callerDir(ctx, f); err != nil {
		return err
	}
	if len(f.args) == 2 {
		p.Action = f.args[1]
	}
	if p.Inputs, err = s.inputs(f); err != nil {
		return err
	}
	if f.dashed {
		p.Args = f.afterDash
	}
	var res api.RunResult
	if err := s.call(ctx, api.MethodRun, p, &res); err != nil {
		return err
	}
	if f.output != "" && f.dryRun {
		return s.print(res, f.output)
	}
	return s.awaitRun(ctx, res.Run.Metadata.Name, f, false)
}

// callerDir returns the folder that the command works in, for a Run whose target asks for
// it, or nothing for a server, which is on another machine or takes none.
func (s *session) callerDir(ctx context.Context, f *flags) (string, error) {
	if s.remote != nil {
		return "", nil
	}
	if _, err := s.connect(ctx); err != nil || s.server {
		return "", err
	}
	dir, err := filepath.Abs(f.dir)
	if err != nil {
		return "", nil //nolint:nilerr // The folder is gone; a Run that asks for it says so.
	}
	return dir, nil
}

// runsByName reports whether objects of k, a kind from a Package, are there to be run: its
// default action does something else than converge them.
func runsByName(k *api.KindInfo) bool {
	return k.Package != "" && !k.Abstract && k.DefaultAction != "" && k.DefaultAction != k.Lifecycle.Converge
}

// runTarget is target for up1x run, which also takes the name alone of an object that is
// there to be run: one of a kind whose default action does something else than converge it.
func (s *session) runTarget(ctx context.Context, text string) (api.Ref, error) {
	if strings.Contains(text, "/") {
		return s.target(ctx, text)
	}
	var d api.Discovery
	if err := s.call(ctx, api.MethodDiscover, nil, &d); err != nil {
		return api.Ref{}, err
	}
	var names []string
	// named returns the objects of that name of the kinds that run says, each as a person
	// writes it.
	named := func(run bool) (refs []api.Ref, full []string, err error) {
		for i := range d.Kinds {
			k := &d.Kinds[i]
			if k.Package == "" || k.Abstract || run != runsByName(k) {
				continue
			}
			objs, err := s.listMine(ctx, api.ListParams{APIVersion: k.APIVersion, Kind: k.Names.Kind})
			if err != nil {
				return nil, nil, err
			}
			for _, o := range objs {
				if names = append(names, o.Metadata.Name); o.Metadata.Name != text {
					continue
				}
				refs = append(refs, api.Ref{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: text})
				kind := cmp.Or(k.Names.Singular, strings.ToLower(k.Names.Kind))
				if _, err := findKind(d.Kinds, kind); err != nil {
					kind = k.Names.Plural + "." + groupOf(k.APIVersion)
				}
				full = append(full, kind+"/"+text)
			}
		}
		return refs, full, nil
	}
	refs, full, err := named(true)
	switch {
	case err != nil:
		return api.Ref{}, err
	case len(refs) == 1:
		s.typed = append(s.typed, refs[0])
		return refs[0], nil
	case len(refs) > 1:
		return api.Ref{}, usage("%s", msg(msgRunAmbiguous, text, strings.Join(full, ", ")))
	}
	like := similar.Suggest(text, names)
	if _, full, err = named(false); err != nil {
		return api.Ref{}, err
	}
	if len(full) > 0 {
		return api.Ref{}, usage("%s", msg(msgRunNeedsKind, text, strings.Join(full, ", ")))
	}
	return api.Ref{}, usage("%s", msg(msgRunNothing, text)+like)
}

// cmdRetry makes a Run that retries a Run that ended other than Succeeded.
func cmdRetry(ctx context.Context, s *session, f *flags) error {
	name, err := s.runName(ctx, f.args[0])
	if err != nil {
		return err
	}
	var res api.RunResult
	if err := s.call(ctx, api.MethodRun, api.RunParams{RetryOf: name, FromStart: f.fromStart, NoSudoCache: f.noSudoCache}, &res); err != nil {
		return err
	}
	return s.awaitRun(ctx, res.Run.Metadata.Name, f, false)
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
	if kind, _, ok := strings.Cut(f.args[0], "/"); ok {
		k, err := s.kind(ctx, kind)
		if err != nil {
			return err
		}
		if k.Names.Kind != kinds.Run {
			return s.noLogOf(ctx, f.args[0])
		}
	}
	name, err := s.runName(ctx, f.args[0])
	if err != nil {
		return err
	}
	var after int64
	for {
		logs, err := s.printLog(ctx, name, &after, s.env.Stdout, s.env.Stderr)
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

// noLogOf returns the error of up1x logs for text, an object that is no Run: a log is that
// of a Run, but what its program writes may be somewhere too.
func (s *session) noLogOf(ctx context.Context, text string) error {
	ref, err := s.target(ctx, text)
	if err != nil {
		return err
	}
	var o object.Object
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &o); err != nil {
		return err
	}
	name := sudoers.Printable(o.Kind + "/" + o.Metadata.Name)
	out, _ := o.Status["outputs"].(map[string]any)
	if file, _ := out["log"].(string); file != "" {
		return usage("%s", msg(msgLogsFile, name, sudoers.Printable(file)))
	}
	if host, _ := out["host"].(string); host != "" && out["container"] != nil {
		return usage("%s", msg(msgLogsDocker, name, sudoers.Printable(host)))
	}
	return usage("%s", msg(msgLogsRun, name))
}

// printLog prints a page of the log of the Run named name, the entries after
// after, and moves after to the last one. What the Run wrote to its standard error
// goes to stderr, and the rest to stdout, as it is. What cannot be written is an
// error, as the output of the Run is what the command is for; the Run goes on.
func (s *session) printLog(ctx context.Context, name string, after *int64, stdout, stderr io.Writer) (api.Logs, error) {
	var logs api.Logs
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: name, Subresource: api.SubLogs, After: *after}
	if err := s.call(ctx, api.MethodGet, p, &logs); err != nil {
		return logs, err
	}
	for _, e := range logs.Entries {
		w := stdout
		if e.Stream == "stderr" {
			w = stderr
		}
		if _, err := io.WriteString(w, e.Data); err != nil {
			return logs, fmt.Errorf("print the log of %s: %w", shortID(name), err)
		}
	}
	*after = logs.Next
	return logs, nil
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
		return usage("name either a Run or, with --apply, an apply; see up1x approve --help")
	}
	// Of one Run that no apply made, standard output is what up1x run would write there.
	alone, back := false, func() {}
	if f.applyID == "" && !f.reject {
		var r runObject
		if err := s.call(ctx, api.MethodGet, api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: runs[0]}, &r); err != nil {
			return err
		}
		alone = r.Spec.CausedBy == nil || r.Spec.CausedBy.Apply == nil
	}
	// A question that would go to a file is asked where the person sees it.
	onStdout := s.interactive() && !s.env.isTerminal(s.env.Stderr)
	if alone && !onStdout {
		back = s.toStderr()
	}
	left, err := s.answerRuns(ctx, runs, value, f.reject)
	back()
	switch {
	case err != nil:
		return err
	case f.reject:
		return nil
	case alone && left == nil:
		return s.awaitRun(ctx, runs[0], f, onStdout)
	}
	codes, err := s.awaitEach(ctx, slices.DeleteFunc(runs, func(name string) bool { return slices.Contains(left, name) }), f.wait)
	if err != nil {
		return err
	}
	if left != nil {
		codes = append(codes, ExitAwaiting)
	}
	return s.exit(codes)
}

// answerRuns gives each of runs the answer value, or rejects it, as up1x approve does, and
// returns those that the person at the terminal left as they are. It fails when an Input
// still waits for an answer typed at a terminal, or no answer counted.
func (s *session) answerRuns(ctx context.Context, runs []string, value string, reject bool) (left []string, err error) {
	awaiting := false
	for _, name := range runs {
		waits, declined, err := s.answerRun(ctx, name, value, reject)
		if err != nil {
			return nil, err
		}
		awaiting = awaiting || waits
		if declined {
			left = append(left, name)
		}
	}
	if awaiting {
		return nil, &exitError{code: ExitAwaiting}
	}
	if err := s.uncounted(); err != nil {
		return nil, err
	}
	if s.answered == 0 && left == nil {
		return nil, usage("no Input awaits an answer")
	}
	return left, nil
}

func cmdCancel(ctx context.Context, s *session, f *flags) error {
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

// askInputs asks the person at the terminal about each pending approval of
// the Run named name, once. It reports whether the Run waits only for Inputs
// that the command asked about before or that the person answered already, and
// so for someone else. An approval that the person gave with the yes to a delete is
// not asked for again. A no denies the Run, so nothing is asked after it.
//
// An answer is only to the Input as the person saw it. When the kernel goes away before
// it says whether one counts, the Run and its Inputs are looked at again, and the answer
// goes again to the same Input alone, if that still waits. Once an Input changed, or takes
// no answer any more, they are looked at again too, and the person is asked anew.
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
		seen := p
		if p.Value = s.unsure[seen]; p.Value == "" {
			var ended bool
			if p.Value, ended, err = s.answerTo(ctx, name, in); err != nil || ended {
				return false, err
			}
		}
		counted, err := s.give(ctx, p)
		je, refused := errors.AsType[*jsonrpc.Error](err)
		switch {
		case s.away(err):
			s.unsure[seen] = p.Value
		case refused && je.Reason() == kernelrun.ReasonAnswered:
			say(s.env.Stderr, "%s\n", errorText(err))
		case err != nil || counted && p.Value == kinds.AnswerReject:
			return false, err
		default:
			continue
		}
		// What they are asked next they are shown again, as it is by then.
		s.shown[name], s.asked[p.Input] = false, false
		return false, nil
	}
	return false, nil
}

// answerTo asks the person at the terminal for the answer to the pending Input in of the
// Run named name, or reports that the Run ended, so that none is needed.
func (s *session) answerTo(ctx context.Context, name string, in inputObject) (answer string, ended bool, err error) {
	switch {
	case password(in):
		// Asked after the approvals of the same screen; a rejected
		// approval denies the Run, and its password is not asked.
		if ended, err = s.runEnded(ctx, name); err != nil || ended {
			return "", ended, err
		}
		answer, err = s.readAnswer(ctx, in)
	case requested(in), unknown(in):
		answer, err = s.readAnswer(ctx, in)
	default:
		answer, err = s.approvalOf(ctx, name, in)
	}
	return answer, false, err
}

// approvalOf returns the answer of the person to the approval in of the Run named
// name: approve for one of a delete that they confirmed, while the Run is still what
// they saw, and else what they say now.
func (s *session) approvalOf(ctx context.Context, name string, in inputObject) (string, error) {
	if want, ok := s.confirmed[name]; ok {
		if is, err := s.isConfirmed(ctx, name, want); err != nil {
			return "", err
		} else if !is {
			return "", errOtherDelete
		}
		return kinds.AnswerApprove, nil
	}
	if err := s.showApproval(ctx, name, in); err != nil {
		return "", err
	}
	yes, err := s.ask(ctx, msg(msgApproveQuestion, shortID(name)))
	switch {
	case err != nil:
		return "", err
	case yes:
		return kinds.AnswerApprove, nil
	}
	return kinds.AnswerReject, nil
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
	err = s.callOnce(ctx, api.MethodAnswer, p, nil)
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok {
		switch je.Reason() {
		case kernelrun.ReasonNotAsked, kernelrun.ReasonSelfApproval, kernelrun.ReasonAlreadyApproved:
			say(s.env.Stderr, "%s\n", errorText(err))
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

func (s *session) pendingInputs(ctx context.Context, run string) ([]inputObject, error) {
	var all []inputObject
	p := api.GetParams{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: run, Subresource: api.SubInput}
	if err := s.call(ctx, api.MethodGet, p, &all); err != nil {
		return nil, err
	}
	pending := slices.DeleteFunc(all, func(in inputObject) bool { return in.Status.Phase != kinds.InputPending })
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

// unknown reports whether the kernel asks with the Input in what became of a Run
// whose outcome is unknown.
func unknown(in inputObject) bool {
	return in.Spec.Type == kinds.InputChoice && !requested(in)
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
// takes its password with it. A person at the terminal is asked once whether to approve
// the Run, as they see only here what it is about; a no leaves it as it is, and is
// declined. It also reports whether an Input still waits for an answer typed at a terminal.
func (s *session) answerRun(ctx context.Context, name, value string, reject bool) (awaiting, declined bool, err error) {
	asked := reject || !s.interactive()
	for _, passwords := range []bool{false, true} {
		pending, err := s.pendingInputs(ctx, name)
		if err != nil {
			return awaiting, false, err
		}
		for _, in := range slices.DeleteFunc(pending, func(in inputObject) bool { return password(in) != passwords }) {
			if reject && unknown(in) {
				err := usage("%s", msg(msgUnknownReject, shortID(name), ids.Short(name, nil)))
				say(s.env.Stderr, "up1x: %s\n", err)
				s.refused = cmp.Or(s.refused, err)
				continue
			}
			p, ok, err := s.answerOf(ctx, name, in, value, reject)
			if err != nil {
				return awaiting, false, err
			}
			if no, err := s.askApproval(ctx, name, in, &asked); err != nil || no {
				return awaiting, no, err
			}
			if !ok {
				awaiting = true
				continue
			}
			counted, err := s.give(ctx, p)
			if err != nil {
				return awaiting, false, err
			}
			if counted && reject {
				// The Run is Denied and waits for nothing else.
				return awaiting, false, nil
			}
		}
	}
	return awaiting, false, nil
}

// askApproval asks whether to approve the Run named name when in is an approval of it, unless
// asked says that it did, and reports whether the answer was no. An approval that is not the
// caller's to give is not asked about: it is refused, which tells why.
func (s *session) askApproval(ctx context.Context, name string, in inputObject, asked *bool) (no bool, err error) {
	if *asked || in.Spec.Type != kinds.InputApproval {
		return false, nil
	}
	left, err := s.toAsk(ctx, []inputObject{in})
	if err != nil || len(left) == 0 {
		return false, err
	}
	*asked = true
	if yes, err := s.ask(ctx, msg(msgApproveQuestion, shortID(name))); err != nil || yes {
		return false, err
	}
	say(s.env.Stdout, "%s\n", msg(msgNotApproved, shortID(name), ids.Short(name, nil)))
	return true, nil
}

// answerOf returns the answer that up1x approve gives the Input in of the
// Run named name: value for an approval. The answer to an Input a plugin
// asked for, or to what became of a Run, is typed by a person at a terminal, never given on the command
// line; without a terminal there is none, and ok is false.
func (s *session) answerOf(ctx context.Context, name string, in inputObject, value string, reject bool) (p api.AnswerParams, ok bool, err error) {
	p = api.AnswerParams{Input: in.Metadata.Name, Value: value, ResourceVersion: in.Metadata.ResourceVersion}
	if in.Spec.Type == kinds.InputApproval {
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
	p.Value, err = s.readAnswer(ctx, in)
	return p, err == nil, err
}

// requested reports whether a plugin asked for the Input in.
func requested(in inputObject) bool {
	return in.Metadata.Labels[kernelrun.LabelRequested] == "true"
}

// readAnswer asks the person at the terminal for the answer to the Input
// in that a plugin asked for: a line of text, one of the options of a
// choice, of which none is the default, or a secret at a hidden prompt.
func (s *session) readAnswer(ctx context.Context, in inputObject) (string, error) {
	if in.Spec.Type == kinds.InputSecret {
		if !s.env.stdinTerminal() {
			return "", usage("a secret is answered at a hidden prompt; run up1x approve in a terminal")
		}
		say(s.env.Stderr, "%s", sudoers.Printable(msg(msgInputPrompt, in.Spec.Prompt)))
		b, err := s.env.readHidden(ctx)
		defer clear(b)
		say(s.env.Stderr, "\n")
		if err != nil {
			return "", err
		}
		// The answer goes on as a string, as the API takes it, which Go
		// cannot clear.
		return string(b), nil
	}
	var opts []string
	if enum, _ := in.Spec.Schema["enum"].([]any); in.Spec.Type == kinds.InputChoice {
		for _, o := range enum {
			opts = append(opts, fmt.Sprint(o))
		}
	}
	if len(opts) > 0 {
		say(s.env.Stdout, "%s", sudoers.Printable(msg(msgChoicePrompt, in.Spec.Prompt, strings.Join(opts, "/"))))
	} else {
		say(s.env.Stdout, "%s", sudoers.Printable(msg(msgInputPrompt, in.Spec.Prompt)))
	}
	line, err := s.readLine(ctx)
	if errors.Is(err, errInterrupted) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("read the answer: %w", err)
	}
	answer := strings.TrimRight(line, "\r\n")
	if len(opts) > 0 && !slices.Contains(opts, answer) {
		return "", usage("nothing was answered: %q is none of %s", answer, strings.Join(opts, ", "))
	}
	return answer, nil
}

// ask asks a yes or no question at the terminal. The end of the input is a no, whatever
// was typed before it, and an interrupt is an error, as it answers nothing.
func (s *session) ask(ctx context.Context, question string) (bool, error) {
	say(s.env.Stdout, "%s", question)
	line, err := s.readLine(ctx)
	if errors.Is(err, errInterrupted) {
		return false, err
	}
	a := strings.ToLower(strings.TrimSpace(line))
	return err == nil && (a == "y" || a == "yes"), nil
}

// readLine reads the line that the person types after a question on standard output.
func (s *session) readLine(ctx context.Context) (string, error) {
	line, err := typed(ctx, func() (string, error) { return bufio.NewReader(s.env.Stdin).ReadString('\n') })
	s.screen.typed()
	if errors.Is(err, errInterrupted) {
		say(s.env.Stdout, "\n")
	}
	return line, err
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
	return s.list(ctx, api.ListParams{APIVersion: apiVersion, Kind: kind})
}

// list returns every object that p selects, whatever pages they take.
func (s *session) list(ctx context.Context, p api.ListParams) (*api.List, error) {
	out := &api.List{}
	p.Limit = 500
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
	s.notLoaded = d.NotLoaded
	k, err := findKind(d.Kinds, text)
	if err == nil && k == nil {
		err = noKind(d.Kinds, text)
	}
	return k, err
}

// warnNotLoaded tells, for a command that only reads, that the kernel has nothing
// installed and why, so that nothing keeps what it reads up to date.
func (s *session) warnNotLoaded() {
	if s.notLoaded != "" {
		say(s.env.Stderr, "warning: %s\n", msg(msgNotLoaded, printableLines(s.notLoaded)))
	}
}

// noKind is the error for text, which names none of all.
func noKind(all []api.KindInfo, text string) error {
	// Both names of one kind may be as close.
	var singular, plural []string
	for _, k := range all {
		singular, plural = append(singular, cmp.Or(k.Names.Singular, k.Names.Kind)), append(plural, k.Names.Plural)
	}
	return usage("no kind is named %q%s", text, cmp.Or(similar.Suggest(text, singular), similar.Suggest(text, plural)))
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
	ref := api.Ref{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}
	s.typed = append(s.typed, ref)
	return ref, nil
}

// meant returns err, with which a command ended, with the object that was likely meant
// when it says that one of those that the command names is not there.
func (s *session) meant(ctx context.Context, err error) error {
	je, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || je.Code != jsonrpc.CodeNotFound {
		return err
	}
	for _, ref := range s.typed {
		gerr := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, nil)
		if ge, ok := errors.AsType[*jsonrpc.Error](gerr); !ok || ge.Code != jsonrpc.CodeNotFound {
			continue
		}
		objs, lerr := s.listMine(ctx, api.ListParams{APIVersion: ref.APIVersion, Kind: ref.Kind})
		if lerr != nil {
			break // The error of the command says enough.
		}
		var names []string
		for _, o := range objs {
			names = append(names, o.Metadata.Name)
		}
		if like := similar.Name(ref.Name, names); like != "" {
			told := *je
			told.Message += msg(msgMeant, strings.ToLower(ref.Kind)+"/"+like)
			return &told
		}
	}
	return err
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
