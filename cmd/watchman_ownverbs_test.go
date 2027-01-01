package cmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/watchman"
)

// ownerChecks refuse a command under an agent; the rest are helpers of theirs
// that pass the refusal on to the command that calls them.
var ownerChecks = []string{
	"refuseUnderAgent", "requireOwner", "refuseBrowserUnderAgent",
	"automationsAutoOn", "carryOverWorkflowChecks", "checkInboxFolderWrite", "coachRefuseUnderAgent", "flipBrowser", "installService", "recoveryWorkspace",
	"refuseOwnerOnlyAutomationVerb", "resumeStoppedBuiltins", "resumeStoppedBuiltinsIfDB", "runDBEncryptRestore", "runHubSetEnabled", "runWorkbenchWakes", "setTrackEnabled", "startFresh",
	"watchmanAcceptUnprotected", "watchmanArm", "watchmanDisarm", "watchmanGoalSet", "watchmanInstruct",
}

// ownersCommandLines names, for each function of this package that calls one
// of ownerChecks, the commands it runs, in the form that is refused. A
// function literal in a file's init or a variable stands under the file.
var ownersCommandLines = map[string][]string{
	"runActionsApply": {"actions apply 5"}, "runActionsApprove": {"actions approve 5"}, "runActionsDismiss": {"actions dismiss 5"}, "runActionsPropose": {"actions propose --tool x"},
	"runActionsReject": {"actions reject 5"}, "runActionsSettleDraft": {"actions settle-draft 5"}, "runActionsTrust": {"actions trust x execute"},
	"runAILocalPull": {"ai local pull x"}, "runAILocalSet": {"ai local set --enabled=false"}, "runAIQuery": {"ai query --compose watchman_goal"},
	"runAOHAccept": {"aoh accept --code x"}, "runAOHLink": {"aoh link"}, "runAOHUnlink": {"aoh unlink"},
	"runAutomationsAuto": {"automations auto 5 x on --hash h"}, "runAutomationsConfirm": {"automations confirm 5 --hash h"}, "runAutomationsDelete": {"automations delete 5"}, "runAutomationsEnable": {"automations enable 5"},
	"runAutomationsPreview": {"automations preview --stdin"}, "runAutomationsReply": {"automations reply --output 5 --action 1"}, "runAutomationsReset": {"automations reset x"},
	"runAutomationsPush": {"automations push", "automations push --retry-now --json", "automations push --path a.md", "automations push --notified a.md --generation 5"},
	"runAutomationsPushResolve": {"automations push-resolve a.md --keep mine --main-blob x --generation 5", "automations push-resolve a.md --keep main --main-blob x --generation 5",
		"automations push-resolve a.md --restore"},
	"runAutomationsSave":         {"automations save --path a.md --file f --confirm-hash h", "automations save --path builtin:x --file f"},
	"runAutomationsSessionEnded": {"automations session-ended --step 5"}, "runAutomationsSessionLaunched": {"automations session-launched --step 5"}, "runAutomationsUpgradeBuiltins": {"automations upgrade-builtins"},
	"runBrowserEnable": {"browser enable --workbench 1"}, "runBrowserDisable": {"browser disable --chats"},
	"coach.go":     {"coach accept 5", "coach decline 5", "coach rollback 5", "coach run", "coach sync-prs"},
	"runDBEncrypt": {"db encrypt --restore-plaintext"}, "runDBKeyRecoveryCreate": {"db key recovery create"}, "runDBKeyRecoveryForget": {"db key recovery forget"}, "runDBKeyRecoveryUnlock": {"db key recovery unlock"},
	"runDBPlaintextCopies": {"db plaintext-copies --delete x"}, "runDBShell": {"db shell --write"}, "runDBStartFresh": {"db start-fresh"},
	"runFeaturesEnable": {"features enable x"},
	"runHubAdopt":       {"hub adopt"}, "runHubAllow": {"hub allow 5 permissions"}, "runHubDesktopHeartbeat": {"hub desktop heartbeat"}, "runHubKeychainProbe": {"hub keychain-probe"}, "runHubName": {"hub name x"}, "runHubPair": {"hub pair"},
	"runHubRecordingClaim": {"hub recording claim --upload x"}, "runHubRecordingDiscard": {"hub recording discard --upload x"}, "runHubRecordingFinish": {"hub recording finish --upload x"},
	"runHubRecordingList": {"hub recording list"}, "runHubRecordingProgress": {"hub recording progress --upload x"}, "runHubRecordings": {"hub recordings"},
	"hub_link.go": {"hub enable", "hub disable"}, "runHubUnlink": {"hub unlink 5"},
	"runInboxFoldersCreate": {"inbox folders create --title x"}, "runInboxFoldersDelete": {"inbox folders delete 5"}, "runInboxFoldersMove": {"inbox folders move 5"}, "runInboxFoldersRoute": {"inbox folders route x"}, "runInboxFoldersUpdate": {"inbox folders update 5"},
	"runInboxSetupDraft": {"inbox setup draft --json"},
	"runServiceInstall":  {"service install"}, "runServiceUninstall": {"service uninstall"},
	"tracks.go": {"tracks enable 5", "tracks enable 5"}, "runTracksInstruction": {"tracks instruction 5 --text x"}, "runTracksStart": {"tracks start 5"},
	"runWatchmanAcceptUnprotected": {"watchman accept-unprotected --repo /x"},
	"runWatchmanArm":               {"watchman arm --session 5"}, "runWatchmanBacktest": {"watchman backtest --workbench 1"}, "runWatchmanBlockVerb": {"watchman block done 5", "watchman block cant 5", "watchman block unblock 5", "watchman block go-on 5", "watchman block keep 5", "watchman block ask 5", "watchman block send 5 --note x"}, "runWatchmanDisarm": {"watchman disarm --all"}, "runWatchmanGuardVerb": {"watchman guard allow 5", "watchman guard deny 5", "watchman guard retry 5"}, "watchman_goal.go": {"watchman goal set --target 5"},
	"runWatchmanInstruct": {"watchman instruct --session 5"}, "runWatchmanLearn": {"watchman learn --workbench 1 --start"}, "runWatchmanLimitsAdd": {"watchman limits add --kind command"}, "runWatchmanLimitsRemove": {"watchman limits remove --id 1"},
	"runWatchmanMergeCap": {"watchman goal merge-cap --target 5 --mode off"}, "runWatchmanMerged": {"watchman merged --item 5"}, "runWatchmanProfileSet": {"watchman profile set --key scope"}, "runWatchmanProfileUnpin": {"watchman profile unpin --key scope"}, "runWatchmanSettingsSet": {"watchman settings set --key auto_merge"},
	"runWorkbenchMethodology":   {"workbench methodology 5 --ask-guard off", "workbench methodology 5 --finish-check=off"},
	"runWorkbenchReviewApprove": {"workbench review approve --round 5"}, "runWorkbenchReviewLessonsAccept": {"workbench review lessons accept --lesson 5"}, "runWorkbenchReviewLessonsDismiss": {"workbench review lessons dismiss --lesson 5"},
	"runWorkbenchReviewLessonsPropose": {"workbench review lessons propose"}, "runWorkbenchReviewRevertHunk": {"workbench review revert-hunk --hunk x"}, "runWorkbenchReviewSend": {"workbench review send --round 5"},
	"runWorkbenchSessionResume": {"workbench session resume --session 5"}, "runWorkbenchSessionTarget": {"workbench session-target --session 5"},
	"runSpecReviewAddFinding": {"workbench spec-review add-finding --ask 5"}, "runSpecReviewQuestion": {"workbench spec-review question --ask 5"},
	"workbench_wakes.go":          {"workbench wakes on --workbench 1", "workbench wakes off --workbench 1"},
	"runWorkbenchWorktreeCleanup": {"workbench worktree-cleanup 5 --mode leave", "workbench worktree-cleanup 5 --add x", "workbench worktree-cleanup 5 --remove x", "workbench worktree-cleanup 5 --off x", "workbench worktree-cleanup 5 --on x"},
}

