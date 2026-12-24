package run

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

const (
	// HooksPath starts the path of every webhook of a server.
	HooksPath = "/hooks/"
	// MaxWebhookBody is how large the body of a request for a webhook may be.
	// Whatever is in it, it fits in one message to the plugin, in base64, and
	// in one back, as text with each character escaped.
	MaxWebhookBody = 2 << 20
	// DefaultWebhookTimeout is how long such a body may take to arrive, and
	// then the plugin to take it: senders wait no longer than that either.
	DefaultWebhookTimeout = 10 * time.Second

	// maxWebhooks is how many requests are read or answered at once, which
	// bounds the memory that anyone on the network can make the kernel use,
	// and maxPerPath how many of them for one webhook, which leaves the others
	// some.
	maxWebhooks = 64
	maxPerPath  = 16
	// maxDelivery is how long the name of a delivery in a header may be: the
	// idempotency key of a Run of a Trigger holds it, beside names and a UID.
	maxDelivery = 80
)

// The reasons with which the kernel writes the condition Ready=False of an
// object whose webhook takes no requests.
const (
	// ReasonWebhookRefused: the webhook is not one the kernel serves, or its
	// Secret cannot be read for it.
	ReasonWebhookRefused = "WebhookRefused"
	// ReasonWebhookPathTaken: another object has the path.
	ReasonWebhookPathTaken = "WebhookPathTaken"
)

var (
	// hookPath matches the path of a webhook: no segment starts with a dot.
	hookPath = regexp.MustCompile(`^[\w-][\w.-]*(/[\w-][\w.-]*)*$`)
	// hookHeader matches the name of a header.
	hookHeader = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// webhook is what an event source takes requests for.
type webhook struct {
	plugin.Webhook
	key        object.Key
	uid        string
	generation int64
	inst       *plugin.Instance
	// told is what the audit log says last of the key: the digest of its
	// value, or why it could not be read.
	told string
}

// webhooks are the webhooks of the event sources that run, by their path. Which
// object has a path is in the store: it stays with that object while its source
// does not run, also when the kernel starts again.
type webhooks struct {
	mu     sync.Mutex
	byPath map[string]*webhook
	// busy counts the requests that are read or answered by path, and all
	// under "".
	busy map[string]int
}

// open serves h, and no other webhook of its object.
func (ws *webhooks) open(h *webhook) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if old := ws.byPath[h.Path]; old != nil && old.uid == h.uid && old.generation == h.generation {
		h.told = old.told
	}
	maps.DeleteFunc(ws.byPath, func(_ string, old *webhook) bool { return old.uid == h.uid })
	ws.byPath[h.Path] = h
}

// close stops serving the webhook of the object with the UID uid.
func (ws *webhooks) close(uid string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	maps.DeleteFunc(ws.byPath, func(_ string, h *webhook) bool { return h.uid == uid })
}

func (ws *webhooks) get(path string) *webhook {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.byPath[path]
}

func (ws *webhooks) all() []*webhook {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return slices.Collect(maps.Values(ws.byPath))
}

// enter counts a request for path until leave is called, or reports false when
// too many are there.
func (ws *webhooks) enter(path string) (leave func(), ok bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.busy[""] >= maxWebhooks || ws.busy[path] >= maxPerPath {
		return nil, false
	}
	ws.busy[""]++
	ws.busy[path]++
	return func() {
		ws.mu.Lock()
		defer ws.mu.Unlock()
		ws.busy[""]--
		if ws.busy[path]--; ws.busy[path] == 0 {
			delete(ws.busy, path)
		}
	}, true
}

// tell notes that the audit log is to say outcome of the key of h, and reports
// whether it does not yet.
func (ws *webhooks) tell(h *webhook, outcome string) bool {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if h.told == outcome {
		return false
	}
	h.told = outcome
	return true
}

