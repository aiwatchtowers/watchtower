import Foundation

/// One harness row of `watchtower agents --json` (`v: 1`, spec
/// 2026-12-13-harness-modules-design "Data to Swift"): everything the app
/// knows of an agent comes from here, never from its id. Decoding is
/// tolerant: a key the row lacks, or one of a type this build does not read,
/// takes its empty value (`AgentRegistry` first fills missing keys from the
/// bundled row of the same id), and a key this build does not know is
/// ignored.
package struct AgentRow: Decodable, Equatable, Sendable {
    package var id: String
    package var label: String
    package var displayName: String
    package var productName: String
    package var tag: String
    package var icon: String
    package var tint: String
    package var docsURL: String
    package var wireAgent: String
    package var roles: Roles
    package var caps: Caps
    package var setup: Setup
    /// The workbench session data; nil for a row without the session role.
    package var session: Session?
    /// The start recipe; nil for a row that has none (`caps.launchViaCLI`
    /// resolves its start through `workbench launch-args`).
    package var launch: Launch?
    package var planUsage: PlanUsage
    package var copy: Copy
    /// A stored tool name → its neutral class (`connector_call`, …).
    package var toolClasses: [String: String]
    /// The assistant-connectors section's data; nil unless the row's caps
    /// carry `assistant_connectors`.
    package var connectors: AssistantConnectorsCopy?

    /// Why a session of this agent cannot be started yet (Go's
    /// `harness.LaunchPending`); "" for one that can, and for a row without
    /// the key.
    package var launchPending: String

    /// The row's agent kind.
    package var kind: AgentKind { AgentKind(registryID: id) }

    package struct Roles: Decodable, Equatable, Sendable {
        package var session: Bool = false
        package var llm: Bool = false

        init() {}

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            session = c.value("session", false)
            llm = c.value("llm", false)
        }
    }

    package struct Caps: Decodable, Equatable, Sendable {
        /// The session capability row; nil for a row without the session role.
        package var session: SessionCaps?
        /// The start is resolved per start by `workbench launch-args --agent <id>`.
        package var launchViaCLI: Bool = false
        package var assistantConnectors: Bool = false
        package var quota: Bool = false
        /// The provider that stands in for this one at its limit (`llm.reserve_peer`);
        /// empty for one without a stand-in, and for a row without the llm role.
        package var reservePeer: String = ""
        /// Nothing checks its tool calls against Watchman's limits yet:
        /// Watchman takes no session of it (Go's `harness.Caps.Unguarded`);
        /// a row that does not say reads as unguarded, as in the Kit.
        package var unguarded: Bool = true
        /// `launch-args` writes files for one session, and the session's run
        /// records its own start (Go's `harness.SessionPreparer`).
        package var preparesSession: Bool = false
        /// A plugin of ours, loaded into each session, runs its hooks (Go's
        /// `harness.Caps.HookPlugin`).
        package var hookPlugin: Bool = false
        /// Its hooks report each tool call's start and end, so a Return waits
        /// while one is open (Go's `harness.ToolCallReporter`).
        package var reportsToolCalls: Bool = false

        init() {}

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            session = c.optional("session")
            launchViaCLI = c.value("launch_via_cli", false)
            assistantConnectors = c.value("assistant_connectors", false)
            quota = c.value("quota", false)
            reservePeer = (c.optional("llm") as Provider?)?.reservePeer ?? ""
            unguarded = c.value("unguarded", true)
            preparesSession = c.value("prepares_session", false)
            hookPlugin = c.value("hook_plugin", false)
            reportsToolCalls = c.value("reports_tool_calls", false)
        }

        private struct Provider: Decodable {
            var reservePeer: String

            init(from decoder: Decoder) throws {
                reservePeer = try decoder.container(keyedBy: AnyKey.self).value("reserve_peer", "")
            }
        }
    }

    /// Go's `sessionagent.Caps`: the boolean caps by their JSON key, plus the
    /// signals and the hook events.
    package struct SessionCaps: Decodable, Equatable, Sendable {
        package var stateEvents: [String]
        /// "hook" or "pull" (a failed turn is read from the transcript).
        package var failureSignal: String
        package var interruptSignal: String
        package var flags: [String: Bool]

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            stateEvents = c.value("state_events", [])
            failureSignal = c.value("failure_signal", "")
            interruptSignal = c.value("interrupt_signal", "")
            var flags: [String: Bool] = [:]
            for key in c.allKeys {
                if let flag = try? c.decode(Bool.self, forKey: key) { flags[key.stringValue] = flag }
            }
            self.flags = flags
        }

        package subscript(_ key: String) -> Bool { flags[key] ?? false }
    }

    package struct Setup: Decodable, Equatable, Sendable {
        /// The vendor's install script (`install.native`).
        package var installNative: String?
        /// The Homebrew cask (`install.brew_cask`) and the npm package
        /// (`install.npm`) of an agent installed that way.
        package var installBrewCask: String?
        package var installNPM: String?
        /// The sign-in, executable first (`login.argv`).
        package var loginArgv: [String] = []
        /// The config key a manually picked executable is saved under
        /// (`agents.<id>.path`); empty for an agent without one.
        package var pathKey: String = ""
        /// The top-level key that held the path before `agents.<id>.path`
        /// (`legacy_path_key`): read only when `pathKey` is absent, never
        /// written or removed. Empty for an agent that never had one.
        package var legacyPathKey: String = ""
        package var loginHelp: LoginHelp?
        /// The line above the sign-in terminal while the sign-in runs;
        /// empty is the browser line.
        package var loginNote: String = ""
        /// The update per install kind key (`native`, `brew_cask`, `npm`, …).
        package var updates: [String: Update] = [:]

        init() {}

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            let install = c.optional("install") as Install?
            installNative = install?.native
            installBrewCask = install?.brewCask
            installNPM = install?.npm
            loginArgv = (c.optional("login") as Login?)?.argv ?? []
            pathKey = c.value("path_key", "")
            legacyPathKey = c.value("legacy_path_key", "")
            loginHelp = c.optional("login_help")
            loginNote = c.value("login_note", "")
            updates = c.value("updates", [:])
        }

        /// The install shown to the owner: the vendor's own script, else
        /// Homebrew, else npm; empty when the row names none.
        package var installCommand: String {
            if let installNative { return installNative }
            if let installBrewCask { return "brew install \(installBrewCask)" }
            return installNPM.map { "npm install -g \($0)" } ?? ""
        }

        private struct Install: Decodable {
            var native: String?
            var brewCask: String?
            var npm: String?

            private enum CodingKeys: String, CodingKey {
                case native, npm
                case brewCask = "brew_cask"
            }
        }
        private struct Login: Decodable { var argv: [String]? }
    }

    /// The help probe and what in its text marks the sign-in command.
    package struct LoginHelp: Decodable, Equatable, Sendable {
        package var argv: [String]
        package var indentedRow: String?
        package var text: String?

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            argv = c.value("argv", [])
            indentedRow = c.optional("indented_row")
            text = c.optional("text")
        }
    }

    /// One install kind's update: `args` after the located executable, or a
    /// `command` run as written.
    package struct Update: Decodable, Equatable, Sendable {
        package var args: [String]?
        package var command: String?
    }

    package struct Session: Decodable, Equatable, Sendable {
        package var input: Input
        /// How a transcript is found: "session_file" (by id) or "rollout"
        /// (by the stored path, under the transcript home).
        package var transcriptLookup: String
        package var worktreeDir: String
        package var settingsDirs: [String]
        package var envScrub: [String]
        /// Folders, relative to the home folder, that the vendor's installer owns.
        package var pathProbeDirs: [String]
        /// The agent's session id format; nil is a lowercase canonical UUID.
        package var sessionID: SessionIDFormat?

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            input = c.optional("input") ?? Input()
            transcriptLookup = c.value("transcript_lookup", "")
            worktreeDir = c.value("worktree_dir", "")
            settingsDirs = c.value("settings_dirs", [])
            envScrub = c.value("env_scrub", [])
            pathProbeDirs = c.value("path_probe_dirs", [])
            sessionID = c.optional("session_id")
        }
    }

    /// A session id of `prefix` and exactly `random` characters of 0-9A-Za-z
    /// (Go `harness.SessionIDFormat`).
    package struct SessionIDFormat: Decodable, Equatable, Sendable {
        package var prefix: String
        package var random: Int

        private static let alphabet = Array("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz".unicodeScalars)

        /// Checked by scalar: a letter with a combining mark is no letter.
        package func isValid(_ id: String) -> Bool {
            let scalars = Array(id.unicodeScalars), start = Array(prefix.unicodeScalars)
            return random > 0 && scalars.count == start.count + random && scalars.starts(with: start)
                && scalars.dropFirst(start.count).allSatisfy(Self.alphabet.contains)
        }

        package func newID() -> String {
            var id = prefix
            for _ in 0..<max(random, 0) { id.unicodeScalars.append(Self.alphabet[Int.random(in: Self.alphabet.indices)]) }
            return id
        }
    }

    package struct Input: Decodable, Equatable, Sendable {
        package var submit = ""
        package var newline: String?
        package var settleMS = 0
        package var exactDraft = false
        package var pasteSettleMS = 0

        init() {}

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            submit = c.value("submit", "")
            newline = c.optional("newline")
            settleMS = c.value("settle_ms", 0)
            exactDraft = c.value("exact_draft", false)
            pasteSettleMS = c.value("paste_settle_ms", 0)
        }
    }

    /// The start recipe: `binary` and `args` with `{session_id}`, a resume's
    /// `resume_args` with `{resume_id}`; `prompt` "positional" passes a first
    /// prompt as the last argument.
    package struct Launch: Decodable, Equatable, Sendable {
        package var binary: String
        package var args: [String]
        package var resumeArgs: [String]
        package var prompt: String

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            binary = c.value("binary", "")
            args = c.value("args", [])
            resumeArgs = c.value("resume_args", [])
            prompt = c.value("prompt", "")
        }
    }

    package struct PlanUsage: Decodable, Equatable, Sendable {
        package var hasUsage: Bool = false
        package var title: String = ""
        package var layout: String = ""
        package var notify: Bool = false
        package var storage: String = ""
        package var defaultBucket: String?
        package var surfaceBreakdown: Bool = false
        package var isOptional: Bool = false
        package var messages = Messages()

        init() {}

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            hasUsage = c.value("has_usage", false)
            title = c.value("title", "")
            layout = c.value("layout", "")
            notify = c.value("notify", false)
            storage = c.value("storage", "")
            defaultBucket = c.optional("default_bucket")
            surfaceBreakdown = c.value("surface_breakdown", false)
            isOptional = c.value("optional", false)
            messages = c.optional("messages") ?? Messages()
        }
    }

    package struct Messages: Decodable, Equatable, Sendable {
        package var cliMissing = ""
        package var unsupportedCLI = ""
        package var noCredentials = ""
        package var unsupportedAuth = ""
        package var cloudProviders: [String: String] = [:]

        init() {}

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            cliMissing = c.value("cli_missing", "")
            unsupportedCLI = c.value("unsupported_cli", "")
            noCredentials = c.value("no_credentials", "")
            unsupportedAuth = c.value("unsupported_auth", "")
            cloudProviders = c.value("cloud_providers", [:])
        }
    }

    package struct Copy: Decodable, Equatable, Sendable {
        /// The terminal pane's line when the start exited 127.
        package var notInstalled: String = ""
        package var delete: String = ""
        /// What the session host reports for a permission dialog on the
        /// terminal's screen; empty when it reports none.
        package var permissionPrompt: String = ""
        /// The phone's action reason for a start whose binary is missing.
        package var notFoundReason: String = ""

        init() {}

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: AnyKey.self)
            notInstalled = c.value("not_installed", "")
            delete = c.value("delete", "")
            permissionPrompt = c.value("permission_prompt", "")
            notFoundReason = c.value("not_found_reason", "")
        }
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: AnyKey.self)
        id = try c.decode(String.self, forKey: AnyKey("id"))
        label = c.value("label", "")
        displayName = c.value("display_name", "")
        productName = c.value("product_name", "")
        tag = c.value("tag", "")
        icon = c.value("icon", "")
        tint = c.value("tint", "")
        docsURL = c.value("docs_url", "")
        wireAgent = c.value("wire_agent", "")
        launchPending = c.value("launch_pending", "")
        roles = c.optional("roles") ?? Roles()
        caps = c.optional("caps") ?? Caps()
        setup = c.optional("setup") ?? Setup()
        session = c.optional("session")
        launch = c.optional("launch")
        planUsage = c.optional("plan_usage") ?? PlanUsage()
        copy = c.optional("copy") ?? Copy()
        toolClasses = c.value("tool_classes", [:])
        connectors = c.optional("connectors")
    }
}

/// A JSON key by name.
struct AnyKey: CodingKey {
    let stringValue: String
    var intValue: Int? { nil }
    init(_ string: String) { stringValue = string }
    init?(stringValue: String) { self.stringValue = stringValue }
    init?(intValue _: Int) { nil }
}

extension KeyedDecodingContainer where K == AnyKey {
    /// The key's value, or `fallback` when it is missing, null or of another type.
    func value<T: Decodable>(_ key: String, _ fallback: T) -> T {
        (try? decodeIfPresent(T.self, forKey: AnyKey(key))) ?? fallback
    }

    /// The key's value, or nil when it is missing, null or of another type.
    func optional<T: Decodable>(_ key: String) -> T? {
        try? decodeIfPresent(T.self, forKey: AnyKey(key))
    }
}
