package sdk

import (
	jsonv2 "encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/sdk/internal/rpc"
)

// The SDK writes the protocol types by hand. These tests keep them in step
// with the schemas of spec/protocol.

const protocolDir = "../spec/protocol"

var sdkPayloads = map[string]reflect.Type{
	"initialize.params":            reflect.TypeFor[initializeParams](),
	"initialize.result":            reflect.TypeFor[initializeResult](),
	"action-invoke.params":         reflect.TypeFor[invokeParams](),
	"action-invoke.result":         reflect.TypeFor[invokeResult](),
	"action-dryRun.params":         reflect.TypeFor[invokeParams](),
	"action-cancel.params":         reflect.TypeFor[cancelParams](),
	"empty":                        reflect.TypeFor[empty](),
	"run-log.params":               reflect.TypeFor[logParams](),
	"run-progress.params":          reflect.TypeFor[progressParams](),
	"object-status.params":         reflect.TypeFor[statusParams](),
	"object-status.result":         reflect.TypeFor[statusResult](),
	"object-get.params":            reflect.TypeFor[objectGetParams](),
	"object-get.result":            reflect.TypeFor[objectGetResult](),
	"secret-resolve.params":        reflect.TypeFor[secretResolveParams](),
	"input-request.params":         reflect.TypeFor[inputRequestParams](),
	"input-request.result":         reflect.TypeFor[inputRequestResult](),
	"secret-resolve.result":        reflect.TypeFor[secretResolveResult](),
	"secret-mask.params":           reflect.TypeFor[secretMaskParams](),
	"blob-get.params":              reflect.TypeFor[blobGetParams](),
	"blob-get.result":              reflect.TypeFor[blobGetResult](),
	"privilege-accepted.params":    reflect.TypeFor[privilegeAcceptedParams](),
	"action-privilegedArgv.params": reflect.TypeFor[privilegedArgvParams](),
	"action-privilegedArgv.result": reflect.TypeFor[privilegedArgvResult](),
	"run-create.params":            reflect.TypeFor[runCreateParams](),
	"run-create.result":            reflect.TypeFor[runCreateResult](),
	"event-emit.params":            reflect.TypeFor[eventEmitParams](),
	"event-watch.params":           reflect.TypeFor[EventWatch](),
	"event-watch.result":           reflect.TypeFor[Events](),
	"object-validate.params":       reflect.TypeFor[validateParams](),
	"object-validate.result":       reflect.TypeFor[validateResult](),
	"source-start.params":          reflect.TypeFor[sourceStartParams](),
	"source-start.result":          reflect.TypeFor[sourceStartResult](),
	"source-request.params":        reflect.TypeFor[sourceRequestParams](),
	"source-stop.params":           reflect.TypeFor[sourceStopParams](),
	"run-checkpoint.params":        reflect.TypeFor[checkpointParams](),
	"object-list.params":           reflect.TypeFor[objectListParams](),
	"object-list.result":           reflect.TypeFor[objectListResult](),
	"object-watch.params":          reflect.TypeFor[objectWatchParams](),
	"object-watch.result":          reflect.TypeFor[ObjectEvents](),
	"object-reconcile.params":      reflect.TypeFor[reconcileParams](),
	"error-data":                   reflect.TypeFor[rpc.ErrorData](),
}

type schemaDoc struct {
	Properties map[string]schemaDoc `json:"properties"`
	Required   []string             `json:"required"`
	Type       any                  `json:"type"`
}

