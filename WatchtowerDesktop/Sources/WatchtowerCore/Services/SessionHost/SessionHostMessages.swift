import Foundation

// Codable mirrors of the Go session host's JSON payloads (a dual path:
// keep the keys in step with `internal/sessionhost`).

/// What a launch asks the host to watch (Go `sessionhost.WatchSpec`, spec
/// 2026-11-05 §3.5): the agent kind whose rollout the host reads, or
/// whose plugin of ours it waits for (`plugin_watch`), and the workspace
/// database the row lives in.
package struct SessionHostWatchSpec: Codable, Equatable, Sendable {
    package let agent: String
    package let database: String

    package init(agent: String, database: String) {
        self.agent = agent
        self.database = database
    }
}

package struct SessionHostLaunchRequest: Codable, Equatable, Sendable {
    package let row: Int64
    package let run: String
    package let executable: String
    package let args: [String]
    package let env: [String]
    package let cwd: String
    package let cols: Int
    package let rows: Int
    /// The workspace the row id belongs to (`SessionHostPaths.scope`); the
    /// host stores it and lists it back.
    package let scope: String
    /// `claude`, `codex` or "" (a shell): the host types lines into the run
    /// with that agent's input profile (Go `ProfileFor`).
    package let agent: String
    /// The host's transcript watch for this launch; nil = none (a shell, a
    /// Claude Code session).
    package let watch: SessionHostWatchSpec?

    package init(
        row: Int64,
        run: String,
        executable: String,
        args: [String],
        env: [String],
        cwd: String,
        cols: Int,
        rows: Int,
        scope: String = "",
        agent: String = "",
        watch: SessionHostWatchSpec? = nil
    ) {
        self.row = row
        self.run = run
        self.executable = executable
        self.args = args
        self.env = env
        self.cwd = cwd
        self.cols = cols
        self.rows = rows
        self.scope = scope
        self.agent = agent
        self.watch = watch
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        row = try container.decode(Int64.self, forKey: .row)
        run = try container.decode(String.self, forKey: .run)
        executable = try container.decode(String.self, forKey: .executable)
        args = try container.decode([String].self, forKey: .args)
        env = try container.decode([String].self, forKey: .env)
        cwd = try container.decode(String.self, forKey: .cwd)
        cols = try container.decode(Int.self, forKey: .cols)
        rows = try container.decode(Int.self, forKey: .rows)
        scope = try container.decodeIfPresent(String.self, forKey: .scope) ?? ""
        agent = try container.decodeIfPresent(String.self, forKey: .agent) ?? ""
        watch = try container.decodeIfPresent(SessionHostWatchSpec.self, forKey: .watch)
    }
}

package struct SessionHostAttachRequest: Codable, Equatable, Sendable {
    package let row: Int64
    package let run: String

    package init(row: Int64, run: String) {
        self.row = row
        self.run = run
    }
}

