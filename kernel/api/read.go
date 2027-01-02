package api

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/check"
	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

// Subresources that api/get reads.
const (
	SubStatus   = "status"
	SubRendered = "rendered"
	SubRuns     = "runs"
	SubLogs     = "logs"
	SubInput    = "input"
	SubHistory  = "history"

	// SubValue is the value of a Secret, which api/setSecretValue writes
	// and nothing reads.
	SubValue = "value"
)

// Ref names an object.
type Ref struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitzero"`
	Name       string `json:"name"`
}

func (r Ref) key() (object.Key, error) {
	if r.APIVersion == "" || r.Kind == "" || r.Name == "" {
		return object.Key{}, invalid("apiVersion, kind and name are all needed")
	}
	ns := r.Namespace
	if ns == "" {
		ns = object.DefaultNamespace
	}
	return object.Key{APIVersion: r.APIVersion, Kind: r.Kind, Namespace: ns, Name: r.Name}, nil
}

// GetParams are the params of api/get.
type GetParams struct {
	Ref
	// Subresource is empty for the object itself, or status, rendered,
	// runs, logs, input or history.
	Subresource string `json:"subresource,omitzero"`
	// After is, for logs, the sequence number of the last entry already
	// read; zero reads from the start.
	After int64 `json:"after,omitzero"`
	// Revision is, for history, the number of the one revision to return,
	// with its spec; zero lists all.
	Revision int64 `json:"revision,omitzero"`
}

// History is the result of api/get of history: the revisions of the
// declared spec that the store keeps, oldest first, without their specs.
type History struct {
	Revisions []Revision `json:"revisions"`
}

// Revision is a revision of the declared spec of an object, and the result
// of api/get of history with a revision.
type Revision struct {
	Revision int64 `json:"revision"`
	// Principal is on whose behalf the spec was written.
	Principal    string `json:"principal"`
	FieldManager string `json:"fieldManager"`
	At           string `json:"at"`
	// Spec is absent in a History.
	Spec map[string]any `json:"spec,omitzero"`
}

// Rendered is the result of api/get of rendered.
type Rendered struct {
	Spec      map[string]any `json:"spec"`
	Generated map[string]any `json:"rendered,omitzero"`
	DependsOn []object.Key   `json:"dependsOn,omitzero"`
}

// Logs is the result of api/get of logs: the entries after After, and
// whether the Run has ended, so no entry follows those read.
type Logs struct {
	Entries []LogEntry `json:"entries"`
	// Next is the After of the next read.
	Next  int64 `json:"next"`
	Ended bool  `json:"ended"`
}

// LogEntry is a chunk of the output of a Run.
type LogEntry struct {
	Seq    int64  `json:"seq"`
	Stream string `json:"stream"`
	At     string `json:"at"`
	Data   string `json:"data"`
}

// timeFormat is how the time of a log entry is written.
const timeFormat = time.RFC3339Nano

// A page of api/get of logs ends after logPage entries, or before the one that
// takes its data past logPageBytes. In JSON a byte takes up to six, which is
// still well under the largest message.
const (
	logPage      = 1000
	logPageBytes = 1 << 20
)

