package cli

import "fmt"

// Message ids. Each message has an id, which a surface that translates
// keys on, and a default text in English.
const (
	msgDevMode          = "DevMode"
	msgAwaitingApproval = "AwaitingApproval"
	msgGoOnFrom         = "GoOnFrom"
	msgStartOver        = "StartOver"
	msgWholeLog         = "WholeLog"
	msgCreated          = "Created"
	msgUpdated          = "Updated"
	msgDeleted          = "Deleted"
	msgFailed           = "Failed"
	msgAwaiting         = "Awaiting"
	msgRunCancelled     = "RunCancelled"
	msgCancelRequested  = "CancelRequested"
	msgCancelFinally    = "CancelFinally"
	msgCancelWhich      = "CancelWhich"
	msgCancelStep       = "CancelStep"
	msgCancelNone       = "CancelNone"
	msgCancelEnded      = "CancelEnded"
	msgNeedsConfirm     = "NeedsConfirmation"
	msgAgentNoConfirm   = "AgentCannotConfirm"
	msgConfirmQuestion  = "ConfirmQuestion"
	msgApproveNothing   = "ApproveNothing"
	msgApproveUnnamed   = "ApproveUnnamed"
	msgApproveQuestion  = "ApproveQuestion"
	msgNeedsApproval    = "NeedsApproval"
	msgPruneStays       = "PruneStays"
	msgStepRejected     = "StepRejected"
	msgAskRejected      = "AskRejected"
	msgServiceQuestion  = "ServiceQuestion"
	msgServiceLater     = "ServiceLater"
	msgServiceFailed    = "ServiceFailed"
	msgServiceLeft      = "ServiceLeft"
	msgNeedsConfirmLock = "UpdateNeedsConfirmation"
	msgConfirmUpdate    = "ConfirmUpdateQuestion"
	msgLockUpdated      = "LockUpdated"
	msgPackageValid     = "PackageValid"
	msgPackageNoRelease = "PackageNeedsNoRelease"
	msgPackageWritten   = "PackageFileWritten"
	msgTrusted          = "Trusted"
	msgNotTrusted       = "NotTrusted"
	msgNotLoaded        = "NotLoaded"
	msgOnlyBuiltIn      = "OnlyBuiltIn"
	msgAgentsTrusted    = "AgentsTrusted"
	msgAgentsNotTrusted = "AgentsNotTrusted"
	msgStatusWaits      = "StatusWaits"
	msgStatusFailed     = "StatusFailed"
	msgStatusMoreFailed = "StatusMoreFailed"
	msgStatusNotReady   = "StatusNotReady"
	msgStatusRunning    = "StatusRunning"
	msgStatusNothing    = "StatusNothing"
	msgNoChanges        = "NoChanges"
	msgInOneObject      = "InOneObject"
	msgInObjects        = "InObjects"
	msgNoObject         = "NoObjectChanges"
	msgApplied          = "Applied"
	msgDryRun           = "DryRun"
	msgToCreate         = "ToCreate"
	msgToUpdate         = "ToUpdate"
	msgToDelete         = "ToDelete"
	msgNothingApplied   = "NothingApplied"
	msgNothingChanged   = "NothingChanged"
	msgMoreProblems     = "MoreProblems"
	msgNoErrors         = "NoErrors"
	msgError            = "Error"
	msgWarning          = "Warning"
	msgWouldRun         = "WouldRun"
	msgNotSet           = "NotSet"
	msgNotShown         = "NotShown"
	msgMeant            = "Meant"
	msgRunAmbiguous     = "RunAmbiguous"
	msgRunNeedsKind     = "RunNeedsKind"
	msgRunNothing       = "RunNothing"
	msgRunActions       = "RunActions"
	msgRunGiveInput     = "RunGiveInput"
	msgRunMissing       = "RunMissingInputs"
	msgLogsNone         = "LogsNone"
	msgStepNotShown     = "StepNotShown"
	msgStepsNotShown    = "StepsNotShown"
	msgNoStepsShown     = "NoStepsShown"
	msgLogsFile         = "LogsFile"
	msgLogsDocker       = "LogsDocker"
	msgPrunePostponed   = "PrunePostponed"
	msgOnlyInStore      = "OnlyInStore"
	msgSetByFiles       = "SetByFiles"
	msgPruneDenied      = "PruneDenied"
	msgPruneRejected    = "PruneRejected"
	msgDroppedLabels    = "DroppedLabels"
	msgSecretPrompt     = "SecretPrompt"
	msgSecretSet        = "SecretSet"
	msgSecretKeyFile    = "SecretKeyInFile"
	msgAwaitingInput    = "AwaitingInput"
	msgInputPrompt      = "InputPrompt"
	msgChoicePrompt     = "ChoicePrompt"
	msgSkipped          = "Skipped"
	msgSchemaWritten    = "SchemaWritten"
	msgSchemaOfPackage  = "SchemaOfPackage"
	msgStatusStopped    = "StatusStopped"
	msgAgentDeleteAll   = "AgentCannotDeleteAll"
	msgForgetsSecret    = "ForgetsSecret"
	msgUnpatches        = "Unpatches"
	msgRunsAction       = "RunsAction"
	msgDeletesParts     = "DeletesParts"
	msgNext             = "Next"
	msgInterrupted      = "Interrupted"
	msgInterruptedAll   = "InterruptedAll"
	msgAwaitingUnknown  = "AwaitingUnknown"
	msgAwaitingAnswer   = "AwaitingAnswer"
	msgWaitsFor         = "WaitsFor"
	msgWaitsForAnswer   = "WaitsForAnswer"
	msgUnknownReject    = "UnknownNotRejected"
	msgInitWritten      = "InitWritten"
	msgSpecCut          = "SpecCut"
	msgInputsCut        = "InputsCut"
	msgInitInside       = "InitInsideWorkspace"
	msgInitIncludes     = "InitIncludes"
	msgInitGroups       = "InitGroups"
	msgNeverTrusted     = "NeverTrusted"
	msgLockChanged      = "LockChanged"
	msgTrustPackages    = "TrustPackages"
	msgTrustQuestion    = "TrustQuestion"

	msgDeleteNeedsConfirm = "DeleteNeedsConfirmation"
	msgDeleteQuestion     = "DeleteQuestion"
	msgDeleteChanged      = "DeleteChanged"
	msgDeleteStopped      = "DeleteStopped"
	msgStillDeclared      = "StillDeclared"
	msgStarts             = "Starts"
	msgNoSuspend          = "NoSuspend"
	msgSuspendOfParent    = "SuspendOfParent"
	msgSuspendObserved    = "SuspendObserved"
	msgSuspendDeleted     = "SuspendDeleted"
	msgSuspendOfFiles     = "SuspendOfFiles"
	msgSuspendOfAPI       = "SuspendOfAPI"
	msgSuspendFailed      = "SuspendFailed"
	msgSuspendOverlay     = "SuspendOverlay"
	msgSuspendWaits       = "SuspendWaits"
	msgUnmatchedPolicies  = "UnmatchedPolicies"

	msgBackupWritten       = "BackupWritten"
	msgBackupFolders       = "BackupWithoutObjectFolders"
	msgBackupWithoutKey    = "BackupWithoutKey"
	msgPassphrasePrompt    = "PassphrasePrompt"
	msgPassphraseAgain     = "PassphraseAgain"
	msgRestoreNeedsConfirm = "RestoreNeedsConfirmation"
	msgRestoreQuestion     = "RestoreQuestion"
	msgRestored            = "Restored"
	msgRestoredWithoutKey  = "RestoredWithoutKey"
	msgRestoredFork        = "RestoredFork"
	msgRelinked            = "Relinked"
	msgForked              = "Forked"
	msgForkedNoScope       = "ForkedWithoutScope"
	msgOrphanStore         = "OrphanStore"
	msgOtherOrphanStore    = "OtherOrphanStore"
	msgRelinkStore         = "RelinkStore"
	msgRelinkOther         = "RelinkOtherStore"
	msgAgentCannotLink     = "AgentCannotLinkStore"
	msgNoWorkspaces        = "NoWorkspaces"
	msgAgentCannotRemove   = "AgentCannotRemoveWorkspace"
	msgNothingKept         = "NothingKept"
	msgRemovesWorkspace    = "RemovesWorkspace"
	msgRemovesNoStore      = "RemovesWorkspaceWithoutStore"
	msgRemoveUnnamed       = "RemovesStoreFoundByPath"
	msgRemoveBackup        = "RemovesSecrets"
	msgRemoveLeft          = "RemoveLeavesObjects"
	msgRemoveForced        = "RemoveForced"
	msgRemoveFolders       = "RemoveObjectFolders"
	msgRemovesFolders      = "RemovesObjectFolders"
	msgRemoveMissing       = "RemoveMissingStore"
	msgRemoveUnread        = "RemoveUnreadStore"
	msgRemovesUnread       = "RemovesUnreadStore"
	msgRemoveNeedsConfirm  = "RemoveNeedsConfirmation"
	msgRemoveQuestion      = "RemoveQuestion"
	msgRemoved             = "WorkspaceRemoved"
	msgRemovedFilesStay    = "WorkspaceFilesStay"
	msgRemovedKeyStays     = "WorkspaceKeyStays"
	msgRemovedKeyMayStay   = "WorkspaceKeyMayStay"
	msgRemovedAdopt        = "WorkspaceRemovedAdopt"
	msgAppliesOnServer     = "AppliesOnServer"
	msgServerGone          = "ServerGone"
	msgTokenPrompt         = "TokenPrompt"
	msgLoggedIn            = "LoggedIn"
	msgTokenMade           = "TokenMade"
	msgTokenRevoked        = "TokenRevoked"
)

