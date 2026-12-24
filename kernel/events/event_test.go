package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/events"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// checkData checks the data of the system event ev against its schema in
// the spec.
func checkData(t *testing.T, ev map[string]any) {
	t.Helper()
	typ, _ := ev["type"].(string)
	raw, err := os.ReadFile(filepath.Join("../../spec/events", strings.TrimPrefix(typ, "dev.up1x.")+".data.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := value.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	s, err := schema.Compile(doc)
	if err != nil {
		t.Fatal(err)
	}
	data, err := value.Decode(mustJSON(t, ev["data"]))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(data); err != nil {
		t.Errorf("data of %s: %v", typ, err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCheckFollowsCloudEvents(t *testing.T) {
	t.Parallel()
	valid := func() map[string]any {
		return map[string]any{"specversion": "1.0", "id": "1", "source": "s", "type": "t"}
	}
	with := func(k string, v any) map[string]any {
		m := valid()
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	both := with("data", map[string]any{})
	both["data_base64"] = "eA=="
	for name, tc := range map[string]struct {
		ev map[string]any
		ok bool
	}{
		"minimal":            {valid(), true},
		"all optional":       {with("time", "2026-12-15T02:00:00Z"), true},
		"extension":          {with("traceparent2", "x"), true},
		"number extension":   {with("seq", json.Number("3")), true},
		"no id":              {with("id", nil), false},
		"empty source":       {with("source", ""), false},
		"no type":            {with("type", nil), false},
		"version 0.3":        {with("specversion", "0.3"), false},
		"empty subject":      {with("subject", ""), false},
		"bad time":           {with("time", "yesterday"), false},
		"uppercase name":     {with("traceParent", "x"), false},
		"object extension":   {with("ext", map[string]any{}), false},
		"data and base64":    {both, false},
		"empty dataschema":   {with("dataschema", ""), false},
		"underscore in name": {with("my_ext", "x"), false},
	} {
		err := events.Check(tc.ev)
		if (err == nil) != tc.ok {
			t.Errorf("%s: Check = %v, want ok %v", name, err, tc.ok)
		}
		if err != nil && !errors.Is(err, events.ErrInvalid) {
			t.Errorf("%s: error %v does not wrap ErrInvalid", name, err)
		}
	}
}

func TestMaskSensitiveMasksOnlyTheMarkedFields(t *testing.T) {
	t.Parallel()
	doc := map[string]any{"type": "object", "properties": map[string]any{
		"user": map[string]any{"type": "string"}, "token": map[string]any{"type": "string", "x-up1x-sensitive": true},
	}}
	got, err := events.MaskSensitive(doc, map[string]any{"user": "budi", "token": "abc"})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := got.(map[string]any)
	if m["user"] != "budi" || m["token"] == "abc" {
		t.Errorf("masked = %v", m)
	}
}

func TestRecordMakesTheEventsOfEachChangeOnceAcrossRestarts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "store.db"), store.Options{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	record := func() {
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			events.Record(rctx, st, time.Now, discard)
		}()
		// Wait until the recorder has handled every change so far.
		deadline := time.Now().Add(10 * time.Second)
		for {
			through, err := st.SystemEventsThrough(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var rv string
			_ = st.Tx(ctx, func(tx *store.Tx) error {
				rec, err := tx.Get(ctx, key())
				rv = rec.Object.Metadata.ResourceVersion
				return err
			})
			if through == rv {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the recorder did not catch up")
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		<-done
	}
	obj := object.Object{
		APIVersion: "example.com/v1", Kind: "Thing", Metadata: object.Meta{Name: "a", Namespace: object.DefaultNamespace},
		Spec: map[string]any{}, Status: map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": "2026-12-15T00:00:00Z"}}},
	}
	err = st.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Create(ctx, store.Record{Object: obj}, &store.Author{Principal: "user:budi", FieldManager: "test"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	record()
	record()
	got, _, err := st.EventsAfter(ctx, 0, events.SourceSystem, 100)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]int{}
	for _, e := range got {
		var ev map[string]any
		if err := json.Unmarshal(e.JSON, &ev); err != nil {
			t.Fatal(err)
		}
		types[ev["type"].(string)]++
		checkData(t, ev)
		if ev["subject"] != "thing/a" {
			t.Errorf("subject = %v, want thing/a", ev["subject"])
		}
	}
	if types[events.TypeObjectChanged] != 1 || types[events.TypeObjectCondition] != 1 || len(got) != 2 {
		t.Errorf("events = %v, want one object.changed and one object.condition", types)
	}
}

func key() object.Key {
	return object.Key{APIVersion: "example.com/v1", Kind: "Thing", Namespace: object.DefaultNamespace, Name: "a"}
}

func TestSystemEventsOfEachKindOfChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	kernel := func(kind, name string) object.Key {
		return object.Key{APIVersion: "up1x.dev/v1alpha1", Kind: kind, Namespace: object.DefaultNamespace, Name: name}
	}
	ready := map[string]any{"type": "Ready", "status": "False", "reason": "Stopped", "lastTransitionTime": "2026-12-15T00:00:00Z"}
	for name, tc := range map[string]struct {
		ch   store.Change
		obj  *object.Object
		want map[string]string // type to id
		run  string
	}{
		"input added": {
			ch:   store.Change{Type: store.Added, ResourceVersion: "5", UID: "u1", Key: kernel("Input", "in-1")},
			obj:  &object.Object{Spec: map[string]any{"runRef": "run-1", "type": "text", "prompt": "which?"}},
			want: map[string]string{events.TypeObjectChanged: "u1/5", events.TypeInputRequested: "u1"},
			run:  "run-1",
		},
		"plugin not ready": {
			ch:  store.Change{Type: store.Modified, ResourceVersion: "6", UID: "u2", Key: kernel("Plugin", "exec")},
			obj: &object.Object{Status: map[string]any{"conditions": []any{ready}}},
			want: map[string]string{
				events.TypeObjectChanged: "u2/6", events.TypeObjectCondition: "u2/Ready/False/2026-12-15T00:00:00Z",
				events.TypePluginHealth: "health/u2/Ready/False/2026-12-15T00:00:00Z",
			},
		},
		"deleted": {
			ch:   store.Change{Type: store.Deleted, ResourceVersion: "7", UID: "u3", Key: key(), Run: "run-2"},
			want: map[string]string{events.TypeObjectChanged: "u3/7"},
			run:  "run-2",
		},
	} {
		got := map[string]string{}
		for _, ev := range events.SystemEvents(tc.ch, tc.obj, at) {
			typ, _ := ev["type"].(string)
			got[typ], _ = ev["id"].(string)
			if r, _ := ev[events.ExtensionRun].(string); r != tc.run && (typ == events.TypeInputRequested || tc.ch.Run != "") {
				t.Errorf("%s: %s up1xrun = %q, want %q", name, typ, r, tc.run)
			}
			checkData(t, ev)
		}
		if len(got) != len(tc.want) {
			t.Errorf("%s: events = %v, want %v", name, got, tc.want)
		}
		for typ, id := range tc.want {
			if got[typ] != id {
				t.Errorf("%s: %s id = %q, want %q", name, typ, got[typ], id)
			}
		}
	}
}

func TestRecordGoesOnAfterTheChangesItMissedAreCompacted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	st, err := store.Open(ctx, filepath.Join(dir, "store.db"), store.Options{Workspace: dir, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	put := func(name string) string {
		var uid string
		err := st.Tx(ctx, func(tx *store.Tx) error {
			obj := object.Object{APIVersion: "example.com/v1", Kind: "Thing", Metadata: object.Meta{Name: name, Namespace: object.DefaultNamespace}, Spec: map[string]any{}}
			rec, err := tx.Create(ctx, store.Record{Object: obj}, &store.Author{Principal: "user:budi", FieldManager: "test"})
			uid = rec.Object.Metadata.UID
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return uid
	}
	put("missed")
	mu.Lock()
	now = now.Add(store.ChangeAge + time.Hour)
	mu.Unlock()
	if err := st.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		events.Record(rctx, st, time.Now, discard)
	}()
	defer func() {
		cancel()
		<-done
	}()
	// The recorder may start after this change; keep adding until one is
	// recorded.
	deadline := time.Now().Add(10 * time.Second)
	for i := 0; ; i++ {
		uid := put(fmt.Sprint("later-", i))
		time.Sleep(20 * time.Millisecond)
		got, _, err := st.EventsAfter(ctx, 0, events.SourceSystem, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got {
			if strings.HasPrefix(e.ID, uid+"/") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the recorder records nothing after the compaction")
		}
	}
}

var discard = slog.New(slog.DiscardHandler)

//nolint:paralleltest // it changes how the recorder writes
func TestRecordGoesOnAfterAWriteFailsOnce(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "store.db"), store.Options{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	put := func(name string) string {
		var uid string
		err := st.Tx(ctx, func(tx *store.Tx) error {
			obj := object.Object{APIVersion: "example.com/v1", Kind: "Thing", Metadata: object.Meta{Name: name, Namespace: object.DefaultNamespace}, Spec: map[string]any{}}
			rec, err := tx.Create(ctx, store.Record{Object: obj}, &store.Author{Principal: "user:budi", FieldManager: "test"})
			uid = rec.Object.Metadata.UID
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return uid
	}
	recorded := func(uid string) bool {
		got, _, err := st.EventsAfter(ctx, 0, events.SourceSystem, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got {
			if strings.HasPrefix(e.ID, uid+"/") {
				return true
			}
		}
		return false
	}
	events.FailWrites(t, 1, errors.New("database is locked"))
	first := put("first")
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		events.Record(rctx, st, time.Now, discard)
	}()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !recorded(first) {
		if time.Now().After(deadline) {
			t.Fatal("the change whose write failed is never recorded")
		}
		time.Sleep(20 * time.Millisecond)
	}
	next := put("next")
	for !recorded(next) {
		if time.Now().After(deadline) {
			t.Fatal("the recorder records nothing after a failed write")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRecordStopsWhenTheStoreCloses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "store.db"), store.Options{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		events.Record(ctx, st, time.Now, discard)
	}()
	time.Sleep(50 * time.Millisecond)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Record goes on after the store is closed")
	}
}

func TestAPluginThatStopsLogsItsHealthAndItsCondition(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "store.db"), store.Options{Workspace: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	obj := object.Object{
		APIVersion: "up1x.dev/v1alpha1", Kind: "Plugin", Metadata: object.Meta{Name: "exec", Namespace: object.DefaultNamespace}, Spec: map[string]any{},
		Status: map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "Stopped", "lastTransitionTime": "2026-12-15T00:00:00Z"}}},
	}
	err = st.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Create(ctx, store.Record{Object: obj}, &store.Author{Principal: "user:budi", FieldManager: "test"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		events.Record(rctx, st, time.Now, discard)
	}()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, _, err := st.EventsAfter(ctx, 0, events.SourceSystem, 100)
		if err != nil {
			t.Fatal(err)
		}
		types := map[string]bool{}
		for _, e := range got {
			var ev map[string]any
			if err := json.Unmarshal(e.JSON, &ev); err != nil {
				t.Fatal(err)
			}
			types[ev["type"].(string)] = true
		}
		if types[events.TypePluginHealth] && types[events.TypeObjectCondition] {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("events = %v, want plugin.health and object.condition", types)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A kernel may die before it recorded the last changes, and start again only
// after the change log had let go of them.
func TestTheChangesThatAKernelDidNotRecordOutliveTheirRetention(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	st, err := store.Open(ctx, filepath.Join(dir, "store.db"), store.Options{Workspace: dir, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	put := func(name string) string {
		var uid string
		if err := st.Tx(ctx, func(tx *store.Tx) error {
			obj := object.Object{APIVersion: "example.com/v1", Kind: "Thing", Metadata: object.Meta{Name: name, Namespace: object.DefaultNamespace}, Spec: map[string]any{}}
			rec, err := tx.Create(ctx, store.Record{Object: obj}, &store.Author{Principal: "user:budi", FieldManager: "test"})
			uid = rec.Object.Metadata.UID
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return uid
	}
	recorded := func(uid string) bool {
		got, _, err := st.EventsAfter(ctx, 0, events.SourceSystem, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got {
			if strings.HasPrefix(e.ID, uid+"/") {
				return true
			}
		}
		return false
	}
	// record runs the recorder until it recorded the change of uid.
	record := func(uid string) {
		t.Helper()
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			events.Record(rctx, st, clock, discard)
		}()
		defer func() {
			cancel()
			<-done
		}()
		for deadline := time.Now().Add(time.Minute); !recorded(uid); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the change was never recorded")
			}
		}
	}
	first := put("first")
	record(first)
	seen, err := st.SystemEventsThrough(ctx)
	if err != nil {
		t.Fatal(err)
	}
	last := put("last")
	mu.Lock()
	now = now.Add(store.ChangeAge + time.Hour)
	mu.Unlock()
	if err := st.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for ch, err := range st.Watch(wctx, seen) {
		if err != nil || ch.UID != last {
			t.Fatalf("change after the last one recorded = %+v, %v; want that of last", ch, err)
		}
		break
	}
	record(last)
	// Once it is recorded, it goes as any other.
	if err := st.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	for _, err := range st.Watch(ctx, "0") {
		if !errors.Is(err, store.ErrCompacted) {
			t.Errorf("a watch from the start = %v, want ErrCompacted", err)
		}
		break
	}
}