func (s *Server) get(ctx context.Context, c Caller, p GetParams) (any, error) {
	key, err := p.key()
	if err != nil {
		return nil, err
	}
	if p.Subresource == SubValue {
		return nil, invalid("the value of a Secret can only be written, with %s", MethodSetSecretValue)
	}
	if s.Reconciled != nil && (p.Subresource == "" || p.Subresource == SubStatus) {
		s.Reconciled(ctx, p.APIVersion, p.Kind)
	}
	var rec store.Record
	var related []store.Record
	err = s.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := s.judge(ctx, tx, c)
		if err != nil {
			return err
		}
		rec, err = tx.Get(ctx, key)
		if err := mayRead(ctx, tx, j, kinds.VerbGet, key, rec, err); err != nil {
			return err
		}
		if err != nil && p.Subresource != SubHistory {
			return err
		}
		// The target of a Run says who may read it, so the right on key is the
		// right on its Runs, and that on a Run the right on its Inputs.
		switch p.Subresource {
		case SubRuns:
			related, err = listAll(ctx, tx, store.ListOptions{
				APIVersion: kinds.APIVersion, Kind: kinds.Run,
				Labels: map[string]string{run.LabelTarget: rec.Object.Metadata.UID},
			})
		case SubInput:
			if !isRun(key) {
				return invalid("only a Run has the subresource input")
			}
			related, err = listAll(ctx, tx, store.ListOptions{
				APIVersion: kinds.APIVersion, Kind: kinds.Input,
				Labels: map[string]string{run.LabelRun: key.Name},
			})
		default:
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	switch p.Subresource {
	case SubHistory:
		return s.history(ctx, key, p.Revision)
	case "":
		return rec.Object, nil
	case SubStatus:
		return rec.Object.Status, nil
	case SubRendered:
		return Rendered{Spec: rec.Effective, Generated: rec.Rendered, DependsOn: rec.DependsOn}, nil
	case SubRuns, SubInput:
		return objects(related), nil
	case SubLogs:
		if !isRun(key) {
			return nil, invalid("only a Run has the subresource logs")
		}
		return s.logs(ctx, rec, p.After)
	}
	return nil, invalid("unknown subresource %q", p.Subresource)
}

func isRun(k object.Key) bool { return k.APIVersion == kinds.APIVersion && k.Kind == kinds.Run }

func (s *Server) history(ctx context.Context, key object.Key, number int64) (any, error) {
	out := func(r store.Revision, spec map[string]any) Revision {
		return Revision{
			Revision: r.Number, Principal: r.Author.Principal, FieldManager: r.Author.FieldManager,
			At: r.At.UTC().Format(timeFormat), Spec: spec,
		}
	}
	if number != 0 {
		r, err := apply.FindRevision(ctx, s.Store, key, number)
		if err != nil {
			return nil, err
		}
		return out(r, r.Spec), nil
	}
	revs, err := s.Store.Revisions(ctx, key)
	if err != nil {
		return nil, err
	}
	h := History{Revisions: []Revision{}}
	for _, r := range revs {
		h.Revisions = append(h.Revisions, out(r, nil))
	}
	return h, nil
}

func (s *Server) logs(ctx context.Context, rec store.Record, after int64) (Logs, error) {
	c, err := run.Decode(rec)
	if err != nil {
		return Logs{}, err
	}
	// The phase is read before the entries, so a Run that has ended has
	// written them all.
	var entries []store.LogEntry
	var more bool
	if c.Status.Logs == kinds.LogsEphemeral {
		entries, more = s.Followed.Read(c, after, logPage, logPageBytes)
	} else if entries, more, err = s.Store.ReadLog(ctx, rec.Object.Metadata.UID, after, logPage, logPageBytes); err != nil {
		return Logs{}, err
	}
	out := Logs{Entries: []LogEntry{}, Next: after}
	for _, e := range entries {
		out.Entries = append(out.Entries, LogEntry{Seq: e.Seq, Stream: e.Stream, At: e.At.UTC().Format(timeFormat), Data: string(e.Data)})
		out.Next = e.Seq
	}
	out.Ended = c.Status.Phase.Final() && !more
	return out, nil
}

// ListParams are the params of api/list.
type ListParams struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	// LabelSelector is a comma separated list of key=value, or of !key for the objects
	// without that label.
	LabelSelector string `json:"labelSelector,omitzero"`
	// FieldSelector is a comma separated list of field=value or
	// field!=value, over metadata.name, metadata.namespace and
	// status.phase.
	FieldSelector string `json:"fieldSelector,omitzero"`
	// Reverse lists the objects from the last name to the first, so the newest Run first.
	Reverse  bool   `json:"reverse,omitzero"`
	Limit    int    `json:"limit,omitzero"`
	Continue string `json:"continue,omitzero"`
}