var messages = map[string]string{ //nolint:gosec // texts of messages, not credentials
	msgDevMode:          "official plugin development mode is on (dev.officialSources: %s)",
	msgAwaitingApproval: "%s awaits approval; run: up1x approve %s",
	msgAwaitingAnswer:   "%s awaits an answer; run in a terminal: up1x approve %s",
	msgAwaitingUnknown:  "%s was cut off, so its outcome is not known%s; run in a terminal to say what became of it: up1x approve %s",
	msgWaitsFor:         "%s %s",
	msgWaitsForAnswer:   "%s waits for %s, which awaits an answer; run: up1x approve %s",
	msgNeedsApproval:    "%s needs your approval",
	msgInputsCut:        "part of them is left out here; they come from the inputs of the Run, which up1x get run/%s -o yaml shows, and from the spec, which up1x get %s --rendered does",
	msgSpecCut:          "part of it is left out here; up1x get %s --rendered shows all of it",
	msgInitWritten:      "wrote %s; %s, run next:\n  %[3]s apply\n  %[3]s run hello",
	msgInitInside:       "this folder was in the workspace of %s, which the commands run here no longer use",
	msgInitIncludes:     "wrote %s, which includes %s; %s, run next:\n  %s apply",
	msgInitGroups:       "the included files also hold objects of %s, whose Package does not come with up1x; add it to packages in up1x.yaml before you apply",
	msgUnknownReject:    "the outcome of %s is not known, which is not a question to reject; end the Run with up1x cancel %s, or answer with up1x approve",
	msgAwaitingInput:    "%s awaits an answer; run in a terminal: up1x approve %s",
	msgInputPrompt:      "%s: ",
	msgChoicePrompt:     "%s [%s]: ",
	msgSkipped:          "skipped: %s",
	msgStatusStopped:    "stopped",
	msgNext:             "next: %s",
	msgInterrupted:      "interrupted; %s goes on, and up1x cancel %s stops it",
	msgInterruptedAll:   "interrupted; %d Runs go on, and up1x status shows them",
	msgAgentDeleteAll:   "an agent cannot delete everything; ask the owner to run up1x delete --all in their own terminal",
	msgForgetsSecret:    "Forget the Secret and its values.",
	msgUnpatches:        "What it patches loses the patch.",
	msgRunsAction:       "Run its action %s.",
	msgDeletesParts:     "Delete the objects it is made of: %s.",

	msgDeleteNeedsConfirm: "nothing is deleted yet: run the command in a terminal to confirm it",
	msgDeleteQuestion:     "%s. Delete %s? [y/N] ",
	msgDeleteChanged:      "This changed since; look again:",
	msgDeleteStopped:      "A Run is not what the table said, so nothing more was approved. What is left now, whose Runs up1x status shows:",
	msgStillDeclared:      "still in the files, so the next up1x apply makes them again: %s",
	msgStarts:             "was stopped, starts again",
	msgNoSuspend:          "%s cannot be stopped or started: a %s has no field suspend",
	msgSuspendOfParent:    "%s is part of %s, which gives its spec, so it is not stopped or started by itself",
	msgSuspendObserved:    "%s is only read (annotation up1x.dev/ownership: observed), so it is not stopped or started",
	msgSuspendDeleted:     "%s is about to be deleted",
	msgSuspendOfFiles:     "%s: %s writes suspend, so change it there and run up1x apply",
	msgSuspendOfAPI:       "%s: suspend was written as %s; up1x apply takes it back when the files declare the object",
	msgSuspendFailed:      "%s does not render: %s",
	msgSuspendOverlay:     "%s is not %s, as an Overlay sets its suspend; change that",
	msgSuspendWaits:       "%s is not %s yet, as its spec does not render: %s",
	msgSchemaWritten:      "wrote %s; for completion in an editor with the YAML language server, start each document of %s with this line, and those of an included file with the path from its folder:\n%s",
	msgSchemaOfPackage:    "wrote %s; start each document of the Package file in %s with this line, and those of the files of its definitions with the path from their folder:\n%s",
	msgGoOnFrom:           "go on from %s:",
	msgStartOver:          "start over:",
	msgWholeLog:           "the whole log:",
	msgCreated:            "%d created",
	msgUpdated:            "%d updated",
	msgDeleted:            "%d deleted",
	msgFailed:             "%d failed",
	msgAwaiting:           "%d awaiting an answer",
	msgRunCancelled:       "%s cancelled",
	msgCancelRequested:    "cancel of %s requested",
	msgCancelFinally:      "cancel of %s requested; it ends once the step that runs stopped and its finally steps, if any, ran; to end it at once: up1x cancel %s",
	msgCancelWhich:        "%s has %d Runs that have not ended; give the id of the one to cancel: %s",
	msgCancelStep:         "%s runs only as a step of %s; to cancel that: up1x cancel %s",
	msgCancelNone:         "%s has no Run to cancel",
	msgCancelEnded:        "nothing to cancel: %s",
	msgNeedsConfirm:       "the workspace installs Packages that need a confirmation; run up1x apply in a terminal, or up1x trust, or let a rule under trust in config.yaml of your up1x folder allow it",
	msgAgentNoConfirm:     "an agent cannot confirm Packages; ask the owner to run up1x trust in their own terminal",
	msgNeverTrusted:       "you have not trusted the workspace %s on %s yet",
	msgLockChanged:        "the up1x.lock of the workspace %s on %s changed outside up1x since you trusted it",
	msgTrustPackages:      "its files install Packages, whose programs run on %s:",
	msgTrustQuestion:      "Trust it as it is now? [y/N] ",
	msgConfirmQuestion:    "Install these Packages? [y/N] ",
	msgNeedsConfirmLock:   "the new versions need a confirmation; run up1x lock update in a terminal",
	msgConfirmUpdate:      "Update up1x.lock and install this? [y/N] ",
	msgLockUpdated:        "up1x.lock is updated",
	msgApproveNothing:     "nothing awaits your answer",
	msgApproveUnnamed:     "name the Run or, with --apply, the apply; only up1x approve alone, in a terminal, asks about all that waits",
	msgApproveQuestion:    "Run it? [y = yes, n = reject, Enter = later] ",
	msgPruneStays:         "%s stays, though no file declares it any more; up1x apply --retry-prune asks again",
	msgStepRejected:       "without it %s may fail; up1x run retry %s then asks again",
	msgAskRejected:        "up1x run retry %s asks again",
	msgServiceQuestion:    "Keep the kernel running as a service of your user, so that %s goes on? [y/N] ",
	msgServiceLater:       "to do that later: up1x kernel install-service",
	msgServiceFailed:      "the kernel service could not be set up: %s; to try again: up1x kernel install-service; to remove what there is of it: up1x kernel install-service --uninstall",
	msgServiceLeft:        "no %s is active any more, and the kernel service of this workspace is still installed; if nothing else needs it, remove it with up1x kernel install-service --uninstall",
	msgPackageValid:       "Package %s %s is valid; with this release its content has the digest %s",
	msgPackageNoRelease:   "it has no plugin, so the tag of its version is all a release needs",
	msgPackageWritten:     "wrote %s",
	msgTrusted:            "the workspace %s is trusted",
	msgNotTrusted:         "the workspace %s is not trusted on this machine yet; review it and run up1x apply, which asks at a terminal whether you trust it, or up1x trust",
	msgNotLoaded:          "what is shown was stored before and may be old: %s",
	msgOnlyBuiltIn:        "until that is fixed, only the kinds that are part of up1x are known",
	msgAgentsTrusted:      "an agent at the command line counts as you in this workspace; up1x trust --agents=false stops that",
	msgAgentsNotTrusted:   "an agent at the command line no longer counts as you in this workspace",
	msgStatusWaits:        "waits for you",
	msgStatusFailed:       "failed last time",
	msgStatusMoreFailed:   "and %d more: up1x status -o json",
	msgStatusNotReady:     "not ready",
	msgStatusRunning:      "running",
	msgStatusNothing:      "nothing to show: no object of a Package, Run or Input that you may list",
	msgNoChanges:          "nothing to change",
	msgInOneObject:        " in 1 object",
	msgInObjects:          " in %d objects",
	msgNoObject:           "no object changes",
	msgApplied:            "applied",
	msgDryRun:             "dry run",
	msgToCreate:           "%d to create",
	msgToUpdate:           "%d to update",
	msgToDelete:           "%d to delete",
	msgNothingApplied:     "nothing was applied",
	msgNothingChanged:     "nothing was changed",
	msgMoreProblems:       "and %d more",
	msgNoErrors:           "no errors",
	msgError:              "error",
	msgWarning:            "warning",
	msgWouldRun:           "runs %s",
	msgNotSet:             "(not set)",
	msgNotShown:           "(not shown)",
	msgMeant:              "; did you mean %s?",
	msgRunAmbiguous:       "%q names more than one object: %s",
	msgRunNeedsKind:       "%q is not run by its name alone; write its kind too: %s",
	msgRunNothing:         "nothing to run is named %q",
	msgRunActions:         "; its actions: %s",
	msgRunGiveInput:       "; to give an input, run: %s",
	msgRunMissing:         "; run: %s",
	msgLogsNone:           "%s has no Run whose log is kept",
	msgStepNotShown:       "1 step is not shown; --all shows it",
	msgStepsNotShown:      "%d steps are not shown; --all shows them",
	msgNoStepsShown:       "steps are not shown; --all shows them",
	msgLogsFile:           "up1x logs shows the log of a Run; what the program of %s writes is in %s",
	msgLogsDocker:         "up1x logs shows the log of a Run; for what the program of %s writes, run: docker logs %s",
	msgPrunePostponed:     "prune postponed: %d objects",
	msgOnlyInStore:        "only in the store, as no file of the workspace declares it: %s; to keep it in a file, name that under include in up1x.yaml",
	msgSetByFiles:         "the files of the workspace set these fields, so change them there",
	msgPruneDenied:        "no file declares it any more, but the Policy %s denies its delete",
	msgPruneRejected:      "no file declares it any more, but its delete was rejected; up1x apply --retry-prune asks again",
	msgDroppedLabels:      "loses the labels: %s",
	msgUnmatchedPolicies:  "these Policies no longer apply to it: %s",
	msgSecretPrompt:       "Value of %s key %s: ",
	msgSecretSet:          "%s key %s set",
	msgBackupWritten:      "wrote the backup %s",
	msgBackupFolders:      "the backup does not have the files that actions keep in the store; copy these folders yourself: %s",
	msgBackupWithoutKey:   "the backup holds no key: the values of Secrets and sensitive blobs in it cannot be opened; back up with --with-key to keep them",
	msgPassphrasePrompt:   "Passphrase of the key: ",
	msgPassphraseAgain:    "The passphrase again: ",
	msgRestoreNeedsConfirm: "restoring moves the store here, with its fencing scope, so the store backed up must no longer be used; " +
		"run up1x store restore in a terminal to confirm, or restore with --fork for a store of its own",
	msgRestoreQuestion:    "The store backed up will no longer be used, and this workspace takes over what it manages. Restore? [y/N] ",
	msgRestored:           "restored %s with fencing scope %s: %d Runs became Stale, %d Unknown",
	msgRestoredWithoutKey: "the backup holds no key, so the values of Secrets did not come with it; write them again with up1x secret set",
	msgRestoredFork:       "the store has a fencing scope of its own; take over the resources of the store backed up with: up1x adopt --from-scope %s",
	msgRelinked:           "the workspace %s now uses the store %s",
	msgForked:             "the workspace %s has the new id %s and a new, empty store; apply to fill it, write the values of Secrets again, and take over the resources of the store it was copied from with: up1x adopt --from-scope %s",
	msgForkedNoScope:      "the workspace %s has the new id %s and a new, empty store; apply to fill it, write the values of Secrets again, and take over the resources of the store it was copied from with up1x adopt --from-scope and its fencing scope",
	msgOrphanStore:        "the store %s was last used by this workspace, at %s, before it lost its id",
	msgRelinkStore:        "run up1x store relink %s to use it again",
	msgOtherOrphanStore:   "the store %s was last used by the workspace %s, which no longer has its id",
	msgRelinkOther:        "run up1x store relink %s there to use it again, or remove the folder %s to forget it",
	msgAgentCannotLink:    "an agent cannot relink or fork the store of a workspace; ask its owner",
	msgAppliesOnServer:    "applying %s on the server %s (%s), as it is there",
	msgServerGone:         "lost the server %s (%s), trying for %s to reach it again; the Run goes on there",
	msgTokenPrompt:        "Token for %s at %s: ",
	msgLoggedIn:           "logged in to %s (%s) as %s",
	msgTokenMade:          "token %s for %s, until %s; it is shown this once",
	msgTokenRevoked:       "token %s is revoked, and the connections made with it have ended",
	msgAgentCannotRemove:  "an agent cannot remove a workspace; ask its owner to run up1x workspace remove in their own terminal",
	msgNothingKept:        "up1x keeps nothing of this workspace",
	msgRemovesWorkspace:   "workspace %s (%s): its store %s goes, with %d Runs and %d Secrets",
	msgRemovesNoStore:     "workspace %s: its store %s is missing already",
	msgRemoveUnnamed:      "the store was found by the path it was last used from; if you moved the workspace, run up1x status in its new folder first, or it loses its store",
	msgRemoveBackup:       "the values of its Secrets go too, and the key of the store in the keyring, which a store restored under another UP1X_HOME may still need; up1x store backup <file> --with-key keeps both",
	msgRemoveLeft:         "up1x made what these objects of %s stand for, and can no longer delete it without the store: %s; delete them first with up1x delete --all, or leave them behind with --force",
	msgRemoveForced:       "what up1x made for these stays, and up1x can no longer delete it: %s",
	msgRemoveFolders:      "actions keep files in the store of %s, such as a backup or the state of a tool, which would go with it: %s; copy what you still need, then go on with --force",
	msgRemovesFolders:     "the files that actions keep in the store go too: %s",
	msgRemoveMissing:      "the store %s of %s is missing, so up1x cannot tell what it made that is still there; put it back, or go on with --force",
	msgRemoveUnread:       "up1x cannot read the store of %s, and so cannot tell what it made that is still there: %v; go on with --force",
	msgRemovesUnread:      "workspace %s (%s): its store %s goes, with its Runs, logs and values of Secrets, which up1x cannot read: %v",
	msgRemoveNeedsConfirm: "run up1x workspace remove in a terminal to confirm; nothing was removed",
	msgRemoveQuestion:     "Remove it for good? [y/N] ",
	msgRemoved:            "removed the workspace %s from up1x",
	msgRemovedFilesStay:   "your own files in %s stay as they are",
	msgRemovedKeyStays:    "the key of the store stays in the keyring, as another store may use it too: %s",
	msgRemovedKeyMayStay:  "the store did not tell where its key is; if it was in the keyring, it stays there as the item %s",
	msgRemovedAdopt:       "what the store made stays; after the next up1x apply, take it over with: up1x adopt --from-scope %s",
	msgNoWorkspaces:       "no workspace has a store with a summary yet",
	msgSecretKeyFile:      "the key of the store is in the file %s, as the keyring of the system could not hold it; whoever reads that file can open the values of Secrets",
}

// msg returns the text of the message id with args.
func msg(id string, args ...any) string {
	return fmt.Sprintf(messages[id], args...)
}
