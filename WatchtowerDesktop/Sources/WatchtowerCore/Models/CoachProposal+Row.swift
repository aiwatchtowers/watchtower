import Foundation
import GRDB

extension CoachProposal {
    /// A `coach_proposals` row, for the readers that go to the table rather
    /// than the CLI (Home). `workbench_id` NULL (global) reads as 0, the CLI's
    /// form; the evidence is not read (nothing there shows it), and
    /// `folderBranch` is the CLI's list-time read, never a column.
    package init(row: Row) {
        self.init(
            id: row["id"], title: row["title"], why: row["why"],
            destination: Self.destinationName(row["destination"], harness: row["harness"]),
            workbenchID: (row["workbench_id"] as Int64?) ?? 0, promptID: row["prompt_id"],
            kind: row["kind"], metric: row["metric"], before: row["before_text"], after: row["after_text"],
            evidence: [], sources: row["sources"], status: row["status"], createdAt: row["created_at"],
            decidedAt: nil, baseline: row["baseline"], verdict: row["verdict"], verdictValue: row["verdict_value"],
            verdictAt: nil, revertsID: (row["reverts_id"] as Int64?) ?? 0, budget: 0,
            skill: row["skill"], origin: row["origin"], conversationID: row["conversation_id"],
            writtenBranch: row["written_branch"], measureFrom: row["measure_from"],
            folderBranch: nil, prURL: (row["pr_url"] as String?) ?? "",
            revertPRURL: (row["revert_pr_url"] as String?) ?? "",
            signal: (row["signal"] as String?) ?? "", signalArg: (row["signal_arg"] as String?) ?? "",
            contextBaseline: row["context_baseline"], contextValue: row["context_value"])
    }

    /// The name a `coach_proposals` row's neutral pair (migration 00258:
    /// destination + harness id) had before, the one the CLI's JSON and every
    /// label here use — `instructions_user` + `claude` is `claude_md_user`.
    /// Mirrors the Go harness modules' Coach facets (`coach.LegacyName`); a
    /// pair no module knows reads as `<destination>:<harness>`, as Go does.
    package static func destinationName(_ destination: String, harness: String?) -> String {
        guard let harness else { return destination }
        return legacyNames["\(destination)/\(harness)"] ?? "\(destination):\(harness)"
    }

    static let legacyNames: [String: String] = [
        "settings_allow/claude": "claude_settings_allow",
        "instructions_user/claude": "claude_md_user",
        "skill_user/claude": "claude_skill_user",
        "instructions_repo/claude": "repo_claude_md",
        "skill_repo/claude": "repo_claude_skill",
        "instructions_user/codex": "codex_agents_md_user",
        "skill_user/codex": "codex_skill_user",
        "rules_allow/codex": "codex_rules_allow",
        "instructions_repo/codex": "repo_agents_md",
        "skill_repo/codex": "repo_codex_skill",
        "instructions_user/opencode": "instructions_user:opencode",
        "skill_user/opencode": "skill_user:opencode",
        "instructions_repo/opencode": "instructions_repo:opencode",
        "skill_repo/opencode": "skill_repo:opencode"
    ]
}
