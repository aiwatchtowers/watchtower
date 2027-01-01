import Foundation
import WatchtowerCore

/// A refusal code of the multi-folder workbench's CLI verbs and MCP tools
/// (plan Global Constraints, spec D42): Go's `--json` results carry it as
/// `error_code`, its text as `error` (`"<code>: <sentence>"`).
enum WorkbenchRefusalCode: String, CaseIterable, Equatable, Sendable {
    case alreadyHere = "already_here"
    case otherBench = "other_bench"
    case nested
    case notFound = "not_found"
    case notInstalled = "not_installed"
    case folderMissing = "folder_missing"
    case folderRemoved = "folder_removed"
    /// `locate` of a folder still at its stored path: nothing to repoint.
    case folderPresent = "folder_present"
    case sessionsRunning = "sessions_running"
    /// A merge whose two Watchman goals together are over the goal limit
    /// (#2727 §2); the merge offer shows it like `sessions_running`.
    case goalTooLong = "goal_too_long"
    case lastFolder = "last_folder"
    case limit
    case tooLong = "too_long"
    case notRunning = "not_running"
    case notSameWorkbench = "not_same_workbench"
    case `self`
    case declined
    /// The CLI's own: a folder no workbench may have (root, home, Watchtower's data).
    case notAllowed = "not_allowed"
    /// The CLI's own: a flag value the verb does not take.
    case badArgs = "bad_args"

    /// The code a refusal's `"<code>: <sentence>"` text starts with; nil for
    /// any other text.
    init?(prefixOf text: String) {
        guard let colon = text.firstIndex(of: ":") else { return nil }
        self.init(rawValue: String(text[..<colon]))
    }

    /// A refusal's sentence for the owner: Go's `"<code>: <sentence>"` text
    /// without its code; the code itself when there is no text, and
    /// `noReason` when there is neither.
    static func sentence(_ error: String, code: String) -> String {
        if error.isEmpty { return code.isEmpty ? WorkbenchFolderPresentation.noReason : code }
        guard !code.isEmpty, error.hasPrefix(code + ":") else { return error }
        return error.dropFirst(code.count + 1).trimmingCharacters(in: .whitespaces)
    }
}

/// A folder suggestion's CLI call could not run.
enum FolderSuggestionError: LocalizedError {
    case noCLI

    var errorDescription: String? { WorkbenchesViewModel.cliMissingMessage }
}

/// Who put a folder on the bench (`workbench_folders.added_by`).
enum FolderAddedBy: String, Equatable, Sendable {
    case owner
    case agentSuggestion = "agent_suggestion"
}

/// One folder as `workbench folder … --json` prints it.
struct FolderInfo: Decodable, Equatable {
    let id: Int64
    let path: String
    let name: String
    let position: Int
    /// It is `projects.folder_path`.
    let home: Bool
    /// Watchtower's hooks for this workbench are in it.
    let installed: Bool
    /// Taken off the bench.
    let removed: Bool
}

/// `workbench folder add|remove|locate --json`. A refusal is `ok == false`
/// with its `errorCode` (exit 0); `folder` names the folder it refers to
/// when there is one (`already_here`, `nested`). `install` is the install
/// (add, locate) or uninstall (remove) that runs after the write: its
/// failure never undoes the write (spec §7 row 2).
struct FolderResult: Decodable, Equatable {
    struct OtherBench: Decodable, Equatable {
        let id: Int64
        let name: String
    }

    struct Step: Decodable, Equatable {
        let ok: Bool
        let error: String
    }

    let ok: Bool
    /// "" on success; the raw code (a newer CLI may send one `code` does not know).
    let errorCode: String
    let error: String
    let folder: FolderInfo?
    /// `other_bench`: the workbench the folder is on.
    let otherBench: OtherBench?
    let install: Step?
    /// What a remove of the home folder left of its spare worktree, as plain
    /// sentences (empty when nothing stayed; an older CLI sends none).
    let notes: [String]

    /// The refusal's code when this build knows it.
    var code: WorkbenchRefusalCode? { WorkbenchRefusalCode(rawValue: errorCode) }

    /// Why it was refused, as the owner reads it (no `<code>:` prefix).
    var reason: String { WorkbenchRefusalCode.sentence(error, code: errorCode) }

    enum CodingKeys: String, CodingKey {
        case ok, error, folder, install, notes
        case errorCode = "error_code"
        case otherBench = "other_bench"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        ok = try c.decode(Bool.self, forKey: .ok)
        errorCode = try c.decodeIfPresent(String.self, forKey: .errorCode) ?? ""
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        folder = try c.decodeIfPresent(FolderInfo.self, forKey: .folder)
        otherBench = try c.decodeIfPresent(OtherBench.self, forKey: .otherBench)
        install = try c.decodeIfPresent(Step.self, forKey: .install)
        notes = try c.decodeIfPresent([String].self, forKey: .notes) ?? []
    }
}

