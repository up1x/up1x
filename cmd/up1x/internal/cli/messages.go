package cli

import "fmt"

// Message ids. Each message has an id, which a surface that translates
// keys on, and a default text in English.
const (
	msgDevMode          = "DevMode"
	msgAwaitingApproval = "AwaitingApproval"
	msgRunEnded         = "RunEnded"
	msgNeedsConfirm     = "NeedsConfirmation"
	msgAgentNoConfirm   = "AgentCannotConfirm"
	msgConfirmQuestion  = "ConfirmQuestion"
	msgApproveQuestion  = "ApproveQuestion"
	msgNeedsConfirmLock = "UpdateNeedsConfirmation"
	msgConfirmUpdate    = "ConfirmUpdateQuestion"
	msgLockUpdated      = "LockUpdated"
	msgPackageValid     = "PackageValid"
	msgPackageNoRelease = "PackageNeedsNoRelease"
	msgPackageWritten   = "PackageFileWritten"
	msgTrusted          = "Trusted"
	msgNoChanges        = "NoChanges"
	msgPrunePostponed   = "PrunePostponed"
	msgSecretPrompt     = "SecretPrompt"
	msgSecretSet        = "SecretSet"
	msgSecretKeyFile    = "SecretKeyInFile"
	msgAwaitingInput    = "AwaitingInput"
	msgInputPrompt      = "InputPrompt"
	msgChoicePrompt     = "ChoicePrompt"
	msgAdoptSkipped     = "AdoptSkipped"
)

var messages = map[string]string{ //nolint:gosec // texts of messages, not credentials
	msgDevMode:          "warning: official plugin development mode is on (dev.officialSources: %s)",
	msgAwaitingApproval: "%s awaits approval; run: up1x approve %s",
	msgAwaitingInput:    "%s awaits an answer; run in a terminal: up1x approve %s",
	msgInputPrompt:      "%s: ",
	msgChoicePrompt:     "%s [%s]: ",
	msgAdoptSkipped:     "skipped: %s",
	msgRunEnded:         "%s %s",
	msgNeedsConfirm:     "the workspace installs Packages that need a confirmation; run up1x apply in a terminal, or up1x trust",
	msgAgentNoConfirm:   "an agent cannot confirm Packages; ask the owner to run up1x trust in their own terminal",
	msgConfirmQuestion:  "Install these Packages? [y/N] ",
	msgNeedsConfirmLock: "the new versions need a confirmation; run up1x lock update in a terminal",
	msgConfirmUpdate:    "Update up1x.lock and install this? [y/N] ",
	msgLockUpdated:      "up1x.lock is updated",
	msgApproveQuestion:  "Approve %s? [y/N] ",
	msgPackageValid:     "Package %s %s is valid; with this release its content has the digest %s",
	msgPackageNoRelease: "it has no plugin, so the tag of its version is all a release needs",
	msgPackageWritten:   "wrote %s",
	msgTrusted:          "the workspace %s is trusted",
	msgNoChanges:        "no changes",
	msgPrunePostponed:   "prune postponed: %d objects",
	msgSecretPrompt:     "Value of %s key %s: ",
	msgSecretSet:        "%s key %s set",
	msgSecretKeyFile:    "the key of the store is in the file %s, as the keyring of the system could not hold it; whoever reads that file can open the values of Secrets",
}

// msg returns the text of the message id with args.
func msg(id string, args ...any) string {
	return fmt.Sprintf(messages[id], args...)
}
