package cmd

import (
	"context"
	"fmt"
	"log"
	"time"

	"watchtower/internal/automations/authoring"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/confluence"
	"watchtower/internal/db"
	"watchtower/internal/features"
	"watchtower/internal/inboxtune"
	"watchtower/internal/jira"
	"watchtower/internal/linear"
	"watchtower/internal/orchestrator"
	"watchtower/internal/sessioncleanup"
	watchtowerslack "watchtower/internal/slack"
	"watchtower/internal/tools"
	"watchtower/internal/tuning"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchfiles"
)

// jiraAccountClient builds a per-account Jira client the way the sync wiring
// does: the account's saved token + the resolved OAuth client credentials.
//
// A jira source the organization's policy forbids (#608) is refused first,
// for every Jira and Confluence tool client.
func jiraAccountClient(cfg *config.Config, account db.JiraAccount) (*jira.Client, error) {
	if err := sourceRefusal("jira"); err != nil {
		return nil, err
	}
	store := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID)
	if has, err := store.Exists(); err != nil {
		return nil, err
	} else if !has {
		return nil, fmt.Errorf("jira account #%d has no token; run 'watchtower jira login --account %d'", account.ID, account.ID)
	}
	if account.CloudID == "" {
		return nil, fmt.Errorf("jira account #%d has no cloud id; run 'watchtower jira login --account %d'", account.ID, account.ID)
	}
	return newJiraClientForAccount(cfg, account)
}

// jiraClientFactory serves create_jira_issue.
func jiraClientFactory(cfg *config.Config) tools.JiraClientFactory {
	return func(account db.JiraAccount) (tools.JiraIssueClient, error) {
		c, err := jiraAccountClient(cfg, account)
		if err != nil {
			return nil, err // never a typed-nil *jira.Client inside the interface
		}
		return c, nil
	}
}