// List is the result of api/list.
type List struct {
	Items           []object.Object `json:"items"`
	ResourceVersion string          `json:"resourceVersion"`
	Continue        string          `json:"continue,omitzero"`
}

// maxPage is the most that the objects of a page of a list take together, so that it
// fits a message; an object that takes more is a page of its own.
const maxPage = 8 << 20

func (s *Server) list(ctx context.Context, c Caller, p ListParams) (List, error) {
	if p.APIVersion == "" || p.Kind == "" {
		return List{}, invalid("apiVersion and kind are both needed")
	}
	if p.Limit < 0 {
		return List{}, invalid("limit must not be negative")
	}
	labels, without, err := parseLabels(p.LabelSelector)
	if err != nil {
		return List{}, err
	}
	fields, err := parseFields(p.FieldSelector)
	if err != nil {
		return List{}, err
	}
	if s.Reconciled != nil {
		s.Reconciled(ctx, p.APIVersion, p.Kind)
	}
	var page store.Page
	err = s.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := s.judge(ctx, tx, c)
		if err != nil {
			return err
		}
		if j != nil {
			if err := j.Could(rbac.Request{Verb: kinds.VerbList, Target: object.Key{APIVersion: p.APIVersion, Kind: p.Kind}}); err != nil {
				return err
			}
		}
		opts := store.ListOptions{APIVersion: p.APIVersion, Kind: p.Kind, Labels: labels, Without: without, Reverse: p.Reverse, Limit: p.Limit, Continue: p.Continue}
		if page, err = tx.List(ctx, opts); err != nil || j == nil {
			return err
		}
		return listed(ctx, tx, j, opts, &page)
	})
	if err != nil {
		return List{}, err
	}
	// The fields are matched within the page, so a page may hold fewer
	// objects than the limit; the next one still follows from the last
	// object read.
	out := List{Items: []object.Object{}, ResourceVersion: page.ResourceVersion, Continue: page.Continue}
	size := 0
	for i, rec := range page.Items {
		if !fields.match(rec.Object) {
			continue
		}
		b, err := jcs.Marshal(rec.Object)
		if err != nil {
			return List{}, err
		}
		if size += len(b); size > maxPage && len(out.Items) > 0 {
			out.Continue = store.ContinueAfter(page.Items[i-1].Object.Key())
			break
		}
		out.Items = append(out.Items, rec.Object)
	}
	return out, nil
}

// listed leaves in page, which opts gave, what j may list, and fills it from the
// next ones up to the limit: its token names the last object that j may list,
// never one that it may not.
func listed(ctx context.Context, tx *store.Tx, j *rbac.Judge, opts store.ListOptions, page *store.Page) error {
	next := page.Continue
	items, err := j.Listed(ctx, tx, page.Items)
	for err == nil && next != "" && len(items) <= opts.Limit {
		opts.Continue = next
		var more store.Page
		if more, err = tx.List(ctx, opts); err != nil {
			break
		}
		var ok []store.Record
		ok, err = j.Listed(ctx, tx, more.Items)
		items, next = append(items, ok...), more.Continue
	}
	if err != nil {
		return err
	}
	page.Items, page.Continue = items, ""
	if opts.Limit > 0 && len(items) > opts.Limit {
		page.Items = items[:opts.Limit]
		page.Continue = store.ContinueAfter(page.Items[opts.Limit-1].Object.Key())
	}
	return nil
}

// parseLabels returns the labels that the objects that sel selects have, and those that they
// do not have.
func parseLabels(sel string) (labels map[string]string, without []string, err error) {
	if sel == "" {
		return nil, nil, nil
	}
	labels = map[string]string{}
	for term := range strings.SplitSeq(sel, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(term), "=")
		name, absent := strings.CutPrefix(k, "!")
		if ok == absent || name == "" || strings.HasSuffix(k, "!") {
			return nil, nil, invalid("labelSelector term %q is not key=value or !key", term)
		}
		if absent {
			without = append(without, name)
		} else {
			labels[k] = strings.TrimPrefix(v, "=")
		}
	}
	return labels, without, nil
}