func isReady(cond any) bool {
	m, _ := cond.(map[string]any)
	return m["type"] == render.ConditionReady
}

// ofWebhook reports whether cond is the condition Ready as webhookReady writes
// it.
func ofWebhook(cond any) bool {
	m, _ := cond.(map[string]any)
	return isReady(cond) && (m["reason"] == ReasonWebhookRefused || m["reason"] == ReasonWebhookPathTaken)
}

// withoutReady returns conds without the condition Ready, and that one, unless
// the kernel wrote it.
func withoutReady(conds []any) (rest []any, ready map[string]any) {
	for _, c := range conds {
		if !isReady(c) {
			rest = append(rest, c)
		} else if !ofWebhook(c) {
			ready, _ = c.(map[string]any)
		}
	}
	return rest, ready
}

// freeWebhooks stops serving each object that is not wanted as a source any more,
// and frees its path, unless it is leaving: it keeps that until it is gone.
func (iv *Invoker) freeWebhooks(ctx context.Context, wanted map[object.Key]wantedObject, leaving map[string]wantedObject) error {
	held, err := iv.opts.Store.Webhooks(ctx)
	if err != nil {
		return err
	}
	uids := map[string]bool{}
	for _, w := range wanted {
		uids[w.obj.Metadata.UID] = true
	}
	for _, h := range iv.webhooks.all() {
		if !uids[h.uid] {
			iv.webhooks.close(h.uid)
		}
	}
	for _, uid := range held {
		if _, stays := leaving[uid]; !uids[uid] && !stays {
			if err := iv.releaseWebhook(ctx, uid); err != nil {
				return err
			}
		}
	}
	return nil
}

func (iv *Invoker) releaseWebhook(ctx context.Context, uid string) error {
	iv.webhooks.close(uid)
	return iv.opts.Store.Tx(ctx, func(tx *store.Tx) error { return tx.ReleaseWebhook(ctx, uid) })
}

// openWebhook serves hook, which the plugin gave for the source of w that ls
// started, or none when it is nil. An error says why the kernel does not, as the
// condition Ready of the object then does.
func (iv *Invoker) openWebhook(ctx context.Context, ls *liveSource, w wantedObject, hook *plugin.Webhook) error {
	key := w.obj.Key()
	refuse := func(reason string, why error) error {
		return errors.Join(why, iv.releaseWebhook(ctx, ls.uid), iv.webhookReady(ctx, key, ls.uid, reason, why))
	}
	if hook == nil {
		return refuse("", nil)
	}
	if err := checkWebhook(ls.inst, hook); err != nil {
		return refuse(ReasonWebhookRefused, err)
	}
	var mine bool
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) (err error) {
		mine, err = tx.ClaimWebhook(ctx, hook.Path, ls.uid)
		return err
	})
	if err != nil {
		return err
	}
	if !mine {
		return refuse(ReasonWebhookPathTaken, fmt.Errorf("another object has the webhook %s%s already", HooksPath, hook.Path))
	}
	iv.webhooks.open(&webhook{Webhook: *hook, key: key, uid: ls.uid, generation: ls.generation, inst: ls.inst})
	return nil
}

// checkWebhooks brings the condition Ready of each object with a webhook up to
// date with whether its requests can be verified now.
func (iv *Invoker) checkWebhooks(ctx context.Context) error {
	var errs []error
	for _, h := range iv.webhooks.all() {
		_, refused, err := iv.webhookKey(ctx, h)
		if err != nil || (refused != nil && refused.Reason() == reasonStale) {
			// The source of an object that changed is about to start again.
			errs = append(errs, err)
			continue
		}
		var why error
		if refused != nil {
			why = refused
		}
		errs = append(errs, iv.webhookReady(ctx, h.key, h.uid, ReasonWebhookRefused, why))
	}
	return errors.Join(errs...)
}