// jiraWriteClientFactory serves the four existing-issue write tools.
func jiraWriteClientFactory(cfg *config.Config) tools.JiraWriteClientFactory {
	return func(account db.JiraAccount) (tools.JiraWriteClient, error) {
		c, err := jiraAccountClient(cfg, account)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
}

// linearWriter is the account's Linear client plus its syncer's one-issue
// refresh — the tools.LinearWriteClient the five Linear writes take.
type linearWriter struct {
	*linear.Client
	syncer *linear.Syncer
}

func (w linearWriter) RefreshIssue(ctx context.Context, issueID string) error {
	return w.syncer.RefreshIssue(ctx, issueID)
}

// linearWriteClientFactory serves the Linear write tools.
func linearWriteClientFactory(cfg *config.Config, database *db.DB) tools.LinearWriteClientFactory {
	return func(account db.LinearAccount) (tools.LinearWriteClient, error) {
		if err := sourceRefusal("linear"); err != nil {
			return nil, err // #608
		}
		if has, err := linear.NewTokenStore(cfg.WorkspaceDir(), account.ID).Exists(); err != nil {
			return nil, err
		} else if !has {
			return nil, fmt.Errorf("linear account #%d has no token; run 'watchtower linear login --account %d'", account.ID, account.ID)
		}
		client := linearClient(cfg, database, account.ID)
		return linearWriter{Client: client, syncer: linear.NewSyncer(client, database, account.ID, cfg.Linear.BackfillDays)}, nil
	}
}

// confluencePageClientFactory serves get_confluence_page and
// edit_confluence_page: the account's Jira client (shared Atlassian grant)
// plus a Confluence fetcher for comments and user names. The grant's read
// and write scopes are reported to the tools, each of which refuses with
// its own re-consent hint (the edit tool asks for --with-confluence-write,
// which implies read).
func confluencePageClientFactory(cfg *config.Config) tools.ConfluencePageClientFactory {
	return func(account db.JiraAccount) (tools.ConfluencePageClient, error) {
		client, err := jiraAccountClient(cfg, account)
		if err != nil {
			return nil, err
		}
		tok, err := jira.NewTokenStore(cfg.WorkspaceDir(), account.ID).Load()
		if err != nil {
			return nil, fmt.Errorf("reading jira account #%d token: %w", account.ID, err)
		}
		api := client.Confluence()
		return tools.NewConfluencePageClient(api, confluence.NewFetcher(api, account.SiteURL), account.SiteURL,
			jira.HasConfluenceScopes(tok), jira.HasConfluenceWriteScopes(tok)), nil
	}
}

// jiraConnectFactory builds the per-account board client + board analyzer
// connect_jira_board needs, the way runJiraBoards/runJiraBoardsAnalyze do.
func jiraConnectFactory(cfg *config.Config, database *db.DB) tools.JiraConnectFactory {
	return func(account db.JiraAccount) (tools.JiraConnect, error) {
		client, err := jiraAccountClient(cfg, account)
		if err != nil {
			return tools.JiraConnect{}, err
		}
		analyzer := jira.NewBoardAnalyzer(client, database, checkedAIClient(cfg, cfg.DBPath()), account.ID)
		analyzer.SetLanguage(cfg.Digest.Language)
		return tools.JiraConnect{Client: client, Profiler: analyzer}, nil
	}
}

// slackSender adapts the rate-limited Slack client to tools.SlackSender.
type slackSender struct{ *watchtowerslack.Client }

func (s slackSender) RecentMessages(ctx context.Context, channelID, threadTS, oldest string) ([]tools.SlackPosted, bool, error) {
	var out []tools.SlackPosted
	if threadTS != "" {
		replies, err := s.GetConversationReplies(ctx, channelID, threadTS)
		if err != nil {
			return nil, false, err
		}
		for _, m := range replies {
			if m.Timestamp > oldest { // same-width Slack ts strings compare in order
				out = append(out, tools.SlackPosted{User: m.User, Text: m.Text, TS: m.Timestamp})
			}
		}
		return out, false, nil
	}
	cursor := ""
	for range slackLandedCheckPages {
		page, err := s.GetConversationHistory(ctx, watchtowerslack.HistoryOptions{ChannelID: channelID, Oldest: oldest, Cursor: cursor})
		if err != nil {
			return nil, false, err
		}
		for _, m := range page.Messages {
			out = append(out, tools.SlackPosted{User: m.User, Text: m.Text, TS: m.Timestamp})
		}
		if !page.HasMore {
			return out, false, nil
		}
		if page.NextCursor == "" {
			return out, true, nil // more exists but cannot be read: never call it complete
		}
		cursor = page.NextCursor
	}
	return out, true, nil // more than the check reads: the caller refuses to guess
}

// slackLandedCheckPages bounds a retry's history read (200 messages a page).
const slackLandedCheckPages = 5

// slackSenderFactory serves send_slack_message: the account's saved token,
// and the scopes it records (empty for a token saved before they were).
func slackSenderFactory(cfg *config.Config, database *db.DB) tools.SlackSenderFactory {
	return func(account db.SlackAccount) (tools.SlackSender, string, error) {
		if err := sourceRefusal("slack"); err != nil {
			return nil, "", err // #608: a forbidden Slack source sends nothing
		}
		tok, err := loadSlackToken(context.Background(), cfg, database, account.ID)
		if err != nil {
			return nil, "", fmt.Errorf("reading slack account #%d token: %w", account.ID, err)
		}
		if tok == nil || tok.AccessToken == "" {
			return nil, "", fmt.Errorf("slack account #%d has no token; run 'watchtower slack login --account %d'", account.ID, account.ID)
		}
		return slackSender{newSlackClientForToken(tok.AccessToken)}, tok.Scope, nil
	}
}

// buildToolRegistry is the ONE place the assistant's tools are assembled —
// shared by `mcp --chat`, `actions …`, `jira create` and the runtime-B
// `ai query --tools chat` ollama loop, so the entry points can never disagree
// about what exists. It also installs the approval hook on database
// (installApprovalHook): every approval write goes through a registry.
func buildToolRegistry(cfg *config.Config, database *db.DB) *tools.Registry {
	return buildToolRegistryFor(cfg, database, false)
}

// browserRequestDeps is browser_request's wiring. A chat's card waits as long
// as any other card of the chat's gate. The command it names is this binary's:
// the registered server and the chat's one are the binary the install wrote
// the allow rule for. A path that cannot be read names no command. A helper
// that asked is worded as on the gate's cards.
func browserRequestDeps(bigChat bool) tools.BrowserDeps {
	bin, err := workbenchExecutable()
	if err != nil {
		log.Printf("browser_request: this binary's path could not be read: %v", err)
		bin = ""
	}
	return tools.BrowserDeps{Dial: browserDial, ChatWait: chat.GateApprovalTimeout, Chats: bigChat, Bin: bin,
		WithAsker: func(reason, description string) string { return reasonWithAsker(reason, chat.AskedBy(description)) }}
}

// buildToolRegistryFor is buildToolRegistry; bigChat offers browser_request
// on main too (`mcp --chat-browser`, which only a Claude big chat's server
// gets).
func buildToolRegistryFor(cfg *config.Config, database *db.DB, bigChat bool) *tools.Registry {
	installApprovalHook(cfg, database)
	reg := tools.New(database)
	reg.SetHiddenSources(hiddenSourcesFor(cfg))
	reg.SetRecipeSources(recipeSourcesFor(cfg, database))
	regTools := []*tools.Tool{
		tools.NewCreateTarget(),
		tools.NewCreateJiraIssue(jiraClientFactory(cfg)),
	}
	regTools = append(regTools, tools.JiraWriteTools(jiraWriteClientFactory(cfg))...)
	regTools = append(regTools, tools.LinearWriteTools(linearWriteClientFactory(cfg, database))...)
	regTools = append(regTools,
		tools.NewConnectJiraBoard(jiraConnectFactory(cfg, database)),
		tools.NewCreateTrack(),
		tools.NewDismissTracks(),
		tools.NewCreateIdea(),
		tools.NewRemindMe(),
		tools.NewBriefContext(),
		// Confluence page editing (EXT-05). get_confluence_page is a LIVE
		// network read, so it is registered here (chat mode only), never in
		// tools.ReadTools() — dev-mode MCP stays local-only (DEV-01).
		tools.NewGetConfluencePage(confluencePageClientFactory(cfg)),
		tools.NewEditConfluencePage(confluencePageClientFactory(cfg)),
		// Slack send (#166): main chat + workbench sessions; in a workbench
		// session it is recorded pending for the Desktop's Approve (DEV-06).
		tools.NewSendSlackMessage(slackSenderFactory(cfg, database)),
		tools.NewGetWritingStyle(),
		// Automations (spec 2026-10-14 §6.1, D2): local-store email reads on
		// the automation surface only, never in tools.ReadTools() (DEV-01).
		tools.NewListEmails(),
		tools.NewGetEmail(),
	)
	// The D23 local-store reads (ask #277): automation surface only, never in
	// tools.ReadTools() (DEV-01).
	regTools = append(regTools, tools.AutomationReadTools()...)
	// Automation authoring (Automations P3, spec 2026-10-14 §11): main chat
	// and the editor chat (automation_editor) only; draft is a read that
	// writes nothing, save an AlwaysAsk write — Save is the owner's Approve.
	authoringDeps := automationAuthoringDeps(cfg, database, reg)
	regTools = append(regTools, authoring.NewDraftAutomation(authoringDeps), authoring.NewSaveAutomation(authoringDeps))
	regTools = append(regTools, authoring.NewWorkbenchSkills(authoringDeps))
	// Run history reads (spec 2026-10-24 §7): why a recipe failed, what it did last.
	regTools = append(regTools, authoring.NewListAutomationRuns(authoringDeps), authoring.NewGetAutomationRun(authoringDeps),
		authoring.NewListAutomations(authoringDeps), authoring.NewGetAutomation(authoringDeps))
	// Slack channel list (spec 2026-10-24 §7): main chat and editor chat only.
	regTools = append(regTools, tools.NewListSlackChannels())
	// The chat's own history and artifacts: the replay keeps only the newest
	// part of a long chat, so these open the rest of the bound conversation.
	regTools = append(regTools, tools.NewGetChatHistory(), tools.NewListChatArtifacts(), tools.NewGetChatArtifact())
	// Listed on every full chat as main's whole set is (AGENT-04); works in a
	// main chat only, elsewhere the call is refused.
	regTools = append(regTools, tools.NewArtifactEdit())
	// The Inbox menu's folders (inbox builder B, Task 15): the editor chat
	// only, so its folder suggestion reuses an existing folder.
	regTools = append(regTools, tools.NewListInboxFolders())
	// An assistant-connector write held by the main chat's permission gate
	// (#737): recorded and run only by that chat session, never listed on any
	// surface (Tool.AppliedBySession). One tool per stored name a harness
	// module registers for the class (harness.Presentation.ToolClasses).
	for _, name := range tools.ConnectorCallTools() {
		regTools = append(regTools, tools.NewConnectorCall(name))
	}
	// A Claude Code built-in call (a command, an edit, a fetch) held by a
	// chat's permission gate (#2595): recorded and run only by that chat
	// process, never listed on any surface (Tool.AppliedBySession).
	regTools = append(regTools, tools.NewBuiltinToolCall())
	// The Inbox's track-action press (spec 2026-10-22 §6.2, gap 17): the
	// inbox surface only, which no MCP server or chat mounts; `actions
	// propose --approve` is its one way in.
	regTools = append(regTools, tools.NewApplyTrackAction())
	// The personal target tools (specs 2026-12-20-personal-target-hierarchy,
	// 2027-01-02-chat-personal-targets): every full chat and the targets
	// surface, which `watchtower mcp --targets` mounts; AlwaysAsk, so every
	// proposal waits for the owner's Approve.
	regTools = append(regTools, tools.NewCreatePersonalTargets(), tools.NewUpdatePersonalTarget(), tools.NewDeletePersonalTarget())
	// The workbench tools (spec 2026-10-02 A1): mounted by `mcp --workbench
	// N`, which applies them directly under Binding.DirectApply (DEV-06), and
	// — all but the ones acting for the calling terminal session — by every
	// chat as proposals, bound to the chat's workbench or naming one by
	// workbench_id (spec 2026-12-03-chat-workbench-parity-design §1);
	// list_workbenches finds the id.
	regTools = append(regTools, orchestrator.BoardTools(tools.WorkbenchTools(tools.WorkbenchDeps{
		Files: workbenchfiles.New(cfg.WorkspaceDir()), LaunchSpecReview: specReviewLauncher(cfg),
		WakeWatchman: watchmanWaitPointWake(cfg), Sessions: workbenchSessionDeps(cfg),
		OwnerTurns: sessionOwnerTurns(database), CacheFolders: cacheFolderRules(sessioncleanup.SystemGit{}),
		PlanHolds: watchmanact.SetPlanHoldsOver,
	}))...)
	regTools = append(regTools, tools.NewListWorkbenches())
	// The agent browser (docs/features/agent-browser.md): the request, and
	// the chat cards only internal/agentbrowser files (Tool.OwnerCard).
	regTools = append(regTools,
		tools.NewBrowserRequest(browserRequestDeps(bigChat)),
		tools.NewBrowserGrantCard(), tools.NewBrowserSigninCard())
	// The project's Watchman chat's writes (spec 2026-12-09 §6.2), run without
	// a card inside an owner's turn. Its session tools are the goal chat's too,
	// scoped to the goal's session tree (spec 2026-12-13 §3); GoalTools and
	// the three watchman_* tools (ask #2332, without a card since ask #2543)
	// are the goal chat's own.
	orchDeps := orchestratorToolDeps(cfg, database)
	regTools = append(regTools, watchmangoal.ChatTools(orchDeps.GoalChatDeps())...)
	regTools = append(regTools, orchestrator.WriteTools(orchDeps)...)
	regTools = append(regTools, orchestrator.GoalTools(orchDeps)...)
	// Every migrated read tool. Chat mode dispatches these through the registry's
	// read branch; the runtime-B loop calls them in-process. Dev-mode MCP mounts
	// the same list via tools.NewReadRegistry.
	regTools = append(regTools, tools.ReadTools()...)
	// The tuning session's tools (spec 2026-11-28-tuning-as-workbench-session
	// §2.1): the workbench surface only. Its one write, propose_tuning_edit,
	// files a coach proposal the owner accepts on the card.
	deps := tuningDeps(cfg)
	regTools = append(regTools, tuning.ReadTools(deps)...)
	regTools = append(regTools, tuning.ProposalTools(deps)...)
	// The inbox Tune chat's tools (spec 2026-11-28-inbox-redesign-design §4):
	// the inbox_tuning surface only. Its writes are save_automation and
	// propose_inbox_route, both AlwaysAsk pending proposals (plan P8,
	// FOLDER-02).
	regTools = append(regTools, inboxtune.ReadTools(inboxtune.Deps{
		Now:              time.Now,
		DisabledFeatures: func() []string { return features.DisabledIDs(cfg) },
	})...)
	regTools = append(regTools, inboxtune.RouteTool())
	for _, t := range regTools {
		if err := reg.Register(t); err != nil {
			panic("tool registry: " + err.Error())
		}
	}
	return reg
}

// cacheFolderRules is the worktree cleanup engine's cache folder rules for
// set_cache_folder, its git checks run through git (internal/tools cannot
// import internal/sessioncleanup: it imports tools through sessionstart).
func cacheFolderRules(git sessioncleanup.GitRunner) tools.CacheFolderRules {
	refusal := func(r *sessioncleanup.CacheFolderRefusal) *tools.CacheFolderRefusal {
		if r == nil {
			return nil
		}
		return &tools.CacheFolderRefusal{Code: r.Code, Message: r.Message}
	}
	return tools.CacheFolderRules{
		Clean: func(raw string) (string, *tools.CacheFolderRefusal) {
			p, r := sessioncleanup.CleanCacheFolderPath(raw)
			return p, refusal(r)
		},
		CheckAdd: func(ctx context.Context, folders []string, raw string) *tools.CacheFolderRefusal {
			return refusal(sessioncleanup.CheckCacheFolderAdd(ctx, git, folders, raw))
		},
		IsKind:                sessioncleanup.IsCacheKind,
		SamePath:              sessioncleanup.SameCacheFolderPath,
		DetectedRemoveRefusal: sessioncleanup.DetectedRemoveRefusal,
		OwnerRowRemoveRefusal: sessioncleanup.OwnerRowRemoveRefusal,
	}
}