type fieldTerm struct {
	field, value string
	not          bool
}

type fieldTerms []fieldTerm

var selectableFields = []string{"metadata.name", "metadata.namespace", "status.phase"}

func parseFields(sel string) (fieldTerms, error) {
	if sel == "" {
		return nil, nil
	}
	var out fieldTerms
	for term := range strings.SplitSeq(sel, ",") {
		term = strings.TrimSpace(term)
		var t fieldTerm
		var ok bool
		if t.field, t.value, ok = strings.Cut(term, "!="); ok {
			t.not = true
		} else if t.field, t.value, ok = strings.Cut(term, "=="); !ok {
			t.field, t.value, ok = strings.Cut(term, "=")
		}
		if !ok {
			return nil, invalid("fieldSelector term %q is not field=value or field!=value", term)
		}
		if !slices.Contains(selectableFields, t.field) {
			return nil, invalid("fieldSelector cannot select %q; it selects %s", t.field, strings.Join(selectableFields, ", "))
		}
		out = append(out, t)
	}
	return out, nil
}

func (ts fieldTerms) match(o object.Object) bool {
	for _, t := range ts {
		var v string
		switch t.field {
		case "metadata.name":
			v = o.Metadata.Name
		case "metadata.namespace":
			v = o.Metadata.Namespace
		case "status.phase":
			v, _ = o.Status["phase"].(string)
		}
		if (v == t.value) == t.not {
			return false
		}
	}
	return true
}

// WatchParams are the params of api/watch.
type WatchParams struct {
	// APIVersion and Kind, when set, keep only the changes of that kind.
	APIVersion string `json:"apiVersion,omitzero"`
	Kind       string `json:"kind,omitzero"`
	// ResourceVersion is the resource version after which the changes
	// follow; empty follows the changes made from now on.
	ResourceVersion string `json:"resourceVersion,omitzero"`
}

// WatchEvent is the params of an api/watchEvent notification.
type WatchEvent struct {
	Type string `json:"type"`
	// ResourceVersion is that of the change.
	ResourceVersion string     `json:"resourceVersion"`
	Key             object.Key `json:"key"`
	// Object is the object as it stands when the event is sent, absent for
	// a deletion or when it was deleted since.
	Object *object.Object `json:"object,omitzero"`
}

// watch sends an api/watchEvent for each change after p.ResourceVersion
// until the caller goes away. It answers only with an error: Compacted
// when the changes after p.ResourceVersion are no longer kept, after which
// the client lists again.
func (s *Server) watch(ctx context.Context, caller Caller, p WatchParams) error {
	if caller.Notify == nil {
		return invalid("this connection cannot watch")
	}
	if err := s.mayWatch(ctx, caller, p); err != nil {
		return err
	}
	for ch, err := range s.Store.Watch(ctx, p.ResourceVersion) {
		if err != nil {
			return err
		}
		if (p.APIVersion != "" && ch.Key.APIVersion != p.APIVersion) || (p.Kind != "" && ch.Key.Kind != p.Kind) {
			continue
		}
		ev, err := s.event(ctx, caller, ch)
		if _, ok := errors.AsType[*rbac.Error](err); ok {
			continue
		}
		if err != nil {
			return err
		}
		if err := caller.Notify(ctx, MethodWatchEvent, ev); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// mayWatch refuses, on a server, a watch of a kind of which c may watch no
// object. A watch of every kind gives the changes that it may see.
func (s *Server) mayWatch(ctx context.Context, c Caller, p WatchParams) error {
	if !s.Serve || p.Kind == "" || p.APIVersion == "" {
		return nil
	}
	return s.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := s.judge(ctx, tx, c)
		if err != nil {
			return err
		}
		return j.Could(rbac.Request{Verb: kinds.VerbWatch, Target: object.Key{APIVersion: p.APIVersion, Kind: p.Kind}})
	})
}

