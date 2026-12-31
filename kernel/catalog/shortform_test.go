package catalog_test

import (
	"strings"
	"testing"
)

// shortBackup is a Definition in the short form, for stepFiles.
const shortBackup = shortHead + shortActions

const shortHead = `kind: Definition
metadata: { name: backups.kit.example.com }
spec:
  names: { kind: Backup, plural: backups, singular: backup }
  schema:
    required: [folder]
    properties:
      folder: { type: string }
      host: { type: string, x-up1x-ref: { kind: tool.example.com/Host } }
`

const shortActions = `  actions:
    - name: make
      steps:
        - { name: size, target: host/local, action: exec, with: { args: [ls, "${self.spec.folder}"], output: integer } }
        - { target: "${self.spec.host}", action: look }
      outputs: { size: "${steps.size.outputs.value}" }
`

func TestTheShortFormOfADefinitionGivesTheKindOfItsLongForm(t *testing.T) {
	t.Parallel()
	files := stepFiles("")
	files[backupFile] = shortBackup
	short := compiled(t, mustInstall(t, files), "Backup")
	files[backupFile] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: backups.kit.example.com }
spec:
  group: kit.example.com
  owner: { compose: true }
  defaultAction: make
  versions:
    - name: v1
      schema:
        spec:
          type: object
          required: [folder]
          properties:
            folder: { type: string }
            host: { type: string, x-up1x-ref: { kind: tool.example.com/Host } }
  names: { kind: Backup, plural: backups, singular: backup }
` + shortActions
	full := compiled(t, mustInstall(t, files), "Backup")
	// The lock file has this digest.
	if short.SchemaDigest != full.SchemaDigest {
		t.Errorf("digest of the schema = %s in the short form, %s in full", short.SchemaDigest, full.SchemaDigest)
	}
	if short.Spec.DefaultAction != "make" || short.APIVersion() != "kit.example.com/v1" || short.Composition().Actions["make"] == nil {
		t.Errorf("the kind is %+v, want that of the long form", short.Spec)
	}
}

func TestAMistakeInTheShortFormOfADefinitionIsRefusedWhereItIsWritten(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ old, wrong, at, msg string }{
		"type in the schema": {
			"folder: { type: string }", "folder: { type: strng }", "type: strng", `did you mean "string"?`,
		},
		"keyword of the schema": {
			"    required: [folder]\n", "    requird: [folder]\n", "requird: [folder]", "requird",
		},
		"kind that the schema refers to": {
			"tool.example.com/Host", "tool.example.com/Hots", "x-up1x-ref: { kind: tool.example.com/Hots }", "tool.example.com/Hots",
		},
		"name of an output in outputs": {
			`{ size: "${steps.size.outputs.value}" }`, `{ size: "${steps.size.outputs.vlue}" }`, `size: "${steps.size.outputs.vlue}"`, `did you mean "value"?`,
		},
		"field of the spec in a step": {
			`"${self.spec.folder}"`, `"${self.spec.foldr}"`, `"${self.spec.foldr}"`, `undefined field 'foldr'; did you mean "folder"?`,
		},
		"action of a step": {
			"action: look", "action: lok", "action: lok", `has no action "lok"; did you mean "look"?`,
		},
		"steps of a kind of a plugin": {
			"  schema:\n", "  owner: { data: true }\n  schema:\n", "steps:", "which only a kind with owner: { compose: true } has",
		},
		"no owner": {
			shortActions, "", "spec:", "has exactly one owner",
		},
		"group that the kernel has": {
			"backups.kit.example.com", "backups.up1x.dev", "name: backups.up1x.dev", "group up1x.dev belongs to the kernel",
		},
		"group that is not that of the name": {
			"  schema:\n", "  group: other.example.com\n  schema:\n", "name: backups.kit.example.com", `the name of a Definition is <plural>.<group>, here "backups.other.example.com"`,
		},
		"plural that is not that of the name": {
			"plural: backups", "plural: backup", "name: backups.kit.example.com", `here "backup.kit.example.com"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := stepFiles("")
			files[backupFile] = strings.Replace(shortBackup, tt.old, tt.wrong, 1)
			wantAt(t, install(t, files, nil).err, files, backupFile, tt.at, tt.msg)
		})
	}
}
