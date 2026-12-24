import Foundation

/// Plain words for the reason codes of `internal/sessioncleanup` (pinned by
/// `internal/sessioncleanup/testdata/reason_codes.json`, which `SessionCloseResultTests` reads), plus the two the
/// hub's phone close gives for the session row itself (`reopened`, `delete_failed`). An unknown code reads "could
/// not be removed".
public enum CleanupReasonText {
    public static let fallback = "could not be removed"

    public static func words(_ reason: String) -> String {
        table[reason] ?? fallback
    }

    private static let table: [String: String] = [
        "main_folder": "the main folder",
        "workbench_folder": "the workbench folder",
        "locked": "locked",
        "uncommitted_changes": "uncommitted changes",
        "ignored_files": "ignored files in it",
        "process_running": "a process is still running",
        "process_unknown": "could not tell if a process is running",
        "session_in_it": "another session is in it",
        "you_are_in_it": "you are in it",
        "unpushed_commits": "not pushed",
        "operation_in_progress": "a git operation is in progress",
        "default_branch": "the default branch",
        "default_branch_unknown": "could not tell the default branch",
        "checked_out": "checked out elsewhere",
        "claude_home": "the Claude home folder",
        "not_a_worktree": "not a worktree",
        "not_a_branch": "not a branch",
        "session_recent": "the session was active a moment ago",
        "check_failed": "could not be checked",
        "contains_worktree": "holds a worktree",
        "cleanup_setting": "kept by the workbench's cleanup setting",
        "not_this_session": "not made by this session",
        "existed_before_session": "existed before the session",
        "created_unknown": "could not tell who made it",
        "git_refused": "git refused to remove it",
        "moved": "it was moved",
        "not_selected": "not selected",
        "not_in_plan": "not in the plan",
        "not_attempted": "not attempted",
        "worktree_kept": "its worktree was kept",
        "bundle_exists": "a backup already exists",
        "bundle_unreadable": "its backup could not be read",
        "leftover": "files left in it",
        "leftover_symlink": "a link left in it",
        "leftover_git_data": "git data left in it",
        "leftover_recent": "files changed a moment ago",
        "leftover_special": "special files left in it",
        // The hub's phone close only (`internal/hub/actions/handlers/session_close.go`).
        "reopened": "it was reopened on your tower",
        "delete_failed": "your tower could not delete it"
    ]
}
