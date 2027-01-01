package docscheck

// An entry that no longer matches a finding fails the test: remove it.

// exemptions are names that are right as they stand.
var exemptions = []Exemption{
	{".claude/commands/release.md", "WatchtowerMobile/Signing.xcconfig", "the developer's own signing file, gitignored"},
	{".claude/commands/release.md", "scripts/build-guide.py", "a script of the website's repository"},
	{".claude/commands/release.md", "scripts/sync-mdm.py", "a script of the website's repository"},
	{".claude/skills/backlog-capture/SKILL.md", "docs/backlog", "says that the folder must not exist"},
	{".claude/skills/security-audit/import-rules.md", "internal/example/...", "a made-up package in the examples"},
	{"docs/appstore/iphone-listing.md", "docs/superpowers/specs/2026-12-20-account-deletion-design.md", "a document of the relay's repository"},
	{"docs/development.md", "WatchtowerMobile/Signing.xcconfig", "the developer's own signing file, gitignored"},
	{"docs/features/db-lock-metrics.md", "internal/x.F", "a made-up call site that shows a format"},
	{"WatchtowerChatText/Sources/WatchtowerChatText/CodeLineLinks.swift", "docs/plan.md", "an example of a link in a reply"},
	{"WatchtowerMobile/Sources/App/DemoSeed+Workbench.swift", "docs/plans/ask-guard-v2.md", "demo data"},
	{"internal/devpack/workbenchguide/watchtower-workbench.md", "docs/plans/feature-x.md", "an example of a plan in the user's repository"},
	{"internal/devpack/workbenchskill/watchtower-flow/SKILL.md", "docs/plans/feature-x.md", "an example of a plan in the user's repository"},
	{"internal/tools/workbench_asks_test.go", "docs/spec.md", "the comment names the test's made-up file"},
	{"internal/watchmanact/plantask_test.go", "docs/superpowers/plans/2026-01-01-example.md", "the comment names the test's made-up file"},
}

const contractText = "contract text, needs the owner's approval"

// knownContractFailures are dead paths in docs/inventory. They are wrong, but
// only the owner changes a contract. Do not add to this list: repair the path
// with the owner's approval in the change that moves the file.
var knownContractFailures = []Exemption{
	{"docs/inventory/README.md", "WatchtowerDesktop/Sources/Services/Chat", contractText},
	{"docs/inventory/README.md", "internal/daemon/instruction_suggestions.go", contractText},
	{"docs/inventory/README.md", "internal/hub/chatrun", contractText},
	{"docs/inventory/chat.md", "WatchtowerDesktop/Sources/Services/Chat", contractText},
	{"docs/inventory/chat.md", "WatchtowerDesktop/Tests/Core/ChatTurnStoreFixtureTests.swift", contractText},
	{"docs/inventory/chat.md", "cmd/ai_session_conv_deleted_test.go", contractText},
	{"docs/inventory/chat.md", "internal/hub/chatrun", contractText},
	{"docs/inventory/dashboard.md", "internal/feed", contractText},
	{"docs/inventory/workbench.md", "WatchtowerDesktop/Sources/Views/Workbench/SessionCleanupSheet.swift", contractText},
	{"docs/inventory/workbench.md", "WatchtowerDesktop/Sources/WatchtowerCore/Services/SessionDeleteCleanupChoice.swift", contractText},
	{"docs/inventory/workbench.md", "internal/daemon/instruction_suggestions_test.go", contractText},
}