package struct SessionHostSessionInfo: Codable, Equatable, Sendable {
    package let row: Int64
    package let run: String
    package let pid: Int
    package let startedAtMs: Int64
    package let exited: Bool
    /// Nil while running, or when the process died by a signal.
    package let code: Int?
    /// The launch's scope; "" from a host older than the field.
    package let scope: String
    /// The host watches this run's transcript (Go `SessionInfo.Watched`,
    /// spec 2026-11-05 §3.5), so the app's bridge probe leaves it alone;
    /// false from an older host, for a plugin watch, and for every run it
    /// does not watch.
    package let watched: Bool
    /// A Codex screen report from this host run. Older hosts omit it.
    package let codexPermissionPrompt: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The host's per-row launch counter (v2); 0 from a v1 host. A delivery
    /// and a stop name it, so neither reaches a newer run.
    package let launch: UInt64
    /// A client shows this run now (Go `SessionInfo.Attached`); nil from a
    /// host older than the field.
    package let attached: Bool? // swiftlint:disable:this discouraged_optional_boolean

    package init(
        row: Int64,
        run: String,
        pid: Int,
        startedAtMs: Int64,
        exited: Bool,
        code: Int?,
        scope: String = "",
        watched: Bool = false,
        launch: UInt64 = 0,
        codexPermissionPrompt: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
        attached: Bool? = nil // swiftlint:disable:this discouraged_optional_boolean
    ) {
        self.row = row
        self.run = run
        self.pid = pid
        self.startedAtMs = startedAtMs
        self.exited = exited
        self.code = code
        self.scope = scope
        self.codexPermissionPrompt = codexPermissionPrompt
        self.watched = watched
        self.launch = launch
        self.attached = attached
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        attached = try container.decodeIfPresent(Bool.self, forKey: .attached)
        row = try container.decode(Int64.self, forKey: .row)
        run = try container.decode(String.self, forKey: .run)
        pid = try container.decode(Int.self, forKey: .pid)
        startedAtMs = try container.decode(Int64.self, forKey: .startedAtMs)
        exited = try container.decode(Bool.self, forKey: .exited)
        code = try container.decodeIfPresent(Int.self, forKey: .code)
        scope = try container.decodeIfPresent(String.self, forKey: .scope) ?? ""
        codexPermissionPrompt = try container.decodeIfPresent(Bool.self, forKey: .codexPermissionPrompt)
        watched = try container.decodeIfPresent(Bool.self, forKey: .watched) ?? false
        launch = try container.decodeIfPresent(UInt64.self, forKey: .launch) ?? 0
    }

    enum CodingKeys: String, CodingKey {
        case row, run, pid, exited, code, scope, watched, launch, attached
        case startedAtMs = "started_at_ms"
        case codexPermissionPrompt = "codex_permission_prompt"
    }
}

package struct SessionHostListResponse: Codable, Equatable, Sendable {
    package let sessions: [SessionHostSessionInfo]

    package init(sessions: [SessionHostSessionInfo]) {
        self.sessions = sessions
    }
}

package struct SessionHostResize: Codable, Equatable, Sendable {
    package let cols: Int
    package let rows: Int

    package init(cols: Int, rows: Int) {
        self.cols = cols
        self.rows = rows
    }
}

package struct SessionHostExit: Codable, Equatable, Sendable {
    package let code: Int?
    /// The exit followed a Stop (the owner stopped the session); a natural
    /// exit never carries it.
    package let requested: Bool

    package init(code: Int?, requested: Bool = false) {
        self.code = code
        self.requested = requested
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        code = try container.decodeIfPresent(Int.self, forKey: .code)
        requested = try container.decodeIfPresent(Bool.self, forKey: .requested) ?? false
    }
}

// MARK: - Protocol v2: delivery, dialog hint, stop (Go `deliver.go`, `frame.go`)

