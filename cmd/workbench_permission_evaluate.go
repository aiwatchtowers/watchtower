package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"watchtower/internal/harness"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

// permissionOpinion is the hook's answer to a permission question.
type permissionOpinion struct {
	Output struct {
		Event    string `json:"hookEventName"`
		Decision struct {
			Behavior string `json:"behavior"`
			Message  string `json:"message,omitempty"`
		} `json:"decision"`
	} `json:"hookSpecificOutput"`
}

func newPermissionOpinion(behavior, message string) *permissionOpinion {
	o := &permissionOpinion{}
	o.Output.Event = "PermissionRequest"
	o.Output.Decision.Behavior, o.Output.Decision.Message = behavior, message
	return o
}

// runPermissionEvaluate is the permission-evaluate hook (harness.Caps.
// HookPlugin): the agent is about to ask the owner, and in a session handed
// to Watchman the hard limits answer instead: the owner's action is denied and
// parked, a command to rewrite is denied with what to do, one that passes is
// allowed. No output is no opinion, and the owner is asked: a call Watchman
// checks, a session not armed, one of another conversation, an
// arming, a limit or an input that does not read, an action other than one
// shell command, a panic. The arm sidecar is not asked: it could only say
// "armed", never enough to allow.
func runPermissionEvaluate(h harness.Harness, stdin io.Reader, stdout, stderr io.Writer, deps watchmanGuardDeps) {
	opinion := func() (o *permissionOpinion) {
		defer func() {
			if p := recover(); p != nil {
				fmt.Fprintf(stderr, "watchtower: permission not evaluated: panic: %v\n", p)
				o = nil
			}
		}()
		return evaluatePermission(h, stdin, stderr, deps)
	}()
	if opinion == nil {
		return
	}
	if err := json.NewEncoder(stdout).Encode(opinion); err != nil {
		fmt.Fprintf(stderr, "watchtower: permission not evaluated: %v\n", err)
	}
}

func evaluatePermission(h harness.Harness, stdin io.Reader, stderr io.Writer, deps watchmanGuardDeps) *permissionOpinion {
	const what = "permission not evaluated"
	row, in, ok := readLaunchHook(h, stdin, stderr, what, askGuardInputWait, hookStdinLimit, openHookDB)
	if !ok || in.SessionID == "" || in.SessionID != row.AgentSessionID.String ||
		in.Event != "PermissionRequest" || in.ToolName == "" {
		return nil
	}
	store, err := deps.open()
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: %s: %s\n", what, hookErrorText(err))
		return nil
	}
	defer func() { _ = store.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), watchmanGuardGitWait+watchmanGuardRefsWait)
	defer cancel()
	choice, verdict, err := watchmanact.EvaluatePermission(ctx, store, row.ID,
		watchmanact.PermissionQuestion{Tool: in.ToolName, Summary: watchmanGuardSummary(in), Cwd: in.Cwd}, deps.branch, deps.plainPush, deps.now())
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: %s: %v\n", what, err)
	}
	switch choice {
	case watchmanact.PermissionAllow:
		return newPermissionOpinion("allow", "")
	case watchmanact.PermissionDeny:
		if verdict.Class == watchman.ClassRewrite {
			return newPermissionOpinion("deny", watchman.RewriteText(verdict))
		}
		return newPermissionOpinion("deny", watchmanGuardReason(verdict.Limit))
	}
	return nil
}