// checkWebhook says why the kernel serves no webhook such as h.
func checkWebhook(inst *plugin.Instance, h *plugin.Webhook) error {
	switch v := h.Verify; {
	case !inst.Has(plugin.CapabilityWebhook):
		return errors.New("a webhook needs up1x serve, and a plugin that announces the capability webhook")
	case len(h.Path) > 200 || !hookPath.MatchString(h.Path):
		return errors.New("the path of a webhook is up to 200 letters, digits, _, -, . and /, with no part that is empty or starts with a dot")
	case (v != nil) == h.Insecure:
		return errors.New("a webhook has either verify, which says how its requests are signed, or insecure: true")
	case v != nil && (v.Secret.Secret == "" || v.Secret.Key == ""):
		return errors.New("verify of a webhook names the Secret with the key that its requests are signed with, as {secret, key}")
	case v != nil && (!hookHeader.MatchString(v.Header) || (v.Encoding != "hex" && v.Encoding != "base64")):
		return errors.New("verify of a webhook names the header with the signature, and its encoding, hex or base64")
	case h.IDHeader != "" && !hookHeader.MatchString(h.IDHeader):
		return errors.New("idHeader of a webhook is the name of a header")
	}
	return nil
}

// webhookReady writes the condition Ready=False with reason and why to the
// object of key with the UID uid, or with why nil gives it back the one that its
// plugin wrote. It writes nothing when the object says so already.
func (iv *Invoker) webhookReady(ctx context.Context, key object.Key, uid, reason string, why error) error {
	change := func(from Getter) (store.Record, bool, error) {
		rec, err := from.Get(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			return rec, false, nil
		}
		// What an object waits for is what its condition says.
		if err != nil || rec.Object.Metadata.UID != uid || render.Waits(rec) {
			return rec, false, err
		}
		conds, _ := rec.Object.Status["conditions"].([]any)
		i := slices.IndexFunc(conds, ofWebhook)
		// A rendering that failed wrote over the condition of the kernel, and the
		// next took its own away, so nothing says that one is kept. One that the
		// plugin wrote since is there instead.
		lost := rec.HeldReady != nil && !slices.ContainsFunc(conds, isReady)
		if why == nil && i < 0 && !lost {
			return rec, false, nil
		}
		if i >= 0 {
			if m, _ := conds[i].(map[string]any); why != nil && m["reason"] == reason && m["message"] == why.Error() {
				return rec, false, nil
			}
		} else if !lost {
			_, rec.HeldReady = withoutReady(conds)
		}
		if why != nil {
			rec.Object.Status = object.SetCondition(rec.Object.Status, object.Condition{
				Type: render.ConditionReady, Status: object.ConditionFalse, Reason: reason, Message: why.Error(),
			}, iv.opts.Now())
			return rec, true, nil
		}
		conds, _ = withoutReady(conds)
		if rec.HeldReady != nil {
			conds = append(conds, rec.HeldReady)
			rec.HeldReady = nil
		}
		rec.Object.Status = maps.Clone(rec.Object.Status)
		if rec.Object.Status["conditions"] = conds; len(conds) == 0 {
			delete(rec.Object.Status, "conditions")
		}
		return rec, true, nil
	}
	if _, needed, err := change(iv.opts.Store); err != nil || !needed {
		return err
	}
	return iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		rec, needed, err := change(tx)
		if err != nil || !needed {
			return err
		}
		_, err = tx.Update(ctx, rec, nil)
		return err
	})
}

// reasonStale refuses the key of a webhook whose object changed since its source
// started.
const reasonStale = "Stale"