/// Go `DeliverReq`: one line the host types into a session — one bracketed
/// paste, then after the pause one Return of its own only into a prompt
/// that held nothing before and after it (PROJ-12).
package struct DeliverRequest: Codable, Equatable, Sendable {
    package var id: String
    package let row: Int64
    package let run: String
    package let launch: UInt64
    package let text: String
    package let keepLineBreaks: Bool
    package let keepFormat: Bool
    /// The pause between paste and Return; 0 uses the agent profile's.
    package let settleMs: Int
    /// The caller's pre-check: false only pastes.
    package let submitIf: Bool
    /// Write nothing while the prompt holds text (PROJ-16's phone lines).
    package let holdIfPromptText: Bool
    /// Go `AllowNative`: the host may send the line through the run's own
    /// channel when it has one for `conversation`; the paste otherwise. Sent
    /// only when true, and only to a host that announces `native_line`
    /// (`SessionHostClient.deliver` drops it for an older one).
    package var allowNative: Bool
    /// Go `Conversation`: the conversation id the row holds; "" pastes.
    package var conversation: String

    package init(
        id: String = "",
        row: Int64,
        run: String,
        launch: UInt64,
        text: String,
        keepLineBreaks: Bool = false,
        keepFormat: Bool = false,
        settleMs: Int = 0,
        submitIf: Bool,
        holdIfPromptText: Bool = false,
        allowNative: Bool = false,
        conversation: String = ""
    ) {
        self.id = id
        self.row = row
        self.run = run
        self.launch = launch
        self.text = text
        self.keepLineBreaks = keepLineBreaks
        self.keepFormat = keepFormat
        self.settleMs = settleMs
        self.submitIf = submitIf
        self.holdIfPromptText = holdIfPromptText
        self.allowNative = allowNative
        self.conversation = conversation
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        id = try container.decode(String.self, forKey: .id)
        row = try container.decode(Int64.self, forKey: .row)
        run = try container.decode(String.self, forKey: .run)
        launch = try container.decode(UInt64.self, forKey: .launch)
        text = try container.decode(String.self, forKey: .text)
        keepLineBreaks = try container.decode(Bool.self, forKey: .keepLineBreaks)
        keepFormat = try container.decode(Bool.self, forKey: .keepFormat)
        settleMs = try container.decode(Int.self, forKey: .settleMs)
        submitIf = try container.decode(Bool.self, forKey: .submitIf)
        holdIfPromptText = try container.decode(Bool.self, forKey: .holdIfPromptText)
        allowNative = try container.decodeIfPresent(Bool.self, forKey: .allowNative) ?? false
        conversation = try container.decodeIfPresent(String.self, forKey: .conversation) ?? ""
    }

    /// Go's `omitempty` on `allow_native` and `conversation`: a request
    /// without them reads to any host as today's paste.
    package func encode(to encoder: any Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(id, forKey: .id)
        try container.encode(row, forKey: .row)
        try container.encode(run, forKey: .run)
        try container.encode(launch, forKey: .launch)
        try container.encode(text, forKey: .text)
        try container.encode(keepLineBreaks, forKey: .keepLineBreaks)
        try container.encode(keepFormat, forKey: .keepFormat)
        try container.encode(settleMs, forKey: .settleMs)
        try container.encode(submitIf, forKey: .submitIf)
        try container.encode(holdIfPromptText, forKey: .holdIfPromptText)
        if allowNative { try container.encode(true, forKey: .allowNative) }
        if !conversation.isEmpty { try container.encode(conversation, forKey: .conversation) }
    }

    enum CodingKeys: String, CodingKey {
        case id, row, run, launch, text
        case keepLineBreaks = "keep_line_breaks"
        case keepFormat = "keep_format"
        case settleMs = "settle_ms"
        case submitIf = "submit_if"
        case holdIfPromptText = "hold_if_prompt_text"
        case allowNative = "allow_native"
        case conversation
    }
}

/// The limits of a delivery with `allowNative`, shared with Go
/// (`internal/sessionhost/testdata/native_limits.json`, P22): the host takes
/// at most 25 s (`HostLongestNative`), the app waits 30 s; a paste keeps 15 s.
package enum SessionHostDeliverLimits {
    package static let nativeTimeout: Duration = .seconds(30)
    package static let pasteTimeout: Duration = .seconds(15)
}

/// Go `DeliverCheckMsg`: after the pause the host asks for a re-check.
package struct DeliverCheck: Codable, Equatable, Sendable {
    package let id: String

    package init(id: String) {
        self.id = id
    }
}