/// The answer of a one-row CLI write that has nothing else to say
/// (`workbench folder quiet|decline`, `workbench message dismiss`): `ok`,
/// else the refusal's code and text.
struct WorkbenchCLIAck: Decodable, Equatable {
    let ok: Bool
    let errorCode: String
    let error: String

    var code: WorkbenchRefusalCode? { WorkbenchRefusalCode(rawValue: errorCode) }

    enum CodingKeys: String, CodingKey {
        case ok, error
        case errorCode = "error_code"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        ok = try c.decode(Bool.self, forKey: .ok)
        errorCode = try c.decodeIfPresent(String.self, forKey: .errorCode) ?? ""
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
    }
}

/// The bench's folders. The Desktop never writes `workbench_folders`,
/// `workbench_folder_declines` or `session_messages` itself: every change
/// goes through these verbs (Go is the writer, spec §7).
extension WorkbenchCLI {
    /// Puts `path` on the bench and installs Watchtower there.
    func folderAdd(workbenchID: Int64, path: String, addedBy: FolderAddedBy = .owner) async throws -> FolderResult {
        try await folderCall(["add", "--workbench", String(workbenchID), "--folder", path, "--added-by", addedBy.rawValue])
    }

    /// Takes the folder off the bench; only Watchtower's install in it is removed.
    func folderRemove(workbenchID: Int64, folderID: Int64) async throws -> FolderResult {
        try await folderCall(["remove", "--workbench", String(workbenchID), "--folder", String(folderID)])
    }

    /// Points a moved folder at its new path and reinstalls there.
    func folderLocate(workbenchID: Int64, folderID: Int64, to path: String) async throws -> FolderResult {
        try await folderCall(["locate", "--workbench", String(workbenchID), "--folder", String(folderID), "--to", path])
    }

    /// The bench's folders in position order.
    func folderList(workbenchID: Int64, withRemoved: Bool = false) async throws -> [FolderInfo] {
        var args = ["workbench", "folder", "list", "--workbench", String(workbenchID)]
        if withRemoved { args.append("--with-removed") }
        let data = try await runner.run(args: args + ["--json"])
        struct List: Decodable { let folders: [FolderInfo] }
        return try JSONDecoder().decode(List.self, from: data).folders
    }

    /// Not Now on a folder suggestion: the outside-bench hook stays quiet
    /// for `root` in `sessionID` (`session_outside_touches.quiet`).
    func folderQuiet(sessionID: Int64, root: String) async throws -> WorkbenchCLIAck {
        try await ack(["workbench", "folder", "quiet", "--session", String(sessionID), "--root", root])
    }

    /// Never for This Folder: the agent never suggests `path` for this bench again.
    func folderDecline(workbenchID: Int64, path: String) async throws -> WorkbenchCLIAck {
        try await ack(["workbench", "folder", "decline", "--workbench", String(workbenchID), "--folder", path])
    }

    /// Dismiss on the "agent message in the prompt" notice: sets the row's
    /// `prompt_cleared_at` where it is still unset.
    func messageDismiss(id: Int64) async throws -> WorkbenchCLIAck {
        try await ack(["workbench", "message", "dismiss", "--id", String(id)])
    }

    private func folderCall(_ verb: [String]) async throws -> FolderResult {
        let data = try await runner.run(args: ["workbench", "folder"] + verb + ["--json"])
        return try JSONDecoder().decode(FolderResult.self, from: data)
    }

    private func ack(_ args: [String]) async throws -> WorkbenchCLIAck {
        let data = try await runner.run(args: args + ["--json"])
        return try JSONDecoder().decode(WorkbenchCLIAck.self, from: data)
    }
}

/// Whether a bench folder's recipes (`.watchtower/automations/`) go to git
/// (#2596): read from git each time, never stored (spec D7).
enum FolderAutomationsState: String, Decodable, Equatable, Sendable {
    /// Nothing ignores the directory: recipes are committed.
    case git
    /// Watchtower's line in `.git/info/exclude` ignores it.
    case local
    /// Our line is there, but a negation un-ignores the directory.
    case overridden
    /// A rule that is not ours ignores it (`ignored_by`).
    case ignoredElsewhere = "ignored_elsewhere"
    case notGit = "not_git"
    /// A state a newer CLI sends.
    case unknown

    init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: raw) ?? .unknown
    }
}

