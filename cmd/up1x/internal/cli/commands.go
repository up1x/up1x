package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/rules"
	"github.com/up1x/up1x/cmd/up1x/internal/steps"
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
	return s.answering(ctx, f, func() (*apply.WorkspaceResult, error) {
		if f.manifests != nil {
			return s.applyManifests(ctx, f)
		}
		return s.applyFiles(ctx, f)
	})
}

// applyFiles is cmdApply, and returns what the API answered, or nil when nothing was
// applied.
func (s *session) applyFiles(ctx context.Context, f *flags) (*apply.WorkspaceResult, error) {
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
			return nil, &usageError{msg: msg(msgNeedsConfirm), details: res.NeedsConfirmation}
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
	shown := res.Changes
	if !f.dryRun {
		shown = withoutProject(shown)
	}
	printChanges(s, shown, false, res.Held...)
	if res.PrunePostponed > 0 {
		s.listed = true
		say(s.env.Stdout, "%s\n", msg(msgPrunePostponed, res.PrunePostponed))
	}
	printWarnings(s, unsaid(res.Warnings, warned))
	stop, _ := s.tellWaits(ctx, api.CheckParams{Entry: p.Entry, Layer: p.Layer, NoLayer: p.NoLayer}, res.Changes)
	if f.dryRun {
		conclude(s, "", true, res.Changes)
		return &res, nil
	}
	s.tellServiceLeft(res.NoneActive)
	return &res, s.awaitApply(ctx, f, shown, res.Runs, stop)
}

// awaitApply waits for runs, the Runs of an apply that made changes, and for those that follow
// from them. It sums the apply up, and offers the kernel service for
// stop, what tellWaits returned.
func (s *session) awaitApply(ctx context.Context, f *flags, changes []apply.Change, runs, stop []string) error {
	codes, err := s.awaitWith(ctx, runs, f.wait, true)
	if err != nil {
		return err
	}
	conclude(s, msg(msgApplied), false, changes)
	// The kernel stops for it, so no Run is waited for any more.
	if err := s.offerService(ctx, stop); err != nil {
		return err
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
		s.env.warn(sudoers.Printable(x.Message), sudoers.Printable(x.Suggestion))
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
		s.env.warn(sudoers.Printable(w))
	}
}