/// Go `DeliverCheckReplyMsg`. `fresh`: the re-read succeeded; `canSubmit`:
/// the caller's conditions for a Return still hold; `answersDialog`: a
/// permission dialog is up, so an owner's Return in the pause may have
/// answered it. `toolOpen`: only an open tool call keeps the Return back: the
/// host holds it and presses it once no call is open (a host before the field
/// leaves the line typed).
package struct DeliverCheckReply: Codable, Equatable, Sendable {
    package var id: String
    package let fresh: Bool
    package let canSubmit: Bool
    package let answersDialog: Bool
    package let toolOpen: Bool

    package init(id: String = "", fresh: Bool, canSubmit: Bool, answersDialog: Bool = false, toolOpen: Bool = false) {
        self.id = id
        self.fresh = fresh
        self.canSubmit = canSubmit
        self.answersDialog = answersDialog
        self.toolOpen = toolOpen
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        id = try container.decode(String.self, forKey: .id)
        fresh = try container.decode(Bool.self, forKey: .fresh)
        canSubmit = try container.decode(Bool.self, forKey: .canSubmit)
        answersDialog = try container.decodeIfPresent(Bool.self, forKey: .answersDialog) ?? false
        toolOpen = try container.decodeIfPresent(Bool.self, forKey: .toolOpen) ?? false
    }

    package func encode(to encoder: any Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(id, forKey: .id)
        try container.encode(fresh, forKey: .fresh)
        try container.encode(canSubmit, forKey: .canSubmit)
        try container.encode(answersDialog, forKey: .answersDialog)
        if toolOpen { try container.encode(true, forKey: .toolOpen) } // omitempty, as Go's
    }

    enum CodingKeys: String, CodingKey {
        case id, fresh
        case canSubmit = "can_submit"
        case answersDialog = "answers_dialog"
        case toolOpen = "tool_open"
    }
}

/// Go `DeliveredMsg`.
package struct DeliveredMessage: Codable, Equatable, Sendable {
    package let id: String
    package let outcome: String
    package let reason: String?
    /// With `typed`: the host keeps the line's Return and presses it itself
    /// once the open tool call ends. false from a host before it.
    package let returnHeld: Bool

    package init(id: String, outcome: String, reason: String? = nil, returnHeld: Bool = false) {
        self.id = id
        self.outcome = outcome
        self.reason = reason
        self.returnHeld = returnHeld
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        id = try container.decode(String.self, forKey: .id)
        outcome = try container.decode(String.self, forKey: .outcome)
        reason = try container.decodeIfPresent(String.self, forKey: .reason)
        returnHeld = try container.decodeIfPresent(Bool.self, forKey: .returnHeld) ?? false
    }

    package func encode(to encoder: any Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(id, forKey: .id)
        try container.encode(outcome, forKey: .outcome)
        try container.encodeIfPresent(reason, forKey: .reason)
        if returnHeld { try container.encode(true, forKey: .returnHeld) } // omitempty, as Go's
    }

    enum CodingKeys: String, CodingKey {
        case id, outcome, reason
        case returnHeld = "return_held"
    }
}

/// Where a delivery went (Go's `Outcome*` values).
package enum DeliverOutcome: Equatable, Sendable {
    /// Pasted, then Return — the host's, or the owner's own in the pause.
    case submitted
    /// Pasted and left in the prompt without its Return.
    case typed
    /// As `typed`, but the host keeps the Return for an open tool call: it
    /// presses it, or gives it up, and says which in one more delivery event.
    case returnHeld
    /// Nothing written, for the host's reason (`prompt_has_text`).
    case held(String)
    /// No running session of that row, run and launch.
    case noSession
    /// Bracketed paste is off: nothing written.
    case noPasteMode
    /// Not a host answer: the delivery's connection ended (dropped, or no
    /// answer in time) after the host took the request, so the line may
    /// have been typed, submitted or not.
    case interrupted
    /// Go `DeliverUnknown`: the line went through the run's own channel,
    /// which did not confirm it; or a request that carried `allowNative`
    /// lost its connection or its answer. It may have arrived, so it is
    /// never sent again and never reads as typed.
    case unknown

    /// The host's outcome; an unknown one reads as no session (nothing is
    /// known to be typed).
    package init(_ message: DeliveredMessage) {
        switch message.outcome {
        case "submitted": self = .submitted
        case "typed": self = message.returnHeld ? .returnHeld : .typed
        case "held": self = .held(message.reason ?? "")
        case "no_paste_mode": self = .noPasteMode
        case "unknown": self = .unknown
        default: self = .noSession
        }
    }
}

