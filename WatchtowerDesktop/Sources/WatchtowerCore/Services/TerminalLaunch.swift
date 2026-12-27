import Foundation

/// How an embedded terminal starts (spec §6.2): the owner's own login shell,
/// so `PATH` and `claude`'s auth are exactly theirs. A Claude session `exec`s
/// `claude` in the folder with a session id the app chose, so it can be
/// resumed later. A first prompt (a fixed constant below, or a code question
/// handed over — spec 2026-10-02 §9.5) travels in `firstPromptEnv` and the
/// command names only the variable, read by `/bin/sh` whatever the login
/// shell, so no prompt text is ever parsed by a shell, and `env -u` drops
/// the variable before `claude` runs, so its
/// children never see it; `positionalPrompt` keeps a leading "-" from
/// being read as a flag.
package struct TerminalLaunch: Equatable, Sendable {
    /// `newAgent`'s `sessionID` is the id the app chose (Claude Code, always
    /// set) or nil (Codex mints its own, spec 2026-10-12 §5). `resumeAgent`
    /// reopens a stored id.
    package enum Mode: Equatable, Sendable {
        case newAgent(AgentKind, sessionID: String?, prompt: String?)
        case resumeAgent(AgentKind, sessionID: String)
        case shell
        /// The agent the mode launches; nil for a shell.
        package var agent: AgentKind? {
            switch self {
            case let .newAgent(agent, _, _), let .resumeAgent(agent, _): agent
            case .shell: nil
            }
        }

        var prompt: String? {
            if case let .newAgent(_, _, prompt) = self { return prompt }
            return nil
        }

        /// The new session's chosen id or the resumed one; nil for a shell
        /// and a new session of an agent that mints its own.
        var sessionID: String? {
            switch self {
            case let .newAgent(_, id, _): id
            case let .resumeAgent(_, id): id
            case .shell: nil
            }
        }

        var isResume: Bool {
            if case .resumeAgent = self { return true }
            return false
        }
    }

    /// Names the `terminal_sessions` row a `claude` process runs in, so the
    /// workbench's `SessionStart` hook (`watchtower workbench brief`) can store
    /// the conversation's new id after `/clear` or a resume (Go
    /// `terminalSessionEnv`, a dual path).
    package static let sessionRowEnv = "WATCHTOWER_TERMINAL_SESSION_ID"
    /// Names the automation run that started the session (AGENT-07): the
    /// CLI refuses owner-only writes under it (Go `RunEnvMarker`).
    package static let automationRunEnv = "WATCHTOWER_AUTOMATION_RUN_ID"
    /// A line for the owner that the start prints before the agent runs and
    /// then unsets (Go `harness.LaunchNoticeEnv`).
    package static let launchNoticeEnv = "WATCHTOWER_LAUNCH_NOTICE"
    /// Shell text `export NAME='value' …` of prepared session files that the
    /// start evaluates after the login profile and then unsets (Go
    /// `harness.LaunchExportsEnv`).
    package static let launchExportsEnv = "WATCHTOWER_LAUNCH_EXPORTS"
    /// Names the row a process was started for, so hooks another agent left
    /// in the folder do nothing when this one runs them (Go
    /// `sessionagent.ForeignHookRowEnv`).
    package static let foreignHookRowEnv = "WATCHTOWER_FOREIGN_HOOK_ROW"
    /// The first prompt of a new `claude` session.
    package static let firstPromptEnv = "WATCHTOWER_FIRST_PROMPT"

    /// The first session of a new workbench.
    package static let firstRunPrompt = "Set up this Watchtower workbench using the \(WorkbenchNames.skill) skill."

    package static let fallbackShell = "/bin/zsh"

    package let executable: String
    package private(set) var args: [String]
    package let currentDirectory: String
    /// `NAME=value` entries added to the terminal's environment.
    package var environment: [String] = []
    /// The `terminal_sessions` row the launch belongs to; the session host
    /// keys its sessions by it. Nil for a launch with no row.
    package let rowID: Int64?

    package init(
        executable: String,
        args: [String],
        currentDirectory: String,
        environment: [String] = [],
        rowID: Int64? = nil
    ) {
        self.executable = executable
        self.args = args
        self.currentDirectory = currentDirectory
        self.environment = environment
        self.rowID = rowID
    }

    /// Does not validate a session id: callers check
    /// `SessionAgent.isValidSessionID` first. The agent's own command comes from its session adapter
    /// (`SessionAgent.launchCommand`). `rowID` reaches an agent launch's
    /// environment as `sessionRowEnv`. An agent whose hooks arrive with its
    /// launch flags runs as `launch-args` resolved it (`launchArgs`); without
    /// one there is no binary to run, and the launch exits 127 (the agent's
    /// not-found line); `launchArgs.env` joins the terminal's environment as
    /// it is, last, never through a shell command. `automationRunID` reaches every agent launch, a resume
    /// included, as `automationRunEnv`; a shell never carries it, nor
    /// `originEnvironment` (the run's background AI admission,
    /// `TerminalSession.agentOriginEnvironment`; Go `Mode.OriginEnv`).
    package static func make(
        shell: String?,
        folder: String,
        mode: Mode,
        rowID: Int64? = nil,
        launchArgs: AgentLaunchArgs? = nil,
        setup: String? = nil,
        automationRunID: Int64? = nil,
        originEnvironment: [String] = []
    ) -> Self {
        let executable = shell.flatMap { $0.hasPrefix("/") ? $0 : nil } ?? fallbackShell
        guard let agent = mode.agent else {
            return Self(executable: executable, args: ["-l"], currentDirectory: folder, rowID: rowID)
        }
        let start = AgentStart(sessionID: mode.sessionID, prompt: mode.prompt, resume: mode.isResume, launchArgs: launchArgs)
        let command = agent.session.launchCommand(start)
        // The worktree setup command runs before a NEW agent start only
        // (never a resume or a plain shell), ahead of the agent's own command.
        let setupText = setup.flatMap { text in
            !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !start.resume && command.runs ? text : nil
        }
        var launch = Self(
            executable: executable,
            args: ["-l", "-c", (setupText == nil ? "" : setupPrefix) + command.command],
            currentDirectory: folder,
            rowID: rowID
        )
        if let rowID { launch.environment.append("\(sessionRowEnv)=\(rowID)") }
        launch.environment += command.environment
        if let prompt = command.prompt { launch.environment.append("\(firstPromptEnv)=\(prompt)") }
        if let setupText { launch.environment.append("\(setupCommandEnv)=\(setupText)") }
        if let automationRunID { launch.environment.append("\(automationRunEnv)=\(automationRunID)") }
        launch.environment += originEnvironment
        if command.runs { launch.environment += launchArgs?.env ?? [] }
        return launch
    }

    /// The owner's worktree setup command, verbatim (spec 2026-10-14): only
    /// `/bin/sh` ever parses it, from the environment. The variable stays in the
    /// agent's environment (the owner's own command; the existing `-c` string is
    /// kept unchanged by design).
    package static let setupCommandEnv = "WATCHTOWER_WORKTREE_SETUP"

    /// Prepended to a new agent start's login-shell command: a fixed literal
    /// with no backslash (so no dim escape) and only its own pair of single quotes, so every
    /// login shell (fish, nushell, csh) hands it to `/bin/sh` as is. The
    /// command runs in a subshell (an `exit` in it must not end the script, and
    /// its `cd`/`export` do not carry into the agent);
    /// a failure is reported and the agent starts anyway.
    package static let setupPrefix = "/bin/sh -c '"
        + "echo \"watchtower: running the worktree setup command…\"; "
        + "( eval \"$\(setupCommandEnv)\" ); s=$?; "
        + "[ \"$s\" -eq 0 ] || echo \"watchtower: the worktree setup command failed (exit $s); starting the agent anyway.\""
        + "'; "

    /// Carries the app's config file past the owner's profile; the command
    /// moves it into `WATCHTOWER_CONFIG_PATH` (Go `ConfigFileEnv`).
    package static let configFileEnv = "WATCHTOWER_SESSION_CONFIG_PATH"

    /// Takes the place of the leading `exec ` of an agent's command. Like
    /// `setupPrefix` it is a fixed literal every login shell hands to
    /// `/bin/sh` as is, so no shell ever parses the path; the agent's own
    /// words follow as arguments ("sh" is `$0`).
    private static let configFilePrefix = "exec /bin/sh -c '"
        + "\(Constants.configPathEnv)=\"$\(configFileEnv)\"; export \(Constants.configPathEnv); "
        + "unset \(configFileEnv); exec \"$@\""
        + "' sh "

    /// The launch with its agent, and all the agent starts, reading the
    /// config file at `path` (Go `Spec.WithConfigFile`, a dual path). It is
    /// set in the command, after the owner's profile has run: an `export`
    /// there wins over the environment the launch starts with. A shell and
    /// an agent with no binary are left as they are.
    package func withConfigFile(_ path: String) -> Self {
        guard !path.isEmpty, var command = args.last else { return self }
        let setup = command.hasPrefix(Self.setupPrefix) ? Self.setupPrefix : ""
        command.removeFirst(setup.count)
        let exec = "exec "
        guard command.hasPrefix(exec) else { return self }
        var launch = self
        launch.args[args.count - 1] = setup + Self.configFilePrefix + command.dropFirst(exec.count)
        launch.environment.append("\(Self.configFileEnv)=\(path)")
        return launch
    }

    /// The `/bin/sh` script a `launch_via_cli` agent's start runs, carried in
    /// the environment (the value predates the registry; Go's fixture pins it).
    package static let agentCommandEnv = "WATCHTOWER_CODEX_COMMAND"

    /// The login shell's command for a `launch_via_cli` agent: a fixed literal with no quote or
    /// backslash inside, so every login shell (fish and nushell too) passes
    /// it to `/bin/sh` as is; `/bin/sh` reads the script from
    /// `agentCommandEnv` and runs it, so only `/bin/sh` ever parses values.
    package static let agentCommandLauncher = "exec /bin/sh -c 'eval \"$\(agentCommandEnv)\"'"

    /// POSIX single quotes, with a `'` inside written `'\''` (for `/bin/sh`).
    package static func shellQuote(_ value: String) -> String {
        "'" + value.replacingOccurrences(of: "'", with: #"'\''"#) + "'"
    }

    /// `claude`'s usage documents no `--` before the prompt, so a prompt
    /// starting with "-" gets a leading space and is never read as a flag.
    /// The first scalar is checked, not the first character: "-" with a
    /// combining mark is one character, but an argv parser sees the dash
    /// (same as Go `positionalPrompt`).
    package static func positionalPrompt(_ prompt: String) -> String {
        prompt.unicodeScalars.first == "-" ? " " + prompt : prompt
    }

    /// Lowercase canonical UUID only, any version (Claude Code's v4, Codex's
    /// v7; same as Go's `uuidRe`): the format of every agent whose row names
    /// none (`SessionAgent.isValidSessionID`). The id is interpolated into a
    /// shell command, so nothing else may pass.
    package static func isValidSessionID(_ id: String) -> Bool {
        let scalars = Array(id.unicodeScalars)
        guard scalars.count == 36 else { return false }
        return scalars.enumerated().allSatisfy { index, scalar in
            if [8, 13, 18, 23].contains(index) { return scalar == "-" }
            return ("0"..."9").contains(scalar) || ("a"..."f").contains(scalar)
        }
    }

    package static func workOnTargetPrompt(targetID: Int64) -> String {
        "Work on target #\(targetID) using the \(WorkbenchNames.skill) skill."
    }

    /// "Work on it" on a target with sub-targets (spec 2026-10-08): the skill's
    /// "Working a group" section keys on this wording.
    package static func workOnGroupPrompt(targetID: Int64) -> String {
        "Work on group #\(targetID) using the \(WorkbenchNames.skill) skill."
    }

    /// The first prompt of a Work on It session: the group wording when the
    /// target has sub-targets and the folder's skill knows that wording
    /// (`skillKnowsGroups`, board #476). A skill without it — the old one, a
    /// version before the group rules, an owner's copy that dropped them —
    /// gets the target wording, as before the group prompt existed.
    package static func workOnPrompt(targetID: Int64, isGroup: Bool, skillKnowsGroups: Bool) -> String {
        isGroup && skillKnowsGroups ? workOnGroupPrompt(targetID: targetID) : workOnTargetPrompt(targetID: targetID)
    }

    /// How many findings the drift-fix prompt lists; the session runs
    /// `workbench check` itself, so the list is only a head start.
    package static let driftFixPromptLimit = 20

    /// The first prompt of a board drift Fix session (spec 2026-10-20 §4):
    /// the agent re-runs the check, then writes the board as each finding
    /// says. One finding gives the same shape with one entry.
    package static func driftFixPrompt(workbenchID: Int64, findings: [WorkbenchDriftFinding]) -> String {
        let listed = findings.prefix(driftFixPromptLimit).map { finding in
            let label = finding.kindLabel
            return "#\(finding.targetID) \(label.prefix(1).lowercased())\(label.dropFirst())"
        }
        var list = listed.joined(separator: "; ")
        if findings.count > driftFixPromptLimit { list += "; and \(findings.count - driftFixPromptLimit) more" }
        return "Fix the board drift using the \(WorkbenchNames.skill) skill: run "
            + "`watchtower workbench check --workbench \(workbenchID)`, then update the board as each finding says. "
            + "Findings now: \(list)."
    }

    /// Follows a session's brief when the owner asked for a plan first (a
    /// start from the phone, mobile POC spec §6.5).
    package static let planFirstSuffix =
        "Plan first: put the plan on the board, then ask me with ask_owner before you change any code."

    /// The terminal pane's line after the session ends. 127 is the shell's
    /// "command not found": `exec claude` found no `claude` on the login
    /// shell's PATH, which a bare exit code would not tell the owner. For
    /// Codex it also names a `launch-args` that found no `codex`. A run that
    /// ended without the record of its start (`recorded` false) never ran its
    /// agent, whatever its code. A shell (`agent` nil) names no agent.
    package static func exitMessage(code: Int32?, agent: AgentKind?, recorded: Bool = true) -> String {
        guard let agent else {
            switch code {
            case 127?: return "The shell found no command to run (code 127)."
            case let code?: return "The session exited (code \(code))."
            case nil: return "The session exited."
            }
        }
        if !recorded {
            return "\(agent.displayName) did not start: \(GoSessionStartContract.runNotMarkedReason). Start it again."
        }
        return switch code {
        case 127?: agent.session.notFoundMessage
        case let code?: "\(agent.displayName) exited (code \(code))."
        case nil: "\(agent.displayName) exited."
        }
    }
}

/// The session a start is resolved for: its `terminal_sessions` row (saved
/// before the call) and, for an agent launched per session
/// (`AgentRow.perSessionLaunch`), its agent session id and what the launch's
/// environment says about its automation run.
package struct AgentLaunchSession: Equatable, Sendable {
    /// Nil for an agent whose launch is the same for every session.
    package let sessionID: String?
    package let rowID: Int64
    /// The run that started the session; nil for none.
    package let automationRunID: Int64?
    /// The session's agent carries the background AI origin
    /// (`TerminalSession.agentOriginEnvironment` is not empty).
    package let isBackground: Bool

    package init(sessionID: String? = nil, rowID: Int64, automationRunID: Int64? = nil, isBackground: Bool = false) {
        self.sessionID = sessionID
        self.rowID = rowID
        self.automationRunID = automationRunID
        self.isBackground = isBackground
    }

    /// The `launch-args` flags; `--automation-run` and `--origin` are left
    /// out for a session without a run and for the owner's.
    package var arguments: [String] {
        var args = (sessionID.map { ["--session", $0] } ?? []) + ["--row", String(rowID)]
        if let automationRunID { args += ["--automation-run", String(automationRunID)] }
        if isBackground { args += ["--origin", "background"] }
        return args
    }
}

/// `watchtower workbench launch-args --agent <id> --workbench N --json`
/// (spec 2026-10-12 §4.2), for a `launch_via_cli` agent: its binary, the folder to put ahead of
/// `PATH` (its own, so an nvm install finds `node`), and the argv elements
/// that follow the binary (the update-check, MCP and hook
/// overrides), each one raw. `sessionFlag` and `promptFlag` are the flags the
/// session id (a new session's and a resumed one's alike) and the first
/// prompt go behind; without a session flag the start is
/// `[resume <id>] [-- <prompt>]`. `env` is the environment the session's
/// prepared files need (Go `harness.LaunchArgs`).
package struct AgentLaunchArgs: Decodable, Equatable, Sendable {
    package let binary: String
    package let pathPrepend: String
    package let args: [String]
    package let sessionFlag: String
    package let promptFlag: String
    /// What the owner should know about this start (the agent's hooks could
    /// not be installed, say); nil when nothing.
    package let notice: String?
    /// `NAME=value` entries the agent must start with, over what the login
    /// shell's profile sets (its home folder, its prepared files; never a secret).
    package let env: [String]
    /// The agent never created this session, so it starts with its id: there
    /// is nothing to resume.
    package let neverRan: Bool
    /// Watchman covers the row, or it already holds an unsent first prompt:
    /// the first prompt goes to `terminal_sessions.held_prompt`, never into
    /// the arguments (`HeldPromptLaunch`).
    package let holdPrompt: Bool

    package init(
        binary: String,
        pathPrepend: String,
        args: [String],
        sessionFlag: String = "",
        promptFlag: String = "",
        notice: String? = nil,
        env: [String] = [],
        neverRan: Bool = false,
        holdPrompt: Bool = false
    ) {
        self.binary = binary
        self.pathPrepend = pathPrepend
        self.args = args
        self.sessionFlag = sessionFlag
        self.promptFlag = promptFlag
        self.notice = notice
        self.env = env
        self.neverRan = neverRan
        self.holdPrompt = holdPrompt
    }

    /// Everything after `args` may be missing: the CLI leaves out what it has
    /// nothing to say about, and an older one does not know it.
    package init(from decoder: any Decoder) throws {
        let keys = try decoder.container(keyedBy: CodingKeys.self)
        self.init(
            binary: try keys.decode(String.self, forKey: .binary),
            pathPrepend: try keys.decode(String.self, forKey: .pathPrepend),
            args: try keys.decode([String].self, forKey: .args),
            sessionFlag: try keys.decodeIfPresent(String.self, forKey: .sessionFlag) ?? "",
            promptFlag: try keys.decodeIfPresent(String.self, forKey: .promptFlag) ?? "",
            notice: try keys.decodeIfPresent(String.self, forKey: .notice),
            env: try keys.decodeIfPresent([String].self, forKey: .env) ?? [],
            neverRan: try keys.decodeIfPresent(Bool.self, forKey: .neverRan) ?? false,
            holdPrompt: try keys.decodeIfPresent(Bool.self, forKey: .holdPrompt) ?? false
        )
    }

    enum CodingKeys: String, CodingKey {
        case binary, args, notice, env
        case pathPrepend = "path_prepend"
        case sessionFlag = "session_flag"
        case promptFlag = "prompt_flag"
        case neverRan = "never_ran"
        case holdPrompt = "hold_prompt"
    }
}