// webhookKey returns the value with which the requests for h are signed, none
// for one that takes any. It is refused when the object is no longer as h was
// opened for, does not refer to the Secret itself, or was not granted it, and
// when the store has no value for it. The audit log says that the value was
// read, or why not, whenever that is another than before.
func (iv *Invoker) webhookKey(ctx context.Context, h *webhook) (secret.Value, *jsonrpc.Error, error) {
	var none, val secret.Value
	cat := iv.catalog.Load()
	if cat == nil {
		return none, nil, ErrWorkspaceNotLoaded
	}
	// Anyone on the network makes the kernel do this: it only reads, and keeps
	// no writer waiting, unless there is news for the audit log.
	rec, err := iv.opts.Store.Get(ctx, h.key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return none, nil, fmt.Errorf("read the key of a webhook: %w", err)
	}
	_, deleting := rec.Object.Status[StatusDeletionRequested]
	if err != nil || deleting || rec.Object.Metadata.UID != h.uid || rec.Object.Metadata.Generation != h.generation {
		return none, jsonrpc.NewError(jsonrpc.CodeStale, reasonStale, "the object of the webhook changed"), nil
	}
	if h.Verify == nil {
		return none, nil, nil
	}
	k, err := cat.ForObject(h.key.APIVersion, h.key.Kind)
	if err != nil {
		return none, nil, err
	}
	entry := &store.AuditSecretResolve{Secret: h.Verify.Secret.Secret, Key: h.Verify.Secret.Key}
	m := refMatcher{name: entry.Secret, key: entry.Key}
	field, ok := m.match(k, rec.Effective, h.uid)
	entry.Field = field
	var refused *jsonrpc.Error
	if !ok {
		refused = m.refusal(target{rec: rec, kind: k})
	} else {
		holder, err := TopParent(ctx, iv.opts.Store, rec)
		if err == nil {
			refused, err = iv.notGranted(ctx, iv.opts.Store, rec, holder, nil, entry.Secret)
		}
		if err != nil {
			return none, nil, fmt.Errorf("read the key of a webhook: %w", err)
		}
	}
	if refused == nil {
		var se *secret.SourceError
		if val, se, refused = iv.readSecret(ctx, entry.Secret, entry.Key); se != nil {
			entry.Source = se.Source
			refused = jsonrpc.NewError(jsonrpc.CodeInvalidInput, "SecretFromSource",
				fmt.Sprintf("the value of Secret %s is kept by %s, which only a Run reads; a webhook needs a Secret whose value the store keeps", entry.Secret, se.Source))
		} else if refused == nil && val.Len() == 0 {
			refused = jsonrpc.NewError(jsonrpc.CodeNotFound, ReasonSecretValueNotSet, "the value of Secret "+entry.Secret+" is empty")
		}
	}
	if err := ctx.Err(); err != nil {
		// That says nothing of the Secret.
		return none, nil, err
	}
	sum := sha256.Sum256(val.Bytes())
	outcome := string(sum[:])
	if refused != nil {
		entry.Refused, outcome = refused.Reason(), refused.Reason()
	}
	if iv.webhooks.tell(h, outcome) {
		if err := iv.auditWebhook(ctx, h, entry); err != nil {
			// A value whose use cannot be recorded is not used.
			iv.webhooks.tell(h, "")
			return none, nil, err
		}
	}
	if refused != nil {
		return none, refused, nil
	}
	return val, nil, nil
}

