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

//go:embed lock.schema.json
var lockSchema []byte

// LockSchema returns the JSON Schema of up1x.lock, the record of what a
// workspace has installed.
func LockSchema() []byte {
	return bytes.Clone(lockSchema)
}

//go:embed plan.schema.json
var planSchema []byte

// PlanSchema returns the JSON Schema of the plan of a dry run, which a
// plugin returns from action/dryRun.
func PlanSchema() []byte {
	return bytes.Clone(planSchema)
}
