import Foundation

/// The one session adapter: everything kind-dependent read off the agent's
/// registry row (`AgentRow`), never off its id. A kind no session row has
/// gets an inert adapter: no capabilities, a start that never runs, its
/// label "unknown agent <id>" (spec P1: never run as Claude Code).
package struct DataSessionAgent: SessionAgent {
    package let kind: AgentKind
    /// The kind's session row; nil for an unknown agent.
    package let row: AgentRow?

    package init(kind: AgentKind, row: AgentRow?) {
        self.kind = kind
        self.row = row?.session == nil ? nil : row
    }

    package var subscriptionUsage: SubscriptionUsagePolicy { SubscriptionUsagePolicy(row: row, id: kind.rawValue) }

    /// The session host reports a permission dialog on the terminal's
    /// screen for an agent whose row words one.
    package var reportsTerminalPermissionPrompt: Bool { !(row?.copy.permissionPrompt.isEmpty ?? true) }

    package var caps: AgentSessionCaps {
        guard let caps = row?.caps.session else { return .none }
        return AgentSessionCaps(
            midturnInput: caps["midturn_input"], phoneInput: caps["phone_input"],
            permissionWait: caps["permission_wait"], idleSignal: caps["idle_signal"], elicitation: caps["elicitation"],
            rolloutWatch: caps.failureSignal == "pull" || caps.interruptSignal == "pull",
            pullEndsApproval: caps.interruptSignal == "pull" && caps.failureSignal != "pull", launchHooks: caps["launch_hooks"],
            appSessionID: caps["app_session_id"], analyticsContext: caps["analytics_context"],
            startPrompts: caps["start_prompts"]
        )
    }

    package var wireAgent: String { row?.wireAgent ?? "" }

    package var inputProfile: AgentInputProfile {
        guard let input = row?.session?.input else { return .unidentified }
        return AgentInputProfile(input: input)
    }

    package var notFoundMessage: String { row?.copy.notInstalled ?? AgentKind.unknownLabel(kind.rawValue) }

    package var notFoundReason: String { row?.copy.notFoundReason ?? "" }

    /// A `launch_via_cli` row runs what `workbench launch-args` resolved
    /// (`TerminalLaunch.agentCommandEnv`); without a resolution there is no
    /// binary to run and the start exits 127 (`TerminalCenter.start` refuses
    /// such a launch first). Any other row runs its recipe, from whatever
    /// registry snapshot is current (the bundled one included), with no CLI
    /// call. An unknown agent never runs.
    package func launchCommand(_ start: AgentStart) -> AgentLaunchCommand {
        guard let row else { return AgentLaunchCommand(command: "exit 127", prompt: start.newPrompt, runs: false) }
        if row.caps.launchViaCLI {
            guard let args = start.launchArgs else {
                return AgentLaunchCommand(command: "exit 127", prompt: start.newPrompt, runs: false)
            }
            let script = row.perSessionLaunch ? Self.perSessionScript(args, start: start) : Self.script(args, start: start)
            // `TerminalLaunch.make` puts the answer's `env` into the host's own
            // environment of the run too, as Go's start does: the session feed
            // reads the agent's home from there.
            return AgentLaunchCommand(
                command: TerminalLaunch.agentCommandLauncher,
                environment: ["\(TerminalLaunch.agentCommandEnv)=\(script)"],
                // Behind a flag a prompt starting with "-" would read as another.
                prompt: args.sessionFlag.isEmpty ? start.newPrompt : start.newPrompt.map(TerminalLaunch.positionalPrompt),
                runs: true
            )
        }
        guard let recipe = row.launch, !recipe.binary.isEmpty else {
            return AgentLaunchCommand(command: "exit 127", prompt: start.newPrompt, runs: false)
        }
        return Self.recipeCommand(recipe, start: start)
    }

    /// The recipe's start: `exec <binary> <args>` with `{session_id}`, or
    /// `<resume_args>` with `{resume_id}` for a resume. A "positional" first
    /// prompt travels in `TerminalLaunch.firstPromptEnv`: `/bin/sh` reads the
    /// variable (the login shell only runs a single-quoted literal, so one
    /// whose `$VAR` is not POSIX — nushell's `$env.VAR` — or that quotes
    /// differently — csh — still passes the prompt as one argument), and
    /// `env -u` keeps it out of everything the agent runs. The binary is
    /// looked up on the login shell's PATH, so the start always runs.
    static func recipeCommand(_ recipe: AgentRow.Launch, start: AgentStart) -> AgentLaunchCommand {
        let id = start.sessionID ?? ""
        let fill = { (arg: String) in
            shellWord(arg.replacingOccurrences(of: "{session_id}", with: id).replacingOccurrences(of: "{resume_id}", with: id))
        }
        let binary = shellWord(recipe.binary)
        if start.resume {
            return AgentLaunchCommand(command: (["exec", binary] + recipe.resumeArgs.map(fill)).joined(separator: " "), runs: true)
        }
        let words = ([binary] + recipe.args.map(fill)).joined(separator: " ")
        guard let prompt = start.prompt, recipe.prompt == AgentRow.promptPositional else {
            return AgentLaunchCommand(command: "exec \(words)", runs: true)
        }
        let env = TerminalLaunch.firstPromptEnv
        return AgentLaunchCommand(
            command: "exec /bin/sh -c " + TerminalLaunch.shellQuote("exec env -u \(env) \(words) \"$\(env)\""),
            prompt: TerminalLaunch.positionalPrompt(prompt),
            runs: true
        )
    }

    /// `word` as written when the shell reads it as one plain word, else
    /// single-quoted.
    static func shellWord(_ word: String) -> String {
        let plain = !word.isEmpty && word.unicodeScalars.allSatisfy {
            CharacterSet.alphanumerics.contains($0) && $0.isASCII || "_@%+=:,./-".unicodeScalars.contains($0)
        }
        return plain ? word : TerminalLaunch.shellQuote(word)
    }

    /// The `launch-args` script (spec 2026-10-12 §7): `<binary> <launch-args…>
    /// [resume '<id>'] [-- "$PROMPT"]`, every value single-quoted, with
    /// `path_prepend` ahead of `PATH` so an nvm-installed binary finds its
    /// `node`. Nothing follows `resume <id>` but `--` and the prompt: a `-c`
    /// after the subcommand would replace every root `-c` (the hooks and the
    /// MCP server). The prompt is read from the environment, after `--`, so
    /// one starting with "-" is no flag. `env -u` drops both variables before
    /// the agent runs.
    static func script(_ launch: AgentLaunchArgs, start: AgentStart) -> String {
        guard launch.sessionFlag.isEmpty else { return flagScript(launch, start: start) }
        let quote = TerminalLaunch.shellQuote
        var words = ["exec", "env", "-u", TerminalLaunch.firstPromptEnv, "-u", TerminalLaunch.agentCommandEnv,
                     quote(launch.binary)] + launch.args.map(quote)
        if start.resume, let id = start.sessionID { words += ["resume", quote(id)] }
        if start.newPrompt != nil { words += ["--", "\"$\(TerminalLaunch.firstPromptEnv)\""] }
        return pathPrefix(launch) + words.joined(separator: " ")
    }

    /// `script` for launch arguments with a session flag: `<binary>
    /// <launch-args…> <session flag> '<id>' [<prompt flag> "$PROMPT "]`, a new
    /// session and a resume alike, the flag left out without an id (an agent
    /// that mints its own), after the prepared files' notice line, if
    /// any (`TerminalLaunch.launchNoticeEnv`), and their exports, evaluated
    /// after the login profile so it cannot replace them
    /// (`TerminalLaunch.launchExportsEnv`).
    private static func flagScript(_ launch: AgentLaunchArgs, start: AgentStart) -> String {
        let quote = TerminalLaunch.shellQuote
        let notice = "\"$\(TerminalLaunch.launchNoticeEnv)\""
        var words = ["exec", "env", "-u", TerminalLaunch.firstPromptEnv, "-u", TerminalLaunch.agentCommandEnv,
                     "-u", TerminalLaunch.launchNoticeEnv, "-u", TerminalLaunch.launchExportsEnv,
                     quote(launch.binary)] + launch.args.map(quote)
        if let id = start.sessionID, !id.isEmpty { words += [quote(launch.sessionFlag), quote(id)] }
        if start.newPrompt != nil {
            // The space closes a list a short "/word" or a last "@word" opens,
            // which would take the Return; an empty prompt stays empty. As Go's
            // `FlagLaunchCommand` (internal/sessionagent/launch.go).
            let env = TerminalLaunch.firstPromptEnv
            words += [quote(launch.promptFlag), "\"${\(env):+$\(env) }\""]
        }
        return "[ -z \(notice) ] || printf '%s\\n' \(notice); eval \"$\(TerminalLaunch.launchExportsEnv)\"; "
            + pathPrefix(launch) + words.joined(separator: " ")
    }

    package func isValidSessionID(_ id: String) -> Bool {
        guard let format = row?.session?.sessionID else { return TerminalLaunch.isValidSessionID(id) }
        return format.isValid(id)
    }

    package func newSessionID() -> String {
        row?.session?.sessionID?.newID() ?? UUID().uuidString.lowercased()
    }

    private static func pathPrefix(_ launch: AgentLaunchArgs) -> String {
        launch.pathPrepend.isEmpty ? "" : "PATH=\(TerminalLaunch.shellQuote(launch.pathPrepend)):\"$PATH\" "
    }

    /// The `launch-args` script of an agent started per session
    /// (`AgentRow.perSessionLaunch`), byte for byte as Go's `LaunchCommand`
    /// (internal/harness/copilot/launch.go) writes it: `<binary> --session-id
    /// '<id>' <launch-args…> [--interactive="$PROMPT"]`, or `--resume '<id>'`
    /// and no prompt. The prompt is the option's own value, so one starting
    /// with "-" is no flag. `foreignHookRowEnv` names the row the process was
    /// started with: the hooks of another agent that this one runs from the
    /// folder then do nothing. `launch.env` is set here too, after the login
    /// shell's profile, so it wins over what the profile exports.
    static func perSessionScript(_ launch: AgentLaunchArgs, start: AgentStart) -> String {
        let quote = TerminalLaunch.shellQuote
        var words = ["exec", "env", "-u", TerminalLaunch.firstPromptEnv, "-u", TerminalLaunch.agentCommandEnv,
                     "\(TerminalLaunch.foreignHookRowEnv)=\"$\(TerminalLaunch.sessionRowEnv)\""]
            + (launch.env + [launch.binary, start.resume ? "--resume" : "--session-id", start.sessionID ?? ""] + launch.args).map(quote)
        if start.newPrompt != nil { words.append("\"--interactive=$\(TerminalLaunch.firstPromptEnv)\"") }
        return pathPrefix(launch) + words.joined(separator: " ")
    }

    /// The row's own lookup: "session_file" by id alone, "rollout" and
    /// "session_state" by the stored path and the home, "stored_path" by that
    /// path alone; any other (or an unknown agent) finds none.
    package func transcriptExists(id: String, storedPath: String?, home: URL?, in lookups: AgentTranscriptLookups) throws -> Bool {
        switch row?.session?.transcriptLookup {
        case AgentRow.lookupSessionFile: lookups.sessionFile(id)
        case AgentRow.lookupRollout: try lookups.rollout(id, storedPath, home)
        case AgentRow.lookupSessionState: lookups.sessionState(id, storedPath, home)
        case AgentRow.lookupStoredPath: Self.mayBeThere(storedPath)
        default: false
        }
    }

    package var looksUpTranscripts: Bool {
        switch row?.session?.transcriptLookup {
        case AgentRow.lookupSessionFile, AgentRow.lookupRollout, AgentRow.lookupSessionState, AgentRow.lookupStoredPath: true
        default: false
        }
    }

    package var looksUpStoredPathAlone: Bool { row?.session?.transcriptLookup == AgentRow.lookupStoredPath }

    /// Whether the stored transcript may be there: only a path that is
    /// certainly gone is not, so a file that could not be looked at keeps its
    /// conversation. Go's `fileGone` (internal/sessionstart/fresh.go).
    private static func mayBeThere(_ storedPath: String?) -> Bool {
        guard let storedPath, !storedPath.isEmpty else { return false }
        var info = stat()
        return stat(storedPath, &info) == 0 || (errno != ENOENT && errno != ENOTDIR)
    }

    /// A rollout's home (`$CODEX_HOME` when absolute, else `~/.codex`,
    /// `CodexRollout.home`) or a session-state agent's
    /// (`SessionStateTranscript.home`); a session-file lookup finds its folder itself,
    /// and a stored-path lookup needs none.
    package func transcriptHome(environment: [String: String]) -> URL? {
        switch row?.session?.transcriptLookup {
        case AgentRow.lookupRollout: CodexRollout.home(environment: environment)
        case AgentRow.lookupSessionState: SessionStateTranscript.home(environment: environment)
        default: nil
        }
    }

    package var setup: AgentSetup { AgentSetup(row: row) }
}