// event returns the event of ch, or on a server an *rbac.Error for one that c
// may not see. The transaction that reads the object, which may have changed
// since ch, reads the rights too. The object of a deletion is gone, so that no
// when is true of it.
func (s *Server) event(ctx context.Context, c Caller, ch store.Change) (WatchEvent, error) {
	ev := WatchEvent{Type: string(ch.Type), ResourceVersion: ch.ResourceVersion, Key: ch.Key}
	if ch.Type == store.Deleted && !s.Serve {
		return ev, nil
	}
	err := s.Store.Tx(ctx, func(tx *store.Tx) error {
		j, err := s.judge(ctx, tx, c)
		if err != nil {
			return err
		}
		rec, err := tx.Get(ctx, ch.Key)
		if err == nil && (ch.Type == store.Deleted || rec.Object.Metadata.UID != ch.UID) {
			err = store.ErrNotFound
		}
		if err := mayRead(ctx, tx, j, kinds.VerbWatch, ch.Key, rec, err); err != nil {
			return err
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		ev.Object = &rec.Object
		return err
	})
	return ev, err
}

// Discovery is the result of api/discover.
type Discovery struct {
	Described
	Kinds []KindInfo `json:"kinds"`
	// NotLoaded says why the kernel has nothing installed, when it has not. Kinds are
	// then those of the latest apply, for reading what is stored, or what Source says when
	// there was none.
	NotLoaded string `json:"notLoaded,omitzero"`
}

// KindInfo describes a kind.
type KindInfo struct {
	APIVersion string      `json:"apiVersion"`
	Names      kinds.Names `json:"names"`
	Origin     string      `json:"origin"`
	// Package is the name of the Package that brings the kind.
	Package string `json:"package,omitzero"`
	// Owner is who runs the actions of a kind from a Package: plugin,
	// compose or data. It is empty for an Interface, which is Abstract.
	Owner     string   `json:"owner,omitzero"`
	Abstract  bool     `json:"abstract,omitzero"`
	Shorthand string   `json:"shorthand,omitzero"`
	Actions   []string `json:"actions,omitzero"`
	// DefaultAction is the action of up1x run without one.
	DefaultAction string `json:"defaultAction,omitzero"`
	// Lifecycle names the actions that converge, delete and adopt an object.
	Lifecycle kinds.Lifecycle `json:"lifecycle,omitzero"`
	// Columns are the columns of a table of objects of the kind.
	Columns []kinds.Column `json:"columns,omitzero"`
}

func (s *Server) discover(ctx context.Context, c Caller, p DescribeParams) (Discovery, error) {
	_, missing := s.installed()
	in, from, err := s.describing(ctx, c, p.Entry)
	if je, ok := errors.AsType[*jsonrpc.Error](err); ok && je.Reason() == ReasonNotLoaded {
		return s.discoverStored(ctx, je)
	}
	if err != nil {
		return Discovery{}, err
	}
	out := Discovery{Described: from, Kinds: []KindInfo{}}
	if je, ok := errors.AsType[*jsonrpc.Error](missing); ok && from.Source != SourceInstalled {
		out.NotLoaded = je.Message
	}
	for _, k := range in.Catalog.Kinds() {
		out.Kinds = append(out.Kinds, kindInfo(k))
	}
	return out, nil
}

// discoverStored returns the kernel kinds and those of the Definitions in the store,
// while the kernel has nothing installed as missing, its error, says.
func (s *Server) discoverStored(ctx context.Context, missing *jsonrpc.Error) (Discovery, error) {
	out := Discovery{Source: SourceInstalled, Kinds: []KindInfo{}, NotLoaded: missing.Message}
	for _, n := range kinds.KernelNames() {
		out.Kinds = append(out.Kinds, kindInfo(&catalog.Kind{Group: kinds.Group, Version: kinds.KernelVersion, Names: n, Origin: kinds.OriginKernel}))
	}
	err := s.Store.Tx(ctx, func(tx *store.Tx) error {
		defs, err := listAll(ctx, tx, store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Definition})
		for _, d := range defs {
			k := &catalog.Kind{Origin: kinds.OriginPackage, Spec: &kinds.DefinitionSpec{}}
			if err := value.UnmarshalValue(d.Object.Spec, k.Spec); err != nil {
				return err
			}
			k.Group, k.Names, k.Shorthand = k.Spec.Group, k.Spec.Names, k.Spec.Shorthand
			if len(k.Spec.Versions) > 0 { // one, as install checked
				k.Version = k.Spec.Versions[0].Name
			}
			info := kindInfo(k)
			for _, o := range d.Object.Metadata.OwnerReferences {
				info.Package = o.Name
			}
			out.Kinds = append(out.Kinds, info)
		}
		return err
	})
	if err != nil {
		return Discovery{}, err
	}
	return out, nil
}

