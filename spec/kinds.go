package spec

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed kinds/*.schema.json
var kindSchemas embed.FS

// KindSchema returns the JSON Schema of the spec of kind, a kernel kind that
// manifests declare, such as Project or Secret.
func KindSchema(kind string) ([]byte, error) {
	b, err := kindSchemas.ReadFile("kinds/" + strings.ToLower(kind) + ".schema.json")
	if err != nil {
		return nil, fmt.Errorf("schema of kind %s: %w", kind, err)
	}
	return b, nil
}
