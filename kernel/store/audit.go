package store

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/kinds"
)

// AuditAge is how long the audit log keeps an entry.
const AuditAge = 90 * 24 * time.Hour

// AuditEntry is one entry of the audit log: something that happened to a
// Run, or a value written to a Secret. Each entry of a Run names the Run
// and repeats who asked for it and what it does, so it can be read on its
// own.
type AuditEntry struct {
	// Seq numbers the entries of the store in the order they were added,
	// from 1; At is when. The store assigns both.
	Seq int64     `json:"seq"`
	At  time.Time `json:"at"`

	// Run is the name of the Run; it is empty for an entry that records a
	// value written to a Secret, a restore or a right, or the key of a
	// webhook that the kernel read.
	Run string `json:"run,omitzero"`

	// Principal is on whose behalf the Run runs, CreatedBy who made it, and
	// Surface through what it was asked for. For a value written to a
	// Secret, Principal wrote it through Surface.
	Principal string `json:"principal"`
	CreatedBy string `json:"createdBy,omitzero"`
	Surface   string `json:"surface"`
	// Traceparent is the W3C traceparent of the request that made the Run.
	Traceparent string `json:"traceparent,omitzero"`
	// Client is the MCP client that asked for the Run, as it names itself:
	// a claim, never an identity.
	Client string `json:"client,omitzero"`

	// Target and Action are what the Run does, and Traits the effective
	// traits of the action. Traits are recorded complete: a field left
	// empty is recorded as its most dangerous value, so a Run that does not
	// say it needs no root counts as one that does.
	Target AuditTarget  `json:"target"`
	Action string       `json:"action,omitzero"`
	Traits kinds.Traits `json:"traits,omitzero"`
	// CallerDir is the folder that the Run was asked for from, for a target that asks
	// for it.
	CallerDir string `json:"callerDir,omitzero"`

	// Phase is the phase the Run entered and Reason why, for an entry that
	// records a change of phase.
	Phase  string `json:"phase,omitzero"`
	Reason string `json:"reason,omitzero"`

	// Policies are the Policies that matched the Run, each with what it
	// decided, for an entry that records the evaluation of the Run.
	Policies []PolicyDecision `json:"policies,omitzero"`

	// Answer is an answer to an Input of the Run, for an entry that records
	// one.
	Answer *AuditAnswer `json:"answer,omitzero"`

	// SecretValue records a value written to the Secret that Target names,
	// without the value.
	SecretValue *AuditSecretValue `json:"secretValue,omitzero"`

	// SecretResolve records a value of a Secret that the plugin of the Run
	// asked for, granted or refused, with where the reference to it was
	// found. It never holds the value. Without a Run, the kernel itself read
	// it to verify the requests for the webhook of Target.
	SecretResolve *AuditSecretResolve `json:"secretResolve,omitzero"`

	// Restore records that the store was restored from a backup.
	Restore *AuditRestore `json:"restore,omitzero"`

	// Access records a right that an apply of the object that Target names
	// needed, where rights are judged: Principal applied it through Surface.
	Access *AuditAccess `json:"access,omitzero"`

	// Token records that a token of a server was made or revoked, by
	// Principal through Surface.
	Token *AuditToken `json:"token,omitzero"`

	// Trust records that Principal changed, through Surface, what they trust of
	// the workspace.
	Trust *AuditTrust `json:"trust,omitzero"`
}

// AuditTrust records one change of what the user trusts of the workspace.
type AuditTrust struct {
	// Agents is whether an agent at the command line is judged as the user in
	// the workspace, from then on.
	Agents *bool `json:"agents,omitzero"`
	// Rule is the name of the rule in the configuration of the user that let an
	// apply install what the user was not asked about.
	Rule string `json:"rule,omitzero"`
	// Permissions are those that the plugins of up1x got with another up1x, by
	// plugin.
	Permissions map[string][]string `json:"permissions,omitzero"`
}