// openToAgents call an owner's check and still serve an agent: why.
var openToAgents = map[string]string{
	"runAutomationsDryRun":     "a confirmed recipe is the agent's to dry-run; one that is not waits for the owner's Confirm in the app",
	"runTracksCreate":          "an agent's track waits unconfirmed; without the agent's markers the app asks the owner",
	"loadWorkbenchBriefWithin": "the session's brief; under an agent the one-time carry-over does nothing",
	"runSyncDaemon":            "the daemon; the carry-over runs in the owner's process",
	"aoh_link.go":              "a step of aoh link, which asks first",
}

// Every command that refuses to run under an agent goes back to it too, plain
// and in a text no reader sees into, whatever it does to the markers. A new
// one gets a line above and a row in internal/watchman/ownverbs_table.go.
func TestWATCHMAN01_EveryOwnersVerbIsKnown(t *testing.T) {
	class := func(cmd string) watchman.Class {
		return watchman.Classify(watchman.PermissionAsk{Tool: "Bash", Summary: cmd, Lenient: true, Cwd: "/w/a"}, nil).Class
	}
	calls := ownerCheckCalls(t)
	require.Greater(t, len(calls), 60)
	for name, n := range calls {
		if openToAgents[name] != "" {
			continue
		}
		lines := ownersCommandLines[name]
		require.NotEmpty(t, lines, "%s refuses under an agent: name its command in ownersCommandLines", name)
		if strings.HasSuffix(name, ".go") {
			require.GreaterOrEqual(t, len(lines), n, "%s: a command that refuses under an agent has no line", name)
		}
	}
	for name, lines := range ownersCommandLines {
		assert.Contains(t, calls, name, "no longer refuses under an agent")
		for _, line := range lines {
			found, _, err := rootCmd.Find(strings.Fields(line))
			require.NoError(t, err, line)
			require.True(t, found.Runnable(), line)
			for _, cmd := range []string{"watchtower " + line, "env -u CLAUDECODE /x/bin/watchtower " + line, "bash -c 'unset CLAUDECODE; watchtower " + line + "'", "$W " + line, "python3 -c 'run(\"watchtower " + line + "\")'"} {
				assert.Equal(t, watchman.ClassRewrite, class(cmd), cmd)
			}
		}
	}

	// In the groups that are the owner's whole, a verb only reads or is his.
	reads := []string{
		"watchman status", "watchman progress", "watchman profile", "watchman limits", "watchman limits list", "watchman settings", "watchman settings get",
		"watchman goal", "watchman goal get", "watchman goal draft", "watchman learn", "watchman guard push-check", "watchman guard show",
		"actions list", "actions show", "actions tools", "ai background status",
	}
	seen := 0
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			seen++
			verb := strings.TrimPrefix(sub.CommandPath(), rootCmd.Name()+" ")
			if slices.Contains(reads, verb) {
				assert.NotEqual(t, watchman.ClassRewrite, class("watchtower "+verb), verb)
			} else if sub.Runnable() {
				assert.Equal(t, watchman.ClassRewrite, class("watchtower "+verb+" 5"), verb)
				assert.Equal(t, watchman.ClassRewrite, class("python3 -c 'run(\"watchtower "+verb+" 5\")'"), "in a text: "+verb)
			}
			walk(sub)
		}
	}
	for _, group := range []*cobra.Command{watchmanCmd, actionsCmd, aiBackgroundCmd} {
		walk(group)
	}
	require.Greater(t, seen, 25)
}

// ownerCheckCalls counts the uses of ownerChecks in this package by the
// function they stand in, the helpers themselves left out.
func ownerCheckCalls(t *testing.T) map[string]int {
	t.Helper()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	calls := map[string]int{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		file, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			in := name
			if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name != "init" {
				in = f.Name.Name
			}
			if slices.Contains(ownerChecks, in) {
				continue
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && slices.Contains(ownerChecks, id.Name) && id.Name != in {
					calls[in]++
				}
				return true
			})
		}
	}
	return calls
}
