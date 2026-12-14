package devpack

import (
	"testing"

	"watchtower/internal/harness"
)

func TestWorkbenchStatusPart(t *testing.T) {
	whole := WorkbenchStatus{Skill: SkillStatus{State: StateUnchanged}, Hook: true, StopHook: true, StateHooks: true,
		AskGuard: true, AskToolBlock: true, PermissionWait: true, CleanupPermission: true, OutsideTouch: true,
		WatchmanGuard: true, MCP: true, CurrentMCP: true, CLIFound: true}
	if p := whole.Part(""); p.State != harness.PartReady || p.MCP == nil || !*p.MCP || p.ID != string(WorkbenchAgent()) {
		t.Fatalf("whole: %+v", p)
	}
	noCLI := whole
	noCLI.CLIFound, noCLI.MCP = false, false
	if p := noCLI.Part(""); p.State != harness.PartAbsent || p.MCP != nil {
		t.Fatalf("no CLI: %+v", p)
	}
	for name, broke := range map[string]func(*WorkbenchStatus){
		"legacy":         func(s *WorkbenchStatus) { s.Legacy = true },
		"skill missing":  func(s *WorkbenchStatus) { s.Skill.State = StateMissing },
		"skill outdated": func(s *WorkbenchStatus) { s.Skill.State = StateUpdated },
		"stop hook":      func(s *WorkbenchStatus) { s.StopHook = false },
		"watchman guard": func(s *WorkbenchStatus) { s.WatchmanGuard = false },
		"mcp":            func(s *WorkbenchStatus) { s.MCP = false },
		"old mcp only":   func(s *WorkbenchStatus) { s.CurrentMCP = false },
	} {
		s := whole
		broke(&s)
		if p := s.Part("note"); p.State != harness.PartBroken || p.Notice != "note" {
			t.Errorf("%s: %+v", name, p)
		}
	}
}