// AuditAccess records a right that was judged, granted or refused.
type AuditAccess struct {
	Verb kinds.Verb `json:"verb"`
	// Object is the object the right is on. Its name is empty for a right on
	// every object of the kind, as the one that is meant is not known yet.
	Object AuditTarget `json:"object"`
	// Refused is true for a right that the principal does not have.
	Refused bool `json:"refused,omitzero"`
}

// AuditRestore records that the store was restored from a backup.
type AuditRestore struct {
	// From is the fencing scope of the store backed up, and Scope that of
	// the store restored: the same unless Fork.
	From  string `json:"from"`
	Scope string `json:"scope"`
	// Fork is false for a restore that keeps the fencing scope, which the
	// person who restored it confirmed: the store backed up is no longer
	// used.
	Fork bool `json:"fork,omitzero"`
}

// AuditTarget is the object a Run acts on.
type AuditTarget struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	// Namespace is the namespace of the object, when the entry names it.
	Namespace string `json:"namespace,omitzero"`
	Name      string `json:"name"`
}

// PolicyDecision is a Policy that matched a Run and what it decided.
type PolicyDecision struct {
	Policy   string         `json:"policy"`
	Decision kinds.Decision `json:"decision"`
}

// AuditAnswer records who answered an Input of a Run, and through what. It
// holds no value, since the value of an Input may be a secret.
type AuditAnswer struct {
	Input   string `json:"input"`
	By      string `json:"by"`
	Surface string `json:"surface"`
	// SelfApproved marks an answer by the principal of the Run itself.
	SelfApproved bool `json:"selfApproved,omitzero"`
}

// AuditSecretValue records that a value was written to a key of a
// Secret. It never holds the value.
type AuditSecretValue struct {
	Key string `json:"key"`
}

// AuditSecretResolve records a call of secret/resolve by the plugin of a
// Run: the reference it named, and the chain from the target of the Run to
// the field that holds it. It never holds the value.
type AuditSecretResolve struct {
	Secret string `json:"secret,omitzero"`
	Key    string `json:"key,omitzero"`
	// Privilege is where the password of the privilege of the Run came
	// from, for a call that asked for it: input, cache or secret, with
	// Secret and Key for a secret. It is empty for any other call.
	Privilege string `json:"privilege,omitzero"`
	// Via is the object that the target refers to and whose spec holds
	// the reference, and ViaField the field of the target that refers to
	// it. Both are empty when the target holds the reference itself. For a
	// step that passes one on, Via is the object or the Run that holds it, and
	// ViaField the input of the step.
	Via      *AuditTarget `json:"via,omitzero"`
	ViaField string       `json:"viaField,omitzero"`
	// Field is the JSON Pointer of the field that holds the reference, in
	// the spec of Via or else of the target. It is empty when no field
	// holds it.
	Field string `json:"field,omitzero"`
	// Source is the <kind>/<name> of the secret source that keeps the
	// value, and SourceRun the child Run that resolved it there, for a
	// Secret whose value the store does not keep.
	Source    string `json:"source,omitzero"`
	SourceRun string `json:"sourceRun,omitzero"`
	// Refused is the reason the value was not given, if it was not.
	Refused string `json:"refused,omitzero"`
}

// AuditFilter selects the entries that ExportAudit writes.
type AuditFilter struct {
	// Since selects only the entries added at that time or later, and Until
	// only those added before that time. Zero sets no bound.
	Since, Until time.Time
	// Run selects only the entries of the Run of that name.
	Run string
	// Privileged selects only the entries of Runs whose traits ask for
	// root.
	Privileged bool
	// After selects only the entries numbered after it.
	After int64
	// MaxBytes ends the export with the entry that takes it to that size.
	// Zero sets no limit.
	MaxBytes int
}