extension AgentRow {
    /// `launch.prompt`: the first prompt is the last argument.
    static let promptPositional = "positional"
    /// `session.transcript_lookup` values.
    package static let lookupSessionFile = "session_file"
    static let lookupRollout = "rollout"
    static let lookupSessionState = "session_state"
    static let lookupStoredPath = "stored_path"

    /// `launch-args` resolves the start for one session, so it needs the
    /// session's id and row: the CLI launches the agent and the app chooses
    /// its session id (Go `harness.PerSessionLaunch`). Not a row that prepares
    /// its sessions' files (`caps.preparesSession`): its flags are the same for
    /// every session, and `launch-args` needs only the row.
    package var perSessionLaunch: Bool {
        caps.launchViaCLI && caps.session?["app_session_id"] == true && !caps.preparesSession
    }
}

extension AgentInputProfile {
    /// A row's composer keys and pauses.
    init(input: AgentRow.Input) {
        self.init(
            submit: Array(input.submit.utf8), newline: input.newline.map { Array($0.utf8) },
            pasteSettle: .milliseconds(input.pasteSettleMS), submitSettle: .milliseconds(input.settleMS),
            exactDraft: input.exactDraft
        )
    }
}

extension AgentSetup {
    /// Onboarding's data for a row; empty for an unknown agent.
    init(row: AgentRow?) {
        let setup = row?.setup
        let help = setup?.loginHelp
        self.init(
            productName: row?.productName ?? "",
            installCommand: setup?.installCommand ?? "",
            signInArguments: Array((setup?.loginArgv ?? []).dropFirst()),
            loginHelpArguments: Array((help?.argv ?? []).dropFirst()),
            loginHelp: help?.indentedRow.map(LoginHelpMarker.indentedRow) ?? .text(help?.text ?? ""),
            signInNote: setup?.loginNote ?? "",
            installDocsURL: row?.docsURL ?? "",
            pathKey: setup?.pathKey ?? "",
            nativeRoots: row?.session?.pathProbeDirs ?? [],
            updates: Dictionary(uniqueKeysWithValues: (setup?.updates ?? [:]).compactMap { key, update in
                guard let kind = OnboardingAgentChoice.InstallKind(registryKey: key) else { return nil }
                if let args = update.args { return (kind, AgentUpdate.runExecutable(args)) }
                return update.command.map { (kind, AgentUpdate.literal($0)) }
            })
        )
    }
}

