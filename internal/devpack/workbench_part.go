package devpack

import (
	"watchtower/internal/harness"
)

// NeedsRepair is whether Repair can fix this folder's part: a legacy
// folder, a missing or outdated skill, any missing hook or permission, or
// (with the CLI there to ask) a missing MCP registration. The Go twin of
// the Desktop's WorkbenchInstallStatus.claudeNeedsRepair.
func (st WorkbenchStatus) NeedsRepair() bool {
	skillMissing := st.Skill.State == StateMissing
	return st.Legacy || skillMissing || st.Skill.State == StateUpdated || !st.Hook || !st.StopHook || !st.StateHooks ||
		!st.AskGuard || !st.AskToolBlock || !st.PermissionWait || !st.CleanupPermission || !st.OutsideTouch ||
		!st.WatchmanGuard || (st.CLIFound && (!st.MCP || (!skillMissing && !st.CurrentMCP)))
}

// Part is this package's agent's part of the folder's install in the
// uniform shape (harness.WorkbenchPart), RepairArgv left to the caller;
// notice is the legacy-folder warning ("" for none).
func (st WorkbenchStatus) Part(notice string) harness.WorkbenchPart {
	p := harness.WorkbenchPart{ID: string(WorkbenchAgent()), Found: st.CLIFound, Skill: st.Skill.State != StateMissing,
		GroupPrompt: st.GroupPrompt, Notice: notice}
	mcp := "unknown"
	if st.CLIFound {
		v := st.MCP
		p.MCP = &v
		mcp = map[bool]string{true: "on", false: "off"}[v]
	}
	switch {
	case st.NeedsRepair():
		p.State = harness.PartBroken
	case !st.CLIFound:
		p.State = harness.PartAbsent
	default:
		p.State = harness.PartReady
	}
	hooks := "on"
	if !st.Hook || !st.StopHook || !st.StateHooks || !st.AskGuard || !st.AskToolBlock || !st.PermissionWait ||
		!st.OutsideTouch || !st.WatchmanGuard {
		hooks = "incomplete"
	}
	name := string(WorkbenchAgent())
	if h, err := harness.Lookup(WorkbenchAgent()); err == nil {
		name = h.Info().DisplayName
	}
	p.Summary = name + ": skill " + string(st.Skill.State) + " · hooks " + hooks + " · mcp " + mcp
	return p
}
