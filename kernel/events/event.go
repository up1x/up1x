// Package events keeps the CloudEvents of the kernel: it checks the events
// plugins emit, masks what their schemas mark sensitive, and makes the
// system events out of the changes of the store.
package events

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/secret"
)

// SourceSystem is the source of the events the kernel makes.
const SourceSystem = "system"

// ExtensionRun is the extension attribute that names the Run an event was
// born from.
const ExtensionRun = "up1xrun"

// The types of the system events.
const (
	TypeRunPhase        = "dev.up1x.run.phase"
	TypeObjectChanged   = "dev.up1x.object.changed"
	TypeObjectCondition = "dev.up1x.object.condition"
	TypeInputRequested  = "dev.up1x.input.requested"
	TypePluginHealth    = "dev.up1x.plugin.health"
)

// SpecVersion is the version of CloudEvents the kernel speaks.
const SpecVersion = "1.0"

// ErrInvalid reports an event that is not a CloudEvent 1.0 in JSON.
var ErrInvalid = errors.New("not a valid CloudEvent")

// required are the attributes every CloudEvent carries.
var required = []string{"specversion", "id", "source", "type"}

// Check reports whether ev, decoded from JSON, is a CloudEvent 1.0 in the
// JSON format: its required attributes are strings that are not empty,
// the optional ones are as the specification says, every attribute name is
// of lowercase ASCII letters and digits, and it holds data or data_base64,
// not both.
func Check(ev map[string]any) error {
	for _, a := range required {
		if s, ok := ev[a].(string); !ok || s == "" {
			return fmt.Errorf("%w: %s is a string that is not empty", ErrInvalid, a)
		}
	}
	if ev["specversion"] != SpecVersion {
		return fmt.Errorf("%w: specversion is %s", ErrInvalid, SpecVersion)
	}
	for _, a := range []string{"subject", "dataschema", "datacontenttype"} {
		if v, ok := ev[a]; ok {
			if s, ok := v.(string); !ok || s == "" {
				return fmt.Errorf("%w: %s is a string that is not empty", ErrInvalid, a)
			}
		}
	}
	if v, ok := ev["time"]; ok {
		s, _ := v.(string)
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			return fmt.Errorf("%w: time is an RFC 3339 timestamp", ErrInvalid)
		}
	}
	_, hasData := ev["data"]
	_, hasBase64 := ev["data_base64"]
	if hasData && hasBase64 {
		return fmt.Errorf("%w: data and data_base64 exclude each other", ErrInvalid)
	}
	for name, v := range ev {
		if name == "data" || name == "data_base64" {
			continue
		}
		if !validName(name) {
			return fmt.Errorf("%w: attribute name %q is not lowercase letters and digits", ErrInvalid, name)
		}
		switch v.(type) {
		case string, bool, float64, int64, int, fmt.Stringer:
		default:
			// json.Number is a Stringer; objects, arrays and null are no
			// attribute values.
			return fmt.Errorf("%w: attribute %s is not a string, boolean or number", ErrInvalid, name)
		}
	}
	return nil
}

func validName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// MaskSensitive returns data with each value that the JSON Schema doc
// marks x-up1x-sensitive replaced by the mask.
func MaskSensitive(doc map[string]any, data any) (any, error) {
	if doc == nil || data == nil {
		return data, nil
	}
	// shortcut: the schema is compiled at each event; keep it compiled with the catalog when events come often.
	s, err := schema.Compile(doc)
	if err != nil {
		return nil, fmt.Errorf("compile event schema: %w", err)
	}
	return render.ReplaceSensitive(s.Root(), data, func(string, any) (any, error) { return secret.Marker, nil })
}

// SchemaFor returns the schema of the data of events of type typ that a
// kind owned by plugin declares, or nil.
func SchemaFor(cat *catalog.Catalog, plugin, typ string) map[string]any {
	for _, k := range cat.Kinds() {
		if k.Spec == nil || k.Spec.Owner.Plugin != plugin {
			continue
		}
		for _, e := range k.Spec.Events {
			if e.Type == typ && e.Schema != nil {
				return e.Schema
			}
		}
	}
	return nil
}

// Ref returns how run/create names the event with source and id:
// <source>/<id>.
func Ref(source, id string) string { return source + "/" + id }

// ParseRef splits ref, <source>/<id>, at its first slash: a source holds
// none.
func ParseRef(ref string) (source, id string, ok bool) {
	source, id, ok = strings.Cut(ref, "/")
	return source, id, ok && source != "" && id != ""
}
