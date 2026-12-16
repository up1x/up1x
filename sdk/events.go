package sdk

import (
	"embed"
	jsonv2 "encoding/json/v2"
	"strings"
)

// systemEvents holds the JSON Schemas of the data of the events of the
// kernel, as the protocol writes them.
//
//go:embed events/*.data.schema.json
var systemEvents embed.FS

// SystemEvents returns the events the kernel emits with the source system,
// each with the JSON Schema of its data, sorted by type.
func SystemEvents() []EventType {
	entries, err := systemEvents.ReadDir("events")
	if err != nil {
		panic(err) // the files are embedded
	}
	out := make([]EventType, 0, len(entries))
	for _, e := range entries {
		data, err := systemEvents.ReadFile("events/" + e.Name())
		if err != nil {
			panic(err)
		}
		var schema map[string]any
		if err := jsonv2.Unmarshal(data, &schema); err != nil {
			panic(err)
		}
		out = append(out, EventType{Type: "dev.up1x." + strings.TrimSuffix(e.Name(), ".data.schema.json"), Schema: schema})
	}
	return out
}
