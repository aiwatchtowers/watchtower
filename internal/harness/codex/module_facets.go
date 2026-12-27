package codex

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/harness"
)

// ReadPlanUsage reads the subscription's limits through the Codex
// app-server (ReadUsage), with the Env's binary and home: each quota is a
// bucket of 100 percent. A failure is ReadUsage's *UsageError.
func (module) ReadPlanUsage(ctx context.Context, e harness.Env) ([]harness.UsageBucket, error) {
	bin, _ := setup{}.Binary(e)
	h := home(e)
	env := append(os.Environ(), "PATH="+RuntimePATH(), "CODEX_HOME="+h)
	snap, err := ReadUsage(ctx, bin, env, h)
	if err != nil {
		return nil, err
	}
	return usageBuckets(snap), nil
}

// usageBuckets is a snapshot's quotas in the generic shape.
func usageBuckets(snap UsageSnapshot) []harness.UsageBucket {
	out := make([]harness.UsageBucket, 0, len(snap.Quotas))
	for _, q := range snap.Quotas {
		b := harness.UsageBucket{ID: q.Key, Label: q.Name, Used: q.UsedPercent, Limit: 100}
		if q.ResetsAt != nil {
			b.ResetsAt = time.Unix(*q.ResetsAt, 0).UTC()
		}
		out = append(out, b)
	}
	return out
}

// AnalyticsRoots are the folders Codex keeps rollouts in: the live and the
// archived sessions under the Codex home.
func (module) AnalyticsRoots(e harness.Env) []string {
	h := home(e)
	return []string{filepath.Join(h, "sessions"), filepath.Join(h, "archived_sessions")}
}

// AnalyticsReport: Codex's own advice (rg and capped output in AGENTS.md),
// and a provider that keeps its cache on rules of its own. The rollout import
// stores no compaction and no blocked call.
func (module) AnalyticsReport() harness.AnalyticsReport {
	return harness.AnalyticsReport{TextVariant: ".codex", PauseKeepsCache: true}
}

// InstructionFiles is the instruction file Codex reads in a folder.
func (module) InstructionFiles() []string { return []string{"AGENTS.md"} }

// SkillFolders are the folders Codex loads skills from: the folder's
// .agents/skills, the owner's ~/.agents/skills and the deprecated
// <CODEX_HOME>/skills (an absolute $CODEX_HOME, else ~/.codex).
func (module) SkillFolders(getenv func(string) string) []string {
	legacy := "~/.codex/skills"
	if v := harness.AbsEnv(getenv, "CODEX_HOME"); v != "" {
		legacy = filepath.Join(v, "skills")
	}
	return []string{".agents/skills", "~/.agents/skills", legacy}
}

// CoachDestinations are Codex's coach destinations under their legacy names.
func (module) CoachDestinations() map[string]string {
	return map[string]string{
		"instructions_user": "codex_agents_md_user",
		"instructions_repo": "repo_agents_md",
		"skill_user":        "codex_skill_user",
		"skill_repo":        "repo_codex_skill",
		"rules_allow":       "codex_rules_allow",
	}
}

// HookConfigPaths are the two files integrate codex writes hooks into.
func (module) HookConfigPaths(folder string) []string {
	return []string{codexHooksJSONPath(folder), codexConfigTOMLPath(folder)}
}

// InstallUser, RemoveUser: Codex has no user-level setup (its hooks arrive
// with the launch flags).
func (module) InstallUser(harness.Env, string) error { return nil }
func (module) RemoveUser(harness.Env) error          { return nil }

// CleanupFiles: Codex keeps no per-session files.
func (module) CleanupFiles(string, func() (map[string]bool, error)) ([]string, error) {
	return nil, nil
}

// SlackLiveBinary is the codex CLI the Slack Live probe runs ("" when none).
func (module) SlackLiveBinary(e harness.Env) string {
	bin, _ := setup{}.Binary(e)
	return bin
}

// The facets the plan gives the Codex module.
var (
	_ harness.SessionAgent   = module{}
	_ harness.Feed           = module{}
	_ harness.LLM            = module{}
	_ harness.PlanUsage      = module{}
	_ harness.Analytics      = module{}
	_ harness.Coach          = module{}
	_ harness.WorkbenchSetup = module{}
	_ harness.SlackLive      = module{}
)
