package main

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/up1x/up1x/sdk"
)

// writeSpecMarker is the member of a status that the program sends as a
// call of object/update instead of object/status: a controller that
// tries to write a spec.
const writeSpecMarker = "testplugin/writeSpec"

// reconcileLogMu keeps the lines of the reconcile log whole.
var reconcileLogMu sync.Mutex

// reconcile compares o with the tool, as spec.test of o says, and adds a
// line of JSON to the file log: {"name", "generation", "pid"} and what it
// did.
//
//	drift         a file: while it exists the object has drifted. The
//	              controller writes the condition Ready False with the
//	              reason Drift and asks for a Run of the action repair
//	              (by default run) with repairInputs on the object, on
//	              behalf of it, and notes {"run", "existing"} or {"code",
//	              "reason"} when the kernel refuses
//	writeSpec     a spec it sends as object/update, and notes the code
//	              of the refusal
//	fail          true: it writes the condition Ready False with the
//	              reason Failing, notes {"failed": true} and fails
//	keep          true: each status it writes also has the outputs that the
//	              object had when it was sent
//	writes        how often it writes the condition, one after the other
//	createOnly    true: it asks for the Run without a status before
//	repairOn      the name of the object of its kind to ask for the Run on
//	              instead, on behalf of this one
//	hold          a file: before all this it writes that file plus
//	              ".started" and waits until the file exists
//
// Otherwise it writes the condition Ready True.
func reconcile(ctx context.Context, log string, o sdk.Object) error {
	test, _ := o.Spec["test"].(map[string]any)
	note := map[string]any{"name": o.Name(), "generation": o.Metadata["generation"], "pid": os.Getpid()}
	ref := o.Ref()
	var err error
	if file, _ := test["hold"].(string); file != "" {
		if err := os.WriteFile(file+".started", nil, 0o600); err != nil {
			return err
		}
		if _, err := waitFor(ctx, file); err != nil {
			return err
		}
	}
	setStatus := func(st map[string]any) (err error) {
		if outputs := o.Status["outputs"]; test["keep"] == true && outputs != nil {
			st["outputs"] = outputs
		}
		writes := int64(1)
		if n, ok := test["writes"].(json.Number); ok {
			writes, _ = n.Int64()
		}
		for ; writes > 0 && err == nil; writes-- {
			_, err = server.SetStatus(ctx, ref, st)
		}
		return err
	}
	if test["fail"] == true {
		if _, err := server.SetStatus(ctx, ref, ready("False", "Failing")); err != nil {
			return err
		}
		note["failed"] = true
		if err := appendNote(log, note); err != nil {
			return err
		}
		return errors.New("the tool cannot be read")
	}
	if spec, ok := test["writeSpec"]; ok {
		_, err = server.SetStatus(ctx, ref, map[string]any{writeSpecMarker: spec})
	} else if file, _ := test["drift"].(string); file != "" && exists(file) {
		if test["createOnly"] != true {
			err = setStatus(ready("False", "Drift"))
		}
		if err == nil {
			err = repair(ctx, o, test, note)
		}
	} else {
		err = setStatus(ready("True", "InSync"))
	}
	if e, ok := errors.AsType[*sdk.Error](err); ok {
		note["code"], note["reason"] = json.Number(fmt.Sprint(e.Code)), e.Reason
	} else if err != nil {
		return err
	}
	return appendNote(log, note)
}

// repair asks for the Run that corrects the drift of o.
func repair(ctx context.Context, o sdk.Object, test, note map[string]any) error {
	action, _ := test["repair"].(string)
	if action == "" {
		action = "run"
	}
	inputs, _ := test["repairInputs"].(map[string]any)
	target := o.Ref()
	if name, ok := test["repairOn"].(string); ok {
		target.Name = name
	}
	got, err := server.CreateRun(ctx, sdk.NewRun{
		Target: target, Action: action, Inputs: inputs, OnBehalfOf: strings.ToLower(o.Kind) + "/" + o.Name(),
	})
	if err == nil {
		note["run"], note["existing"] = got.Run.Name(), got.Existing
	}
	return err
}

func ready(status, reason string) map[string]any {
	return map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": status, "reason": reason}}}
}

func exists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}

func appendNote(log string, note map[string]any) error {
	line, err := jsonv2.Marshal(note)
	if err != nil {
		return err
	}
	reconcileLogMu.Lock()
	defer reconcileLogMu.Unlock()
	f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the test names the file
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// writeSpecAs returns a writer to w that sends a call of object/status
// whose status holds writeSpecMarker as object/update. The SDK writes each
// message with one Write.
func writeSpecAs(w io.Writer) io.Writer { return specWriter{w} }

type specWriter struct{ w io.Writer }

func (s specWriter) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte(writeSpecMarker)) {
		return s.w.Write(p)
	}
	q := bytes.ReplaceAll(p, []byte(`"method":"object/status"`), []byte(`"method":"object/update"`))
	if _, err := s.w.Write(q); err != nil {
		return 0, err
	}
	return len(p), nil
}
