package plugin_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
)

const protocolDir = "../../spec/protocol"

// payloads maps each schema of spec/protocol to the Go type of its payload.
var payloads = map[string]func() any{
	"initialize.params":            func() any { return new(plugin.InitializeParams) },
	"initialize.result":            func() any { return new(plugin.InitializeResult) },
	"action-invoke.params":         func() any { return new(plugin.InvokeParams) },
	"action-invoke.result":         func() any { return new(plugin.InvokeResult) },
	"action-dryRun.params":         func() any { return new(plugin.InvokeParams) },
	"action-cancel.params":         func() any { return new(plugin.CancelParams) },
	"empty":                        func() any { return new(plugin.Empty) },
	"run-log.params":               func() any { return new(plugin.LogParams) },
	"run-progress.params":          func() any { return new(plugin.ProgressParams) },
	"object-status.params":         func() any { return new(plugin.StatusParams) },
	"object-status.result":         func() any { return new(plugin.StatusResult) },
	"object-get.params":            func() any { return new(plugin.ObjectGetParams) },
	"object-get.result":            func() any { return new(plugin.ObjectGetResult) },
	"secret-resolve.params":        func() any { return new(plugin.SecretResolveParams) },
	"secret-resolve.result":        func() any { return new(plugin.SecretResolveResult) },
	"secret-mask.params":           func() any { return new(plugin.SecretMaskParams) },
	"input-request.params":         func() any { return new(plugin.InputRequestParams) },
	"input-request.result":         func() any { return new(plugin.InputRequestResult) },
	"blob-get.params":              func() any { return new(plugin.BlobGetParams) },
	"blob-get.result":              func() any { return new(plugin.BlobGetResult) },
	"privilege-accepted.params":    func() any { return new(plugin.PrivilegeAcceptedParams) },
	"action-privilegedArgv.params": func() any { return new(plugin.PrivilegedArgvParams) },
	"action-privilegedArgv.result": func() any { return new(plugin.PrivilegedArgvResult) },
	"run-create.params":            func() any { return new(plugin.RunCreateParams) },
	"run-create.result":            func() any { return new(plugin.RunCreateResult) },
	"event-emit.params":            func() any { return new(plugin.EventEmitParams) },
	"event-watch.params":           func() any { return new(plugin.EventWatchParams) },
	"event-watch.result":           func() any { return new(plugin.EventWatchResult) },
	"object-validate.params":       func() any { return new(plugin.ValidateParams) },
	"object-validate.result":       func() any { return new(plugin.ValidateResult) },
	"source-start.params":          func() any { return new(plugin.SourceStartParams) },
	"source-start.result":          func() any { return new(plugin.SourceStartResult) },
	"source-request.params":        func() any { return new(plugin.SourceRequestParams) },
	"source-stop.params":           func() any { return new(plugin.SourceStopParams) },
	"run-checkpoint.params":        func() any { return new(plugin.CheckpointParams) },
	"object-list.params":           func() any { return new(plugin.ObjectListParams) },
	"object-list.result":           func() any { return new(plugin.ObjectListResult) },
	"object-watch.params":          func() any { return new(plugin.ObjectWatchParams) },
	"object-watch.result":          func() any { return new(plugin.ObjectWatchResult) },
	"object-reconcile.params":      func() any { return new(plugin.ReconcileParams) },
	"error-data":                   nil, // jsonrpc.ErrorData, checked by its package
}

func compile(t *testing.T, name string) *schema.Schema {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(protocolDir, name+".schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := value.Decode(data)
	if err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	s, err := schema.Compile(doc)
	if err != nil {
		t.Fatalf("compile %s: %v", name, err)
	}
	return s
}

func TestEverySchemaHasAGoTypeAndAnExample(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(protocolDir, "*.schema.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no schemas: %v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".schema.json")
		if _, ok := payloads[name]; !ok {
			t.Errorf("schema %s has no Go type", name)
		}
		ex, _ := filepath.Glob(filepath.Join(protocolDir, "examples", name+"*.json"))
		if len(ex) == 0 {
			t.Errorf("schema %s has no example", name)
		}
	}
	for name := range payloads {
		if _, err := os.Stat(filepath.Join(protocolDir, name+".schema.json")); err != nil {
			t.Errorf("Go type for missing schema %s", name)
		}
	}
}

func TestProtocolExamplesMatchTheirSchemaAndGoType(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(protocolDir, "examples", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples: %v", err)
	}
	for _, file := range files {
		base := strings.TrimSuffix(filepath.Base(file), ".json")
		name := base
		if _, ok := payloads[name]; !ok {
			name = base[:strings.LastIndex(base, ".")]
		}
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			v, err := value.Decode(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := compile(t, name).Validate(v); err != nil {
				t.Errorf("validate against %s: %v", name, err)
			}
			newType := payloads[name]
			if newType == nil {
				return
			}
			dst := newType()
			if err := value.Unmarshal(data, dst); err != nil {
				t.Fatalf("unmarshal into %T: %v", dst, err)
			}
			back, err := jcs.Marshal(dst)
			if err != nil {
				t.Fatal(err)
			}
			got, err := value.Decode(back)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(v, got); diff != "" {
				t.Errorf("%T round trip (-want +got):\n%s", dst, diff)
			}
		})
	}
}

func TestUnknownCapabilitiesAreAccepted(t *testing.T) {
	t.Parallel()
	var r plugin.InitializeResult
	data := `{"protocolVersion":"1","capabilities":{"future":{"x":1}},` +
		`"roles":{},"plugin":{"name":"p","version":"1.0.0"}}`
	if err := value.Unmarshal([]byte(data), &r); err != nil {
		t.Fatal(err)
	}
	if r.Capabilities["future"] == nil {
		t.Errorf("capabilities = %v", r.Capabilities)
	}
}