// kernelColumns are the columns of the kernel kinds, which have no Definition.
var kernelColumns = map[string][]kinds.Column{
	kinds.Project: {{Name: "Description", Path: ".spec.description"}},
	kinds.Package: {{Name: "Version", Path: ".spec.version"}, {Name: "From", Path: ".status.source"}},
	kinds.Definition: {
		{Name: "Kind", Path: ".spec.names.kind"}, {Name: "Group", Path: ".spec.group"},
	},
	kinds.Run: {
		{Name: "Kind", Path: ".spec.target.kind"},
		{Name: "Target", Path: ".spec.target.name"},
		{Name: "Action", Path: ".spec.action"},
		{Name: "Phase", Path: ".status.phase"},
		{Name: "Principal", Path: ".spec.principal"},
	},
	kinds.Input: {
		{Name: "Run", Path: ".spec.runRef"}, {Name: "Type", Path: ".spec.type"}, {Name: "Phase", Path: ".status.phase"},
	},
	kinds.Policy:      {{Name: "Decision", Path: ".spec.decision"}, {Name: "Message", Path: ".spec.message"}},
	kinds.Role:        {{Name: "Rules", Path: ".spec.rules"}},
	kinds.RoleBinding: {{Name: "Role", Path: ".spec.role"}, {Name: "Subjects", Path: ".spec.subjects"}},
	// The names of the keys: an object never holds the values.
	kinds.Secret:  {{Name: "Keys", Path: ".spec.keys"}},
	kinds.Overlay: {{Name: "Kind", Path: ".spec.target.kind"}, {Name: "Target", Path: ".spec.target.name"}},
	kinds.Plugin:  {{Name: "Version", Path: ".spec.version"}, {Name: "Protocol", Path: ".status.protocolVersion"}},
}

func kindInfo(k *catalog.Kind) KindInfo {
	info := KindInfo{APIVersion: k.APIVersion(), Names: k.Names, Origin: string(k.Origin), Abstract: k.Abstract(), Shorthand: k.Shorthand}
	if k.Spec == nil {
		info.Columns = kernelColumns[k.Names.Kind]
	}
	if k.Package != nil {
		info.Package = k.Package.Name()
	}
	if k.Spec != nil {
		switch o := k.Spec.Owner; {
		case o.Plugin != "":
			info.Owner = "plugin"
		case o.Compose:
			info.Owner = "compose"
		case o.Data:
			info.Owner = "data"
		}
		for _, a := range k.Spec.Actions {
			info.Actions = append(info.Actions, a.Name)
		}
		info.DefaultAction = k.Spec.DefaultAction
		info.Lifecycle = k.Lifecycle()
		for _, v := range k.Spec.Versions {
			if v.Name == k.Version {
				info.Columns = v.Columns
			}
		}
	}
	return info
}

// SchemaParams are the params of api/schema.
type SchemaParams struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
}

// Schema is the result of api/schema: the JSON Schema of the objects of a
// kernel kind, or the schemas of the spec and status of a kind from a
// Package.
type Schema struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Object     jsontext.Value `json:"object,omitzero"`
	Spec       map[string]any `json:"spec,omitzero"`
	Status     map[string]any `json:"status,omitzero"`
}