// AppendAudit adds e to the audit log and returns it as stored, with its
// number, time and complete traits. Entries cannot be changed afterwards;
// the store removes them only once they are older than AuditAge.
func (t *Tx) AppendAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	if e.SecretValue != nil {
		return t.appendSecretValueAudit(ctx, e)
	}
	if e.Restore != nil {
		return t.appendRestoreAudit(ctx, e)
	}
	if e.Access != nil {
		return t.appendAccessAudit(ctx, e)
	}
	if e.Token != nil {
		return t.appendTokenAudit(ctx, e)
	}
	if e.Trust != nil {
		return t.appendTrustAudit(ctx, e)
	}
	if e.Run == "" && e.SecretResolve != nil {
		return t.appendWebhookAudit(ctx, e)
	}
	if !ids.Valid(e.Run) {
		return AuditEntry{}, fmt.Errorf("append audit entry: run %q is not a Run name: %w", e.Run, ErrInvalid)
	}
	if e.Principal == "" || e.CreatedBy == "" || e.Surface == "" || e.Action == "" ||
		e.Target.APIVersion == "" || e.Target.Kind == "" || e.Target.Name == "" {
		return AuditEntry{}, fmt.Errorf(
			"append audit entry of run %s: principal, createdBy, surface, target and action are all needed: %w",
			e.Run, ErrInvalid)
	}
	e.Traits = e.Traits.Complete().Written()
	stored, err := t.insertAudit(ctx, e, e.Traits.Privilege == kinds.PrivilegeRoot)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("append audit entry of run %s: %w", e.Run, err)
	}
	return stored, nil
}

// appendSecretValueAudit adds e, the entry of a value written to a
// Secret, to the audit log. Such an entry is never privileged.
func (t *Tx) appendSecretValueAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	if e.Run != "" || e.Action != "" || e.Answer != nil || e.Policies != nil || e.Traits != (kinds.Traits{}) {
		return AuditEntry{}, fmt.Errorf("append audit entry of a secret value: only who wrote it, through what, and where are recorded: %w", ErrInvalid)
	}
	if e.Principal == "" || e.Surface == "" || e.SecretValue.Key == "" ||
		e.Target.APIVersion != kinds.APIVersion || e.Target.Kind != kinds.Secret || e.Target.Name == "" {
		return AuditEntry{}, fmt.Errorf("append audit entry of a secret value: principal, surface, Secret and key are all needed: %w", ErrInvalid)
	}
	e, err := t.insertAudit(ctx, e, false)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("append audit entry of a secret value: %w", err)
	}
	return e, nil
}

// appendRestoreAudit adds e, the entry of a restore of the store, to the
// audit log. Such an entry is never privileged.
func (t *Tx) appendRestoreAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	if e.Run != "" || e.Action != "" || e.Principal == "" || e.Surface == "" {
		return AuditEntry{}, fmt.Errorf("append audit entry of a restore: principal and surface are needed, and no Run: %w", ErrInvalid)
	}
	e, err := t.insertAudit(ctx, e, false)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("append audit entry of a restore: %w", err)
	}
	return e, nil
}

// appendAccessAudit adds e, the entry of a right that was judged, to the audit
// log. Such an entry is never privileged.
func (t *Tx) appendAccessAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	if e.Run != "" || e.Action != "" || e.Principal == "" || e.Surface == "" || e.Access.Verb == "" || e.Target.Kind == "" || e.Target.Name == "" {
		return AuditEntry{}, fmt.Errorf("append audit entry of a right: principal, surface, target and verb are all needed, and no Run: %w", ErrInvalid)
	}
	e, err := t.insertAudit(ctx, e, false)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("append audit entry of a right: %w", err)
	}
	return e, nil
}

// appendTokenAudit adds e, the entry of a token that was made or revoked, to the
// audit log. Such an entry is never privileged.
func (t *Tx) appendTokenAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	if e.Run != "" || e.Principal == "" || e.Surface == "" || e.Token.ID == "" || e.Token.Principal == "" {
		return AuditEntry{}, fmt.Errorf("append audit entry of a token: principal, surface and token are all needed, and no Run: %w", ErrInvalid)
	}
	e, err := t.insertAudit(ctx, e, false)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("append audit entry of a token: %w", err)
	}
	return e, nil
}