// auditWebhook adds e to the audit log, in the name of who applied the object of
// h last.
func (iv *Invoker) auditWebhook(ctx context.Context, h *webhook, e *store.AuditSecretResolve) error {
	err := iv.opts.Store.Tx(ctx, func(tx *store.Tx) error {
		by := principal.Kernel
		if p, _, ok, err := LastApplier(ctx, tx, h.key); err != nil {
			return err
		} else if ok {
			by = p.String()
		}
		_, err := tx.AppendAudit(ctx, store.AuditEntry{
			Principal: by, CreatedBy: principal.Kernel, Surface: string(principal.Event), SecretResolve: e,
			Target: store.AuditTarget{APIVersion: h.key.APIVersion, Kind: h.key.Kind, Namespace: h.key.Namespace, Name: h.key.Name},
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("record the key of a webhook: %w", err)
	}
	return nil
}

// ServeWebhook answers a request for a path below HooksPath, which anyone on
// the network may send, until ctx ends. The answer is a status and no more, and
// nothing is logged: who sends it learns nothing of the object, its Secret or
// what failed.
func (iv *Invoker) ServeWebhook(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	code := iv.takeWebhook(ctx, w, r)
	if code == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", http.MethodPost)
	}
	http.Error(w, http.StatusText(code), code)
}

// takeWebhook gives the request r to the source whose webhook it is for, once it
// is verified, and returns the status to answer with.
func (iv *Invoker) takeWebhook(ctx context.Context, w http.ResponseWriter, r *http.Request) int {
	// This bounds what is left of the body after an early answer too.
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(iv.opts.WebhookTimeout)); err != nil {
		return http.StatusServiceUnavailable
	}
	if r.Method != http.MethodPost {
		return http.StatusMethodNotAllowed
	}
	path := strings.TrimPrefix(r.URL.Path, HooksPath)
	h := iv.webhooks.get(path)
	if h == nil {
		leave, ok := iv.webhooks.enter(path)
		if !ok {
			return http.StatusServiceUnavailable
		}
		defer leave()
		// A source that does not run yet takes the request later.
		if held, err := iv.opts.Store.HasWebhook(r.Context(), path); err != nil || held {
			return http.StatusServiceUnavailable
		}
		return http.StatusNotFound
	}
	var signature []byte
	if h.Verify != nil {
		var ok bool
		if signature, ok = signatureOf(h.Verify, r.Header); !ok {
			return http.StatusUnauthorized
		}
	}
	if r.ContentLength > MaxWebhookBody {
		return http.StatusRequestEntityTooLarge
	}
	leave, ok := iv.webhooks.enter(path)
	if !ok {
		return http.StatusServiceUnavailable
	}
	defer leave()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxWebhookBody))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		return http.StatusRequestEntityTooLarge
	}
	if err != nil {
		return http.StatusRequestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, iv.opts.WebhookTimeout)
	defer cancel()
	key, refused, err := iv.webhookKey(ctx, h)
	if err != nil || refused != nil {
		return http.StatusServiceUnavailable
	}
	if h.Verify != nil {
		mac := hmac.New(sha256.New, key.Bytes())
		mac.Write(body)
		if !hmac.Equal(mac.Sum(nil), signature) {
			return http.StatusUnauthorized
		}
	}
	p := plugin.SourceRequestParams{
		Object: plugin.ObjectRef{APIVersion: h.key.APIVersion, Kind: h.key.Kind, Namespace: h.key.Namespace, Name: h.key.Name},
		ID:     deliveryOf(h.IDHeader, r.Header, body), Body: body,
	}
	if err := h.inst.Call(ctx, plugin.MethodSourceRequest, p, nil); err != nil {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}

// signatureOf returns the signature in head as v says, and false without
// exactly one that can be read.
func signatureOf(v *plugin.WebhookVerify, head http.Header) ([]byte, bool) {
	values := head.Values(v.Header)
	if len(values) != 1 {
		return nil, false
	}
	text, ok := strings.CutPrefix(values[0], v.Prefix)
	if !ok {
		return nil, false
	}
	decode := hex.DecodeString
	if v.Encoding == "base64" {
		decode = base64.StdEncoding.DecodeString
	}
	sum, err := decode(text)
	return sum, err == nil && len(sum) == sha256.Size
}

// deliveryOf returns what names the delivery of body: the header named name when
// head has one that can, and else the digest of body.
func deliveryOf(name string, head http.Header, body []byte) string {
	if values := head.Values(name); name != "" && len(values) == 1 && values[0] != "" && len(values[0]) <= maxDelivery &&
		!strings.ContainsFunc(values[0], func(r rune) bool { return r <= ' ' || r > '~' }) {
		return values[0]
	}
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}