/// The choice `--set` writes.
enum FolderAutomationsMode: String, Equatable, Sendable {
    case git, local
}

/// A recipe In Git would push to main, as `push_candidates` lists it.
struct FolderPushCandidate: Decodable, Equatable, Sendable {
    /// Absolute.
    let path: String
    let name: String
}

/// `workbench folder automations --json` on success.
struct FolderAutomations: Decodable, Equatable, Sendable {
    let folderID: Int64
    let state: FolderAutomationsState
    /// The deciding rule as `source:line:pattern` (`ignored_elsewhere`, `overridden`).
    let ignoredBy: String?
    /// Recipes git still tracks.
    let tracked: [String]
    /// Recipes whose removal is staged but not committed.
    let stagedRemoval: [String]
    /// Recipes git sees as untracked (In Git after a committed removal).
    let untracked: [String]
    /// A partial read the CLI still answered (e.g. no git binary).
    let warning: String?
    /// Recipes In Git would push to main: the owner is asked first.
    var pushCandidates: [FolderPushCandidate] = []
    /// Recipes this very call queued (`--push`); a read answers none.
    var queued: [String] = []
    /// The default branch's name; "main" when the CLI does not say.
    var mainBranch = "main"

    enum CodingKeys: String, CodingKey {
        case state, tracked, untracked, warning, queued
        case folderID = "folder_id"
        case ignoredBy = "ignored_by"
        case stagedRemoval = "staged_removal"
        case pushCandidates = "push_candidates"
        case mainBranch = "main_branch"
    }
}

extension FolderAutomations {
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let branch = try c.decodeIfPresent(String.self, forKey: .mainBranch) ?? ""
        self.init(
            folderID: try c.decode(Int64.self, forKey: .folderID),
            state: try c.decode(FolderAutomationsState.self, forKey: .state),
            ignoredBy: try c.decodeIfPresent(String.self, forKey: .ignoredBy),
            tracked: try c.decode([String].self, forKey: .tracked),
            stagedRemoval: try c.decode([String].self, forKey: .stagedRemoval),
            untracked: try c.decode([String].self, forKey: .untracked),
            warning: try c.decodeIfPresent(String.self, forKey: .warning),
            // An older CLI sends none of these.
            pushCandidates: try c.decodeIfPresent([FolderPushCandidate].self, forKey: .pushCandidates) ?? [],
            queued: try c.decodeIfPresent([String].self, forKey: .queued) ?? [],
            mainBranch: branch.isEmpty ? "main" : branch
        )
    }
}

/// `workbench folder automations` refused the call (`ok: false`, exit 0).
struct FolderAutomationsRefusal: LocalizedError, Equatable {
    /// The raw code, e.g. `not_found`, `not_git`, `ignored_elsewhere`,
    /// `not_ignored`, `not_applied`; the full list is in docs/features/workbench-folders.md.
    let code: String
    let error: String

    var errorDescription: String? { WorkbenchRefusalCode.sentence(error, code: code) }
}

extension WorkbenchCLI {
    /// Reads a bench folder's automations state; `set` first writes or drops
    /// Watchtower's exclude line, `untrack` first stages `git rm --cached`
    /// of the tracked recipes. Either way the answer is the state after it.
    /// `push`: the paths of the `pushCandidates` the owner agreed to put on main; Go takes
    /// them only with `set` `.git`.
    func folderAutomations(
        workbenchID: Int64,
        folderID: Int64,
        set: FolderAutomationsMode? = nil,
        untrack: Bool = false,
        push: [String] = []
    ) async throws -> FolderAutomations {
        var args = ["workbench", "folder", "automations", "--workbench", String(workbenchID), "--folder", String(folderID)]
        if let set { args += ["--set", set.rawValue] }
        if untrack { args.append("--untrack") }
        if set == .git { args += push.flatMap { ["--push", $0] } }
        let data = try await runner.run(args: args + ["--json"])
        /// A success carries no `ok`; a refusal carries `ok: false`.
        struct Envelope: Decodable {
            let ok: Bool
            let errorCode: String
            let error: String
            enum CodingKeys: String, CodingKey {
                case ok, error
                case errorCode = "error_code"
            }

            init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                ok = try c.decodeIfPresent(Bool.self, forKey: .ok) ?? true
                errorCode = try c.decodeIfPresent(String.self, forKey: .errorCode) ?? ""
                error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
            }
        }
        let envelope = try JSONDecoder().decode(Envelope.self, from: data)
        if !envelope.ok {
            throw FolderAutomationsRefusal(code: envelope.errorCode, error: envelope.error)
        }
        return try JSONDecoder().decode(FolderAutomations.self, from: data)
    }
}