/// Go `DeliveryEventMsg`: what a delivery did, sent to the session's
/// attached client so its pane keeps showing its hints.
package struct SessionHostDeliveryEvent: Codable, Equatable, Sendable {
    package enum Kind: String, Codable, Sendable {
        case pasted
        case leftTyped = "left_typed"
        case submitted
    }

    package let row: Int64
    package let run: String
    package let kind: Kind
    /// With `leftTyped`: the line shares the prompt with other text not
    /// submitted, so the owner's Return sends them together.
    package let besideText: Bool
    /// With `leftTyped`: the delivery's request id (the requester's own, so
    /// the app tells its own line from another client's by it). nil from a
    /// host before it. With `submitted`: only for a line first told left
    /// typed, whose Return an open tool call held; nil for any other.
    package let id: String?
    /// With `leftTyped`: whether the line left typed ends in `\`. nil from a
    /// host before it: unknown, read as possible.
    package let endsInBackslash: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// With `leftTyped`: the host holds the line's Return for an open tool
    /// call. One more event names the line: `submitted`, or `leftTyped`
    /// without this, the Return given up; none when the run ends first.
    package let returnHeld: Bool

    package init(
        row: Int64,
        run: String,
        kind: Kind,
        besideText: Bool = false,
        id: String? = nil,
        endsInBackslash: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
        returnHeld: Bool = false
    ) {
        self.returnHeld = returnHeld
        self.row = row
        self.run = run
        self.kind = kind
        self.besideText = besideText
        self.id = id
        self.endsInBackslash = endsInBackslash
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        row = try container.decode(Int64.self, forKey: .row)
        run = try container.decode(String.self, forKey: .run)
        kind = try container.decode(Kind.self, forKey: .kind)
        besideText = try container.decodeIfPresent(Bool.self, forKey: .besideText) ?? false
        id = try container.decodeIfPresent(String.self, forKey: .id)
        endsInBackslash = try container.decodeIfPresent(Bool.self, forKey: .endsInBackslash)
        returnHeld = try container.decodeIfPresent(Bool.self, forKey: .returnHeld) ?? false
    }

    enum CodingKeys: String, CodingKey {
        case row, run, kind, id
        case returnHeld = "return_held"
        case besideText = "beside_text"
        case endsInBackslash = "ends_in_backslash"
    }
}

/// Go `InputToReq`: bytes written to a run's PTY that are not the owner's
/// typing (the terminal's own replies, the app's input), so the host never
/// counts them as a draft in the prompt (PROJ-12). `data` is base64 in the
/// JSON, as Go encodes `[]byte` and `JSONEncoder` encodes `Data`.
package struct SessionHostInputTo: Codable, Equatable, Sendable {
    package let row: Int64
    package let run: String
    package let launch: UInt64
    package let data: Data

    package init(row: Int64, run: String, launch: UInt64, data: Data) {
        self.row = row
        self.run = run
        self.launch = launch
        self.data = data
    }
}

/// Go `PromptHintMsg`: whether a permission dialog is up in the session (the
/// app reads the hook states; the host cannot).
package struct SessionHostPromptHint: Codable, Equatable, Sendable {
    package let row: Int64
    package let run: String
    package let dialog: Bool

    package init(row: Int64, run: String, dialog: Bool) {
        self.row = row
        self.run = run
        self.dialog = dialog
    }
}

/// Go `StopReq`: SIGHUP to the run's process group, SIGKILL after the
/// host's grace; the run's Exit then carries `requested`.
package struct SessionHostStopRequest: Codable, Equatable, Sendable {
    package let row: Int64
    package let run: String
    package let launch: UInt64

    package init(row: Int64, run: String, launch: UInt64) {
        self.row = row
        self.run = run
        self.launch = launch
    }
}
