package spec

import (
	"bytes"
	_ "embed"
)

//go:embed config.schema.json
var configSchema []byte

// ConfigSchema returns the JSON Schema of config.yaml, the configuration
// that a user writes in their configuration folder.
func ConfigSchema() []byte {
	return bytes.Clone(configSchema)
}