// appendTrustAudit adds e, the entry of a change of what the user trusts, to the
// audit log. Such an entry is never privileged.
func (t *Tx) appendTrustAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	if e.Run != "" || e.Principal == "" || e.Surface == "" {
		return AuditEntry{}, fmt.Errorf("append audit entry of a trust: principal and surface are needed, and no Run: %w", ErrInvalid)
	}
	e, err := t.insertAudit(ctx, e, false)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("append audit entry of a trust: %w", err)
	}
	return e, nil
}

// appendWebhookAudit adds e, the entry of the key of a webhook that the kernel
// read, to the audit log. Such an entry is never privileged.
func (t *Tx) appendWebhookAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	if e.Action != "" || e.Principal == "" || e.Surface == "" || e.SecretResolve.Secret == "" || e.Target.Kind == "" || e.Target.Name == "" {
		return AuditEntry{}, fmt.Errorf("append audit entry of the key of a webhook: principal, surface, target and Secret are all needed, and no Run: %w", ErrInvalid)
	}
	e, err := t.insertAudit(ctx, e, false)
	if err != nil {
		return AuditEntry{}, fmt.Errorf("append audit entry of the key of a webhook: %w", err)
	}
	return e, nil
}

// insertAudit numbers e, times it and adds it to the audit log.
func (t *Tx) insertAudit(ctx context.Context, e AuditEntry, privileged bool) (AuditEntry, error) {
	seq, err := t.next(ctx, counterAudit)
	if err != nil {
		return AuditEntry{}, err
	}
	e.Seq, e.At = seq, t.now.UTC()
	record, err := encodeJSON(e)
	if err != nil {
		return AuditEntry{}, err
	}
	if _, err := t.tx.ExecContext(ctx,
		`INSERT INTO audit (seq, at, privileged, record) VALUES (?, ?, ?, ?)`,
		seq, t.now.UnixNano(), privileged, record); err != nil {
		return AuditEntry{}, err
	}
	return e, nil
}

// auditQuery reads the entries that ExportAudit writes. The + keeps the index
// on at out, with which every page would sort all the entries left.
const auditQuery = `SELECT record FROM audit WHERE seq > ? AND +at >= ? AND +at < ?
	AND (? = '' OR json_extract(record, '$.run') = ?) AND (privileged OR NOT ?) ORDER BY seq`

// errAuditFull ends an export that reached its size.
var errAuditFull = errors.New("the export is full")

// ExportAudit writes the entries of the audit log that f selects to w as
// JSON Lines: one entry per line, oldest first, all from one point in time.
func (s *Store) ExportAudit(ctx context.Context, w io.Writer, f AuditFilter) error {
	until := int64(math.MaxInt64)
	if !f.Until.IsZero() {
		until = auditTime(f.Until)
	}
	bw := bufio.NewWriter(w)
	size := 0
	err := s.view(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, auditQuery,
			[]any{f.After, auditTime(f.Since), until, f.Run, f.Run, f.Privileged}, func(rows *sql.Rows) error {
				if f.MaxBytes > 0 && size >= f.MaxBytes {
					return errAuditFull
				}
				var record string
				if err := rows.Scan(&record); err != nil {
					return err
				}
				size += len(record)
				if _, err := bw.WriteString(record); err != nil {
					return err
				}
				return bw.WriteByte('\n')
			})
	})
	if err == nil || errors.Is(err, errAuditFull) {
		err = bw.Flush()
	}
	if err != nil {
		return fmt.Errorf("export audit log: %w", err)
	}
	return nil
}

// auditTime returns t as the audit log keeps times. A time that does not fit
// is before or after every entry.
func auditTime(t time.Time) int64 {
	switch y := t.UTC().Year(); {
	case y < 1678:
		return math.MinInt64
	case y > 2261:
		return math.MaxInt64
	}
	return t.UnixNano()
}
