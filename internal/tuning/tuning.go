// Package tuning holds the tuning tools (spec
// 2026-11-03-tuning-chat-design §4.1–§4.2): reads of the owner's LLM setup and
// the one proposal tool, served on the workbench surface (spec
// 2026-11-28-tuning-as-workbench-session-design §2.1). It reads no chat
// table itself; every chat or conversation access goes through internal/db.
package tuning

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/coach"
	"watchtower/internal/db"
	"watchtower/internal/prompts"
)

// ChatPurpose names the llm_calls rows of the retired tuning chat (owner, ask
// #1132, spec D53). Nothing writes it now and `ai query --purpose` refuses it;
// it stays so the ledger rows already written keep their "Tuning chat" name.
const ChatPurpose = "tuning.chat"

// ContextType is chat_conversations.context_type of a tuning chat; its
// context id is the workbench id.
const ContextType = "analytics_tuning"

// Deps are the readers the tuning tools need beyond the database. cmd fills
// them (Task 3.11); tests pass fakes. Deps lives in this file because it
// names coach.Env: COACH-01's scan (TestCOACH01_NoGitWrites) lets only the
// tuning-named files spell the coach seams.
type Deps struct {
	// Store is the prompt store over the executing database.
	Store func(d *db.DB) *prompts.Store
	// AgentReport is `agents report --workbench wb --days days --agent agent
	// --json` (days 0 = the whole retention, agent "" = both agents), read
	// from d — the tool's own database — and its agent analytics file.
	AgentReport func(ctx context.Context, d *db.DB, wb int64, days int, agent string) (any, error)
	// AgentSession is `agents report --workbench wb --session uuid --json`
	// over d as AgentReport; an unknown session wraps ErrNotFound.
	AgentSession func(ctx context.Context, d *db.DB, wb int64, uuid string) (any, error)
	// LLMUsage is `usage llm --since period --json` (today, 7d or 30d).
	LLMUsage func(ctx context.Context, period string) (any, error)
	// Now is the clock of the 30-day spend and a proposal's time; no default.
	Now func() time.Time
	// CoachEnv is where the coach reads the owner's files: Home, CodexHome
	// and the RepoState seam (cmd fills it over workbenchgit.PathStatus, the
	// read-only `git status`). The skill and instruction reads use it, and
	// the proposal tool passes it to coach.ValidateChatProposal.
	CoachEnv func() coach.Env
}

// coachEnv is deps.CoachEnv(), refused when it is not wired or has no home
// folder.
func (deps Deps) coachEnv() (coach.Env, error) {
	if deps.CoachEnv == nil {
		return coach.Env{}, errors.New("the coach environment is not wired")
	}
	env := deps.CoachEnv()
	if env.Home == "" {
		return coach.Env{}, errors.New("no home folder")
	}
	return env, nil
}