extension OnboardingAgentChoice.InstallKind {
    /// The registry's install kind key (`setup.updates`).
    init?(registryKey: String) {
        switch registryKey {
        case "native": self = .native
        case "brew_cask": self = .homebrewCask
        case "brew_formula": self = .homebrewFormula
        case "npm": self = .npm
        default: return nil
        }
    }
}

extension SubscriptionUsagePolicy {
    /// The plan-usage contract of row `id`; a row without one reads as an
    /// empty compact card titled by the id.
    init(row: AgentRow?, id: String) {
        let usage = row?.planUsage
        let messages = usage?.messages
        self.init(
            title: usage.map(\.title).flatMap { $0.isEmpty ? nil : $0 } ?? id,
            storage: usage?.storage == "identity_scoped" ? .identityScoped : .legacy,
            defaultQuotaBucket: usage?.defaultBucket,
            layout: usage?.layout == "grouped" ? .grouped : .compact,
            tint: row?.tint ?? "",
            icon: row?.icon ?? "",
            suppliesSurfaceBreakdown: usage?.surfaceBreakdown ?? false,
            sendsNotifications: usage?.notify ?? false,
            isOptional: usage?.isOptional ?? false,
            messages: SubscriptionUsageMessages(
                cliMissing: messages?.cliMissing ?? "", unsupportedCLI: messages?.unsupportedCLI ?? "",
                noCredentials: messages?.noCredentials ?? "", unsupportedAuth: messages?.unsupportedAuth ?? "",
                cloudProviders: messages?.cloudProviders ?? [:]
            )
        )
    }
}