func readSchema(t *testing.T, name string) schemaDoc {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(protocolDir, name+".schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d schemaDoc
	if err := jsonv2.Unmarshal(data, &d); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return d
}

// fields returns the JSON members of struct type typ and whether each may
// be left out.
func fields(typ reflect.Type) map[string]bool {
	out := map[string]bool{}
	for f := range typ.Fields() {
		tag := f.Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		out[name] = strings.Contains(opts, "omitzero") || strings.Contains(opts, "omitempty")
	}
	return out
}

// compareStruct checks that typ has exactly the members of d, that every
// required member is always written, and recurses into nested objects that
// have a struct type.
func compareStruct(t *testing.T, path string, d schemaDoc, typ reflect.Type) {
	t.Helper()
	got := fields(typ)
	for name := range d.Properties {
		if _, ok := got[name]; !ok {
			t.Errorf("%s: schema member %s missing from %v", path, name, typ)
		}
	}
	for name, omit := range got {
		if _, ok := d.Properties[name]; !ok {
			t.Errorf("%s: %v member %s missing from schema", path, typ, name)
		}
		if omit && slices.Contains(d.Required, name) {
			t.Errorf("%s: required member %s is omitted when zero in %v", path, name, typ)
		}
	}
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		sub, ok := d.Properties[name]
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if ok && sub.Properties != nil && ft.Kind() == reflect.Struct {
			compareStruct(t, path+"."+name, sub, ft)
		}
	}
}

func TestSDKTypesMatchTheProtocolSchemas(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(protocolDir, "*.schema.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no schemas: %v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".schema.json")
		typ, ok := sdkPayloads[name]
		if !ok {
			t.Errorf("schema %s has no SDK type", name)
			continue
		}
		compareStruct(t, name, readSchema(t, name), typ)
	}
}

func TestProtocolExamplesDecodeIntoSDKTypes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(protocolDir, "examples", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples: %v", err)
	}
	for _, file := range files {
		base := strings.TrimSuffix(filepath.Base(file), ".json")
		name := base
		if _, ok := sdkPayloads[name]; !ok {
			name = base[:strings.LastIndex(base, ".")]
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		dst := reflect.New(sdkPayloads[name])
		if err := rpc.Unmarshal(data, dst.Interface()); err != nil {
			t.Errorf("%s: %v", base, err)
			continue
		}
		back, err := jsonv2.Marshal(dst.Interface())
		if err != nil {
			t.Fatal(err)
		}
		var want, got any
		if err := rpc.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		if err := rpc.Unmarshal(back, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%s round trip:\nwant %v\ngot  %v", base, want, got)
		}
	}
}

// afterPackage returns what file holds after its package clause.
func afterPackage(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut("\n"+string(data), "\npackage ")
	if !ok {
		t.Fatalf("%s has no package clause", file)
	}
	_, rest, _ = strings.Cut(rest, "\n")
	return rest
}

func TestTheReadingOfScriptsIsThatOfTheKernel(t *testing.T) {
	if afterPackage(t, "shebang.go") != afterPackage(t, "../kernel/internal/shebang/read.go") {
		t.Error("shebang.go differs from kernel/internal/shebang/read.go past the package clause; copy it again")
	}
}

func TestTheCheckOfProgramsIsThatOfTheKernel(t *testing.T) {
	kernel := strings.NewReplacer(
		"\n\n\t\"github.com/up1x/up1x/kernel/internal/fileowner\"\n\t\"github.com/up1x/up1x/kernel/internal/shebang\"\n)", "\n)",
		"fileowner.UID(", "fileUID(",
		"shebang.Read(", "readShebang(",
		"shebang.MaxScripts", "maxScripts",
	).Replace(afterPackage(t, "../kernel/sudoers/program.go"))
	if afterPackage(t, "program.go") != kernel {
		t.Error("program.go differs from kernel/sudoers/program.go past the package clause, but for the names of the packages of the kernel; copy it again")
	}
}

func TestTheSystemEventsOfTheSDKAreThoseOfTheSpec(t *testing.T) {
	files, err := filepath.Glob("../spec/events/*.data.schema.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no event schemas: %v", err)
	}
	if got := len(SystemEvents()); got != len(files) {
		t.Errorf("SystemEvents has %d events, the spec %d", got, len(files))
	}
	for _, f := range files {
		want, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join("events", filepath.Base(f)))
		if err != nil || string(got) != string(want) {
			t.Errorf("events/%s differs from %s; copy it again", filepath.Base(f), f)
		}
	}
}
