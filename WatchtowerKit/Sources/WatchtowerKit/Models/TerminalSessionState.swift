import Foundation
import WatchtowerSync

/// The `terminal_session` slice (mobile POC spec §4.5), record name
/// `terminal_session-<terminal_sessions.id>`: one agent session (Claude Code
/// or Codex) of a workbench. The state fields are the Mac's resolved presentation
/// (`SessionSwitcherPresentation.State` through `SessionStatePresentation`);
/// the phone draws them as given and has no state rules of its own (PROJ-11).
/// The agent's own session id, the folder and the raw hook columns are never
/// published.
public struct TerminalSessionState: SliceMirror, Identifiable {
    public static let sliceKind = SliceKind.terminalSession

    /// The resolved state. rawValues are wire format.
    public struct Kind: OpenWireValue {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let working = Self(rawValue: "working")
        /// Live, with no state reported during this run.
        public static let running = Self(rawValue: "running")
        public static let waitingOnAsk = Self(rawValue: "waiting_on_ask")
        public static let needsApproval = Self(rawValue: "needs_approval")
        public static let finished = Self(rawValue: "finished")
        public static let stopped = Self(rawValue: "stopped")
        public static let failed = Self(rawValue: "failed")
        public static let notStarted = Self(rawValue: "not_started")
        /// Every open ask is a check or a review (#534): the agent waits
        /// for the owner's verdict, not a decision.
        public static let readyToCheck = Self(rawValue: "ready_to_check")
        /// The agent drafted a spec and the reviewer loop is working on it
        /// (#1945): the caption carries the round.
        public static let specReview = Self(rawValue: "spec_review")
        /// Wire order frozen: append only.
        public static let knownValues: [Self] = [
            .working, .running, .waitingOnAsk, .needsApproval, .finished, .stopped, .failed, .notStarted, .readyToCheck,
            .specReview
        ]
    }

    /// The dot's colour (`SessionStatePresentation.Tone`). rawValues are
    /// wire format.
    public struct Tone: OpenWireValue {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let green = Self(rawValue: "green")
        public static let orange = Self(rawValue: "orange")
        public static let blue = Self(rawValue: "blue")
        public static let red = Self(rawValue: "red")
        public static let secondary = Self(rawValue: "secondary")
        /// Ready to check (#534).
        public static let purple = Self(rawValue: "purple")
        /// Wire order frozen: append only.
        public static let knownValues: [Self] = [.green, .orange, .blue, .red, .secondary, .purple]
    }

    /// The agent running in the session (the row's kind). An agent this
    /// build does not know decodes as an open value outside `knownValues`.
    public struct Agent: OpenWireValue {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        public static let claudeCode = Self(rawValue: "claude_code")
        public static let codexCLI = Self(rawValue: "codex_cli")
        /// The bundled registry's wire agents, in its order: a new harness needs no line here.
        public static let knownValues: [Self] = AgentSessionCapabilities.bundledKinds.map { Self(rawValue: $0.wireAgent) }
    }

    /// What the Mac's hub takes from the phone for this session (the
    /// `phone` key, spec 2026-11-05-llm-transport-independence §3.5, U5): the
    /// phone shows the composer, the permission card and Interrupt by it.
    /// The hubs derive it from the session capability row (Go
    /// `sessionagent.Caps.Phone`, the Desktop's `AgentSessionCaps.phone`);
    /// the Kit fixture `phone_caps.json` pins both and `init(_:)` to one table.
    public struct PhoneCaps: Decodable, Hashable, Sendable {
        /// Lines and the finish request (PROJ-16).
        public let input: Bool
        /// A line goes in while the agent works; otherwise the Mac holds it
        /// until the agent is idle (a Codex session).
        public let inputWhileWorking: Bool
        /// The phone answers a held permission prompt (PROJ-21).
        public let permissionAnswer: Bool
        /// The phone's one Esc (PROJ-21).
        public let interrupt: Bool

        public init(input: Bool, inputWhileWorking: Bool, permissionAnswer: Bool, interrupt: Bool) {
            self.input = input
            self.inputWhileWorking = inputWhileWorking
            self.permissionAnswer = permissionAnswer
            self.interrupt = interrupt
        }

        /// `caps`' phone half, by the hubs' rule.
        public init(_ caps: AgentSessionCapabilities) {
            self.init(
                input: caps.phoneInput,
                inputWhileWorking: caps.phoneInput && caps.takesLineWhileWorking,
                permissionAnswer: caps.permissionWait,
                interrupt: caps.takesInterrupt
            )
        }

        /// Takes nothing from the phone.
        public static let none = Self(input: false, inputWhileWorking: false, permissionAnswer: false, interrupt: false)
    }

