package spec

import (
	"bytes"
	_ "embed"
)

//go:embed config.schema.json
var configSchema []byte

// ConfigSchema returns the JSON Schema of config.yaml, the configuration
// that a user writes in their up1x folder.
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

//go:embed protocol/error-data.schema.json
var errorDataSchema []byte

// ErrorDataSchema returns the JSON Schema of the data of an error.
func ErrorDataSchema() []byte {
	return bytes.Clone(errorDataSchema)
}

//go:embed protocol/object-status.params.schema.json
var objectStatusSchema []byte

// ObjectStatusSchema returns the JSON Schema of the params of
// object/status.
func ObjectStatusSchema() []byte {
	return bytes.Clone(objectStatusSchema)
}

//go:embed diff.schema.json
var diffSchema []byte

// DiffSchema returns diff.schema.json, the JSON Schema of the diff that an
// apply returns.
func DiffSchema() []byte {
	return bytes.Clone(diffSchema)
}

//go:embed install.schema.json
var installSchema []byte

// InstallSchema returns install.schema.json, the JSON Schema of the table
// of what installing the Packages of a workspace brings.
func InstallSchema() []byte {
	return bytes.Clone(installSchema)
}

//go:embed output.schema.json
var outputSchema []byte

// OutputSchema returns output.schema.json, the JSON Schema of what a command
// prints with -o.
func OutputSchema() []byte {
	return bytes.Clone(outputSchema)
}