func cmdTrust(ctx context.Context, s *session, f *flags) error {
	res, err := s.trust(ctx, f, "")
	if err != nil {
		return err
	}
	if f.output != "" {
		return s.print(res)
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
	if f.runs && (f.watch || f.rendered || !hasName) {
		return usage("usage: up1x get <kind>/<name> --runs")
	}
	k, err := s.kind(ctx, kindText)
	if err != nil {
		return err
	}
	if f.all && (hasName || !isRunKind(k)) {
		return usage("usage: up1x get runs --all")
	}
	s.warnNotLoaded()
	if hasName {
		return s.getOne(ctx, k, name, f)
	}
	if f.watch {
		return s.watch(ctx, k, "", f.all || !isRunKind(k))
	}
	list, err := s.listAll(ctx, k.APIVersion, k.Names.Kind)
	if err != nil {
		return err
	}
	if f.output != "" {
		return s.printAPI(list)
	}
	printList(s, k, list.Items, f.all)
	return nil
}

// getOne prints the object of the kind k called name, or what f asks for of it.
func (s *session) getOne(ctx context.Context, k *api.KindInfo, name string, f *flags) error {
	ref := api.Ref{APIVersion: k.APIVersion, Kind: k.Names.Kind, Name: name}
	s.typed = append(s.typed, ref)
	if k.Names.Kind == kinds.Run {
		var err error
		if ref.Name, err = s.runName(ctx, name); err != nil {
			return err
		}
	}
	if f.watch {
		return s.watch(ctx, k, ref.Name, true)
	}
	if f.rendered {
		return s.rendered(ctx, ref)
	}
	if f.runs {
		return s.runsOf(ctx, ref, f.output)
	}
	var raw jsontext.Value
	if err := s.call(ctx, api.MethodGet, api.GetParams{Ref: ref}, &raw); err != nil {
		return err
	}
	if f.output != "" {
		return s.printRaw(raw)
	}
	var o object.Object
	if err := value.Unmarshal(raw, &o); err != nil {
		return err
	}
	printObjects(s, k, []object.Object{o})
	return nil
}

// printList writes the table of objs, every object of the kind k. Without all, it leaves out the
// steps of Runs, and says on standard error how many there are.
func printList(s *session, k *api.KindInfo, objs []object.Object, all bool) {
	n := len(objs)
	if isRunKind(k) && !all {
		objs = slices.DeleteFunc(objs, isStep)
	}
	printObjects(s, k, objs)
	switch hidden := n - len(objs); hidden {
	case 0:
	case 1:
		say(s.env.Stderr, "%s\n", msg(msgStepNotShown))
	default:
		say(s.env.Stderr, "%s\n", msg(msgStepsNotShown, hidden))
	}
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
	return s.answering(ctx, f, func() (*apply.WorkspaceResult, error) {
		var res apply.AdoptResult
		if err := s.call(ctx, api.MethodAdopt, p, &res); err != nil {
			return nil, err
		}
		for _, sk := range res.Skipped {
			s.skip(sk.Message)
		}
		return &apply.WorkspaceResult{Runs: res.Runs}, s.awaitAll(ctx, res.Runs, f.wait)
	})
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
	if p.Inputs, err = s.inputs(ctx, f, p); err != nil {
		return err
	}
	if f.dashed {
		p.Args = f.afterDash
	}
	var res api.RunResult
	if err := s.call(ctx, api.MethodRun, p, &res); err != nil {
		return s.howToRun(ctx, err, f, p)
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
	d, err := s.discover(ctx)
	if err != nil {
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
				kind := k.Names.AsSingular()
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
	runs, err := s.toApprove(ctx, f)
	if err != nil || len(runs) == 0 {
		return err
	}
	if s.env.doc != nil {
		return s.approveForDocument(ctx, f, runs, value)
	}
	// Of one Run that no apply made, standard output is what up1x run would write there.
	alone, back := false, func() {}
	if f.applyID == "" && len(runs) == 1 {
		r, err := s.run(ctx, runs[0])
		if err != nil {
			return err
		}
		alone = r.Spec.CausedBy == nil || r.Spec.CausedBy.Apply == nil
	}
	// The whole that each Run is a step of is followed only where the person can answer what
	// it asks next.
	var wholes map[string]string
	if f.applyID == "" && !f.reject && s.interactive() {
		if wholes, err = s.wholesOf(ctx, runs); err != nil {
			return err
		}
	}
	// A question that would go to a file is asked where the person sees it.
	onStdout := s.interactive() && !s.env.isTerminal(s.env.Stderr)
	if alone && !onStdout {
		back = s.toStderr()
	}
	rejected, err := s.answerRuns(ctx, runs, value, f.reject)
	back()
	if err != nil {
		return err
	}
	switch {
	case f.reject:
		runs = rejected
	case wholes != nil && len(runs) > 1:
		s.tellsSteps, runs = true, s.toFollow(runs, rejected, wholes)
	}
	switch {
	case !alone:
		err = s.awaitAll(ctx, runs, f.wait)
	case len(rejected) == 0 && wholes[runs[0]] != "":
		err = s.awaitStep(ctx, runs[0], wholes[runs[0]], f, onStdout)
	default:
		err = s.awaitRun(ctx, runs[0], f, onStdout)
	}
	if _, ended := errors.AsType[*exitError](err); f.reject && ended {
		// That they are Denied is what was asked for.
		return nil
	}
	return err
}

// approveForDocument is cmdApprove with -o of runs, which get the answer value: the document has
// how the one Run stands that the command names, or all those of the apply that it names.
func (s *session) approveForDocument(ctx context.Context, f *flags, runs []string, value string) error {
	rejected, err := s.answerRuns(ctx, runs, value, f.reject)
	_, awaits := errors.AsType[*exitError](err)
	if err != nil && !awaits {
		return err
	}
	if s.refused != nil {
		// Another answer counted, so the command goes on.
		s.env.doc.warn(errorText(s.refused))
	}
	if f.reject && !awaits {
		runs = rejected
	}
	wait := func() error {
		if awaits {
			// What is left needs a terminal.
			return err
		}
		return s.awaitAll(ctx, runs, f.wait)
	}
	if f.applyID == "" {
		err = s.printOutcome(ctx, runs[0], wait())
	} else {
		err = s.answering(ctx, f, func() (*apply.WorkspaceResult, error) { return &apply.WorkspaceResult{Runs: runs}, wait() })
	}
	if _, ended := errors.AsType[*exitError](err); f.reject && !awaits && ended {
		// That they are Denied is what was asked for.
		return nil
	}
	return err
}

// answerRuns gives each of runs the answer value, or rejects it, as up1x approve does, and
// returns those that were rejected. It fails when an Input still waits for an answer typed
// at a terminal, or no answer counted and the person left none for later.
func (s *session) answerRuns(ctx context.Context, runs []string, value string, reject bool) (rejected []string, err error) {
	awaiting := false
	for _, name := range runs {
		waits, no, err := s.answerRun(ctx, name, value, reject)
		if err != nil {
			return nil, err
		}
		awaiting = awaiting || waits
		if no {
			rejected = append(rejected, name)
		}
	}
	if awaiting {
		return nil, &exitError{code: ExitAwaiting}
	}
	if err := s.uncounted(); err != nil {
		return nil, err
	}
	if s.answered == 0 && len(s.postponed) == 0 {
		return nil, usage("no Input awaits an answer")
	}
	return rejected, nil
}

// askInputs asks the person at the terminal about each pending approval of
// the Run named name, once. It reports whether the Run waits only for Inputs
// that the command asked about before or that the person answered already, and
// so for someone else. An approval that the person gave with the yes to a delete is
// not asked for again. A no denies the Run, so nothing is asked after it, and nor is once
// the person left a question for later: the Run then waits as for someone else.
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
			p.Value, ended, err = s.answerTo(ctx, name, in)
			if errors.Is(err, errLater) {
				// Somebody else may have answered while the question was open.
				s.leave(left)
				return false, nil
			}
			if err != nil || ended {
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
		case err != nil:
			return false, err
		case counted && rejects(in, p):
			s.tellRejected(ctx, name, in)
			return false, nil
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
	return s.askApproval(ctx, name, in)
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
// the Run, as they see only here what it is about, and nothing more once they leave a
// question for later. It reports whether an Input still waits for an answer typed at a
// terminal, and whether the Run was rejected.
func (s *session) answerRun(ctx context.Context, name, value string, reject bool) (awaiting, rejected bool, err error) {
	asked := reject || !s.interactive()
	for _, passwords := range []bool{false, true} {
		pending, err := s.pendingInputs(ctx, name)
		if err != nil {
			return awaiting, false, err
		}
		for _, in := range pending {
			if password(in) != passwords {
				continue
			}
			if reject && unknown(in) {
				err := usage("%s", msg(msgUnknownReject, shortID(name), shortID(name)))
				s.env.fail(err.Error())
				s.refused = cmp.Or(s.refused, err)
				continue
			}
			p, ok, err := s.answerOf(ctx, name, in, &value, reject, &asked)
			if errors.Is(err, errLater) {
				s.leave(pending)
				return awaiting, false, nil
			}
			if err != nil {
				return awaiting, false, err
			}
			if !ok {
				awaiting = true
				continue
			}
			counted, err := s.give(ctx, p)
			if err != nil {
				return awaiting, false, err
			}
			if counted && rejects(in, p) {
				// The Run is Denied and waits for nothing else.
				s.tellRejected(ctx, name, in)
				return awaiting, true, nil
			}
		}
	}
	return awaiting, false, nil
}

// answerOf returns the answer that up1x approve gives the Input in of the
// Run named name: value for an approval, which becomes what the person at the terminal says
// unless asked tells that they were asked, or the approval is not theirs to give: it is
// refused, which tells why. The answer to an Input a plugin
// asked for, or to what became of a Run, is typed by a person at a terminal, never given on the command
// line; without a terminal there is none, and ok is false.
func (s *session) answerOf(ctx context.Context, name string, in inputObject, value *string, reject bool, asked *bool) (p api.AnswerParams, ok bool, err error) {
	p = api.AnswerParams{Input: in.Metadata.Name, ResourceVersion: in.Metadata.ResourceVersion}
	if in.Spec.Type == kinds.InputApproval {
		if !reject {
			err = s.showApproval(ctx, name, in)
		}
		if err == nil && !*asked {
			var mine []inputObject
			if mine, err = s.toAsk(ctx, []inputObject{in}); len(mine) > 0 {
				*asked = true
				*value, err = s.askApproval(ctx, name, in)
			}
		}
		p.Value = *value
		return p, true, err
	}
	p.Reject = reject
	if reject {
		return p, true, nil
	}
	if !s.interactive() {
		say(s.env.Stdout, "%s\n", msg(msgAwaitingInput, shortID(name), shortID(name)))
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
// choice, of which none is the default, or a secret at a hidden prompt. A text or a choice
// may be left for later (errLater).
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
	question := msg(msgInputPrompt, in.Spec.Prompt)
	if len(opts) > 0 {
		question = msg(msgChoicePrompt, in.Spec.Prompt, strings.Join(opts, "/"))
	}
	return s.askFor(ctx, sudoers.Printable(question), func(line string) (string, bool) {
		return line, len(opts) == 0 || slices.Contains(opts, line)
	})
}

// askFor asks question at the terminal until parse takes the line that the person typed. An
// empty line and the end of the input, whatever was typed before it, are errLater.
func (s *session) askFor(ctx context.Context, question string, parse func(line string) (answer string, ok bool)) (string, error) {
	for {
		say(s.env.Stdout, "%s", question)
		line, err := s.readLine(ctx)
		switch {
		case errors.Is(err, errInterrupted):
			return "", err
		case errors.Is(err, io.EOF):
			say(s.env.Stdout, "\n")
			return "", errLater
		case err != nil:
			return "", fmt.Errorf("read the answer: %w", err)
		}
		if line = strings.TrimRight(line, "\r\n"); line == "" {
			return "", errLater
		}
		if answer, ok := parse(line); ok {
			return answer, nil
		}
	}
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
	ref = strings.TrimPrefix(ref, "run/")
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
		_, ambiguous := errors.AsType[*ids.AmbiguousError](err)
		return "", &usageError{msg: fmt.Sprintf("run %s: %v", ref, err), ambiguous: ambiguous}
	}
	return name, nil
}

// shortID shows the id of a Run as its last 8 hex digits, which every command takes.
func shortID(id string) string { return ids.Short(id, nil) }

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

// discover returns the installed kinds. A workspace that was never applied has none.
func (s *session) discover(ctx context.Context) (d api.Discovery, err error) {
	if err := s.call(ctx, api.MethodDiscover, nil, &d); err != nil {
		return d, err
	}
	return d, d.Installed()
}

// kind returns the kind that text names: its kind, singular, plural or
// short name, ignoring case, or <plural>.<group>.
func (s *session) kind(ctx context.Context, text string) (*api.KindInfo, error) {
	d, err := s.discover(ctx)
	if err != nil {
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
		s.env.warn(msg(msgNotLoaded, printableLines(s.notLoaded)))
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

// print makes v the answer of a command with -o, to which its warnings are added.
func (s *session) print(v any) error { return s.env.print(v) }

// printAPI is printRaw of v, which holds what the API answered.
func (s *session) printAPI(v any) error {
	b, err := jcs.Marshal(v)
	if err != nil {
		return err
	}
	return s.printRaw(b)
}

// printRaw makes the JSON value raw, what the API answered, the answer of a command with -o,
// as it is, and prints it as YAML for any other.
func (s *session) printRaw(raw []byte) error {
	if d := s.env.doc; d != nil {
		d.answer, d.exact = raw, true
		return nil
	}
	v, err := value.Decode(raw)
	if err != nil {
		return err
	}
	return s.printYAML(v)
}

// printYAML writes v, in the value model, as YAML.
func (s *session) printYAML(v any) error {
	b, err := yamlOf(v)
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

// sleep waits for pollInterval, or until ctx is done.
func sleep(ctx context.Context) error {
	t := time.NewTimer(pollInterval)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// runObject is a Run as the API gives it.
type runObject = steps.Run

// inputObject is an Input as the API gives it.
type inputObject struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   object.Meta       `json:"metadata"`
	Spec       kinds.InputSpec   `json:"spec"`
	Status     kinds.InputStatus `json:"status"`
}