    public let id: Int64
    public let workbenchID: Int64
    /// Cap 200.
    public let title: String
    public let titleClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
    public let targetID: Int64?
    public let agent: Agent
    public let createdAt: Date
    public let lastActiveAt: Date
    /// When the current state was reported; nil when unknown.
    public let stateAt: Date?
    /// The process runs on the Mac.
    public let live: Bool
    /// The key as sent; read `starting`.
    private let startingFlag: Bool? // swiftlint:disable:this discouraged_optional_boolean
    public let stateKind: Kind
    /// `SessionStatePresentation.caption`. Cap 120.
    public let stateCaption: String
    public let stateCaptionClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
    public let stateTone: Tone
    /// An SF Symbol name, or "" for none.
    public let stateGlyph: String
    /// Draw a ring instead of a filled dot (the process does not run).
    public let isRing: Bool
    public let openAsks: Int
    /// The oldest open ask (the one a waiting caption names); nil without
    /// open asks.
    public let oldestAskID: Int64?
    /// Drives "▸ N closed".
    public let closedAsks: Int
    /// Cap 2000.
    public let finishSummary: String
    public let finishSummaryClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The failed turn's error ("" when none or unknown). Cap 60.
    public let agentError: String
    public let agentErrorClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The session-report summary (`#<target> · <done>/<total> · <merged> · <pr line>`);
    /// absent until the hub's first summary run for the session.
    public let reportTargetID: Int64?
    public let reportDone: Int?
    public let reportTotal: Int?
    /// Tasks not done whose branch is merged into their parent's (board
    /// #986, #1008); absent from a Mac before #1008, read as 0.
    public let reportMerged: Int?
    /// The merge ref could not be checked, so `reportMerged` counts the last
    /// ones known; only ever `true`, absent = checked (or an older Mac).
    public let reportMergedStale: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// Cap 120.
    public let reportPRLine: String?
    public let reportPRLineClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// Why the Mac cannot watch this working session (`missing`,
    /// `permission`, `compressed`, `unreadable`; spec 2026-11-05 §3.5): the
    /// caption then reads "Working · not watched". Absent when watched, and
    /// from a Mac older than the field.
    public let watchIssue: String?
    /// The Mac's tooltip for `watchIssue` (why in words, and when watching
    /// starts again): the phone shows it as given. Absent when watched.
    public let watchHelp: String?
    /// Absent from a Mac older than the key: the phone then keeps that
    /// Mac's rule (lines, permission answers and Interrupt for Claude Code
    /// sessions only).
    public let phone: PhoneCaps?
    /// The bench folder the session was started in, named only on a bench of
    /// more than one live folder (spec 2026-11-18 §6.14). Absent on a
    /// one-folder bench and from a Mac older than the key.
    public let folder: String?
    /// The session that started this one as a sub-session; the phone lists
    /// it flat, as "from #<id>". Absent for a top-level session and from a
    /// Mac older than the key.
    public let parentSessionID: Int64?

    // convertFromSnakeCase maps "*_id" -> "*Id" and "report_pr_line" ->
    // "reportPrLine", so those keys use that form.
    enum CodingKeys: String, CodingKey {
        case id
        case workbenchID = "workbenchId"
        case title, titleClipped
        case targetID = "targetId"
        case agent, createdAt, lastActiveAt, stateAt, live, stateKind, stateCaption, stateCaptionClipped
        case startingFlag = "starting"
        case stateTone, stateGlyph, isRing, openAsks
        case oldestAskID = "oldestAskId"
        case closedAsks, finishSummary, finishSummaryClipped, agentError, agentErrorClipped
        case reportTargetID = "reportTargetId"
        case reportDone, reportTotal, reportMerged, reportMergedStale
        case reportPRLine = "reportPrLine"
        case reportPRLineClipped = "reportPrLineClipped"
        case watchIssue, watchHelp, phone, folder
        case parentSessionID = "parentSessionId"
    }
}

extension TerminalSessionState {
    /// The tower is still launching this session: it answered the start before the agent ran (#4097). False from a
    /// tower older than the key.
    public var starting: Bool { startingFlag ?? false }

    /// Whether the launch may still be running: `starting`, and the session is younger than `limit`. A `createdAt`
    /// ahead of `now` (the tower's clock runs ahead) counts as fresh.
    public func startingIsFresh(now: Date, within limit: TimeInterval) -> Bool {
        starting && now.timeIntervalSince(createdAt) < limit
    }

    /// The report line's merged share, worded as the Mac's session row
    /// (`SessionReportPresentation.rowCaption`, board #986/#1008) through
    /// `MergedShareText`.
    public var reportMergedText: String? {
        MergedShareText.text(merged: reportMerged ?? 0, total: reportTotal ?? 0, stale: reportMergedStale == true)
    }
}