func (s *Server) schema(_ context.Context, p SchemaParams) (Schema, error) {
	in, err := s.installed()
	if err != nil {
		return Schema{}, err
	}
	k, err := in.Catalog.ForObject(p.APIVersion, p.Kind)
	if err != nil {
		return Schema{}, jsonrpc.NewError(jsonrpc.CodeNotFound, "NotFound", err.Error())
	}
	return schemaOf(k)
}

// schemaOf returns the schemas of the objects of k.
func schemaOf(k *catalog.Kind) (Schema, error) {
	out := Schema{APIVersion: k.APIVersion(), Kind: k.Names.Kind}
	if k.Spec == nil {
		b, err := spec.KindSchema(k.Names.Kind)
		if err != nil {
			return Schema{}, err
		}
		out.Object = b
		return out, nil
	}
	for _, v := range k.Spec.Versions {
		if v.Name == k.Version {
			out.Spec, out.Status = v.Schema.Spec, v.Schema.Status
		}
	}
	return out, nil
}

// FilesSchema is the result of api/filesSchema.
type FilesSchema struct {
	Described
	// Schema is the JSON Schema of the documents of the files of the
	// workspace, for editors.
	Schema map[string]any `json:"schema"`
	// PackageSchema is that of the documents of the files of a Package.
	PackageSchema map[string]any `json:"packageSchema"`
}

func (s *Server) filesSchema(ctx context.Context, c Caller, p DescribeParams) (FilesSchema, error) {
	in, from, err := s.describing(ctx, c, p.Entry)
	if err != nil {
		return FilesSchema{}, err
	}
	var builtIn []manifest.Manifest
	for _, p := range in.Packages {
		builtIn = append(builtIn, p.Objects(kinds.Profile(in.Project.Profile))...)
	}
	files, err := in.Catalog.FilesSchema(builtIn)
	if err != nil {
		return FilesSchema{}, err
	}
	pkg, err := in.Catalog.PackageSchema(builtIn)
	return FilesSchema{Described: from, Schema: files, PackageSchema: pkg}, err
}

// ExpandParams are the params of api/expand.
type ExpandParams struct {
	// Entry is the path of the entry file, relative to the workspace; empty
	// is the one the kernel was started with.
	Entry string `json:"entry,omitzero"`
}

// Expansion is the result of api/expand: the objects that the files of the
// workspace declare, in full.
type Expansion struct {
	Objects []object.Object `json:"objects"`
	// Definitions are those of the local Packages.
	Definitions []object.Object `json:"definitions,omitzero"`
}

func (s *Server) expand(ctx context.Context, p ExpandParams) (Expansion, error) {
	objs, defs, err := s.Workspace.Expand(ctx, p.Entry)
	return Expansion{Objects: objs, Definitions: defs}, err
}

// CheckParams are the params of api/check.
type CheckParams struct {
	// Entry is that of ExpandParams.
	Entry string `json:"entry,omitzero"`
	// Layer and NoLayer are those of ApplyWorkspaceParams.
	Layer   string `json:"layer,omitzero"`
	NoLayer bool   `json:"noLayer,omitzero"`
}

// CheckResult is the result of api/check: what the checks found in the files
// and the store of the workspace.
type CheckResult struct {
	Findings []check.Finding `json:"findings"`
}

func (s *Server) check(ctx context.Context, c Caller, p CheckParams) (CheckResult, error) {
	layer, err := layerOf(p.Layer, p.NoLayer)
	if err != nil {
		return CheckResult{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	found, err := s.Workspace.Check(ctx, apply.CheckRequest{Entry: p.Entry, Layer: layer, Owner: s.owner(c)})
	if err != nil {
		return CheckResult{}, err
	}
	return CheckResult{Findings: append([]check.Finding{}, found...)}, nil
}

func listAll(ctx context.Context, tx *store.Tx, opts store.ListOptions) ([]store.Record, error) {
	var out []store.Record
	for {
		page, err := tx.List(ctx, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Continue == "" {
			return out, nil
		}
		opts.Continue = page.Continue
	}
}

func objects(recs []store.Record) []object.Object {
	out := make([]object.Object, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Object)
	}
	return out
}
