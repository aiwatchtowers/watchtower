import AppKit
import Darwin
import Observation
import SwiftTerm
import SwiftUI
import WatchtowerCore
import ChatUI

/// One running terminal process. The center owns it; a view only hosts `view`.
@MainActor
protocol TerminalSessionProcess: AnyObject {
    var view: NSView { get }
    /// The shell's pid, which `exec claude` keeps; 0 before start.
    var pid: pid_t { get }
    var onExit: ((Int32?) -> Void)? { get set }
    func start(_ launch: TerminalLaunch)
    /// Drops the session's view from any host once the process is gone.
    func detach()
    /// Writes bytes to the session through the app's input path (the
    /// phone's one Esc). Never a line for the agent: lines go through
    /// `deliver`. Main thread only.
    func sendInput(_ bytes: [UInt8])
    /// Whether the program in the terminal enabled bracketed paste (DECSET
    /// 2004), so a paste arrives as text rather than as keystrokes. Read
    /// only when the app types a line itself (a v1-only host).
    var bracketedPasteMode: Bool { get }
    /// The session host types the app's lines (`deliver`, protocol v2).
    /// False for a run in a v1-only host — one an app update left running —
    /// whose lines the app types itself (`sendInput`), as before v2.
    var hostDelivers: Bool { get }
    /// The host may send a line through the run's own channel
    /// (`native_line`, `SessionDeliverLine.allowNative`). False for a host
    /// without the feature, and for a fake unless it says otherwise.
    var nativeLine: Bool { get }
    /// The session host types `line` into the current run (PROJ-12; Go
    /// `sessionhost.Deliver`): one bracketed paste, then — only after the
    /// pause and `check`'s fresh answer — one Return of its own. The host
    /// owns the prompt state, the pause and the run check; the app never
    /// writes the line to the PTY itself. A process the host does not run
    /// delivers nothing (`.noSession`).
    func deliver(_ line: SessionDeliverLine, check: @escaping @MainActor () async -> DeliverCheckReply) async -> DeliverOutcome
    /// The host's delivery events for the current run (`pasted`,
    /// `left_typed`, `submitted`): they drive the pane's hints. Main thread.
    var onDeliveryEvent: ((SessionHostDeliveryEvent) -> Void)? { get set }
    /// The current run's exit followed the host's Stop — the owner stopped
    /// it — so no PROJ-18 cleanup follows it.
    var exitRequested: Bool { get }
    /// Asks the host to stop the current run (its Stop: hang-up, then kill
    /// after its grace). False when the host cannot: the caller signals the
    /// process group itself.
    func requestStop() async -> Bool
    /// After `requestStop`: waits for the run's exit, at most `timeout`;
    /// true when it ended.
    func waitForExit(timeout: Duration) async -> Bool
    /// Tells the host whether a permission dialog is up in the run.
    @discardableResult func sendPromptHint(dialog: Bool) -> Bool
    /// The pid a close may signal: 0 when the run's pid can no longer be
    /// trusted (a disconnected hosted run the host does not list running
    /// with it; #1086).
    func signalablePID() async -> pid_t
    /// The owner's own input reached the session (a keystroke, a paste),
    /// with its bytes — never `sendInput` or the terminal's replies (focus
    /// and mouse reports). Main thread.
    var onOwnerInput: (([UInt8]) -> Void)? { get set }
    /// The owner clicked into the terminal (the click that gives it the
    /// keyboard, or any later one). Main thread.
    var onOwnerFocus: (() -> Void)? { get set }
    /// ⌘-click on `path:line(:col)` resolving inside `folder` calls `open`
    /// instead of SwiftTerm's default handler (spec 2026-10-02 §9.5).
    /// `folder` is asked at each click: the session's root may move to a
    /// worktree and back (board #565).
    func setPathLinkHandler(folder: @escaping () -> String, open: @escaping (TerminalPathLinks.Location) -> Void)
    /// `ask #N` in the output (board #500): hovering one shows a card of the
    /// ask `lookUp` finds for it in the session's workbench, and a click on
    /// it calls `open`. A number `lookUp` finds nothing for is no link.
    func setAskLinkHandler(lookUp: @escaping (Int64) async -> OwnerAsk?, open: @escaping (Int64) -> Void)
    /// Whether the session host runs the process, so it outlives the app
    /// (board #496). Every real session is hosted; test fakes are not.
    var isHosted: Bool { get }
    /// The session host watches this run's transcript itself (spec
    /// 2026-11-05 §3.5), so the app's bridge probe leaves it alone.
    var isHostWatched: Bool { get }
    /// The current run never reached a process (the session host could
    /// not be reached or started): its exit is not the session's own.
    var neverStarted: Bool { get }
    /// What the row says of the current run, for an agent whose runs mark
    /// themselves before the agent starts; `.unknown` for any other.
    var runRecord: SessionRunRecord { get }
    /// The run is over and `runRecord` is `.missing`, with no read of the row.
    var endedUnmarked: Bool { get }
}

extension TerminalSessionProcess {
    var isHosted: Bool { false }
    var isHostWatched: Bool { false }
    var neverStarted: Bool { false }
    var runRecord: SessionRunRecord { .unknown }
    var endedUnmarked: Bool { runRecord == .missing }
    var exitRequested: Bool { false }
    /// A test fake stands in for a v2 host unless it says otherwise.
    var hostDelivers: Bool { true }
    var nativeLine: Bool { false }

    var onOwnerFocus: (() -> Void)? {
        get { nil }
        set {} // swiftlint:disable:this unused_setter_value
    }

    var onDeliveryEvent: ((SessionHostDeliveryEvent) -> Void)? {
        get { nil }
        set {} // swiftlint:disable:this unused_setter_value
    }

    func deliver(_ line: SessionDeliverLine, check: @escaping @MainActor () async -> DeliverCheckReply) async -> DeliverOutcome {
        .noSession
    }

    func requestStop() async -> Bool { false }
    func waitForExit(timeout: Duration) async -> Bool { true }
    func sendPromptHint(dialog: Bool) -> Bool { false }
    func signalablePID() async -> pid_t { pid }

    func setPathLinkHandler(folder: @escaping () -> String, open: @escaping (TerminalPathLinks.Location) -> Void) {}
    func setAskLinkHandler(lookUp: @escaping (Int64) async -> OwnerAsk?, open: @escaping (Int64) -> Void) {}
}

/// One line for the session host to type (`TerminalSessionProcess.deliver`),
/// without the host's row, run and launch, which the process adds.
struct SessionDeliverLine: Equatable {
    /// The request's id (`DeliverRequest.id`): the app's own, unique among
    /// the host's clients, so the host's `left_typed` event names it. Empty:
    /// the client numbers it.
    var id = ""
    let text: String
    var keepLineBreaks = false
    var keepFormat = false
    /// The pause between paste and Return; nil = the agent profile's
    /// (`AgentInputProfile.pasteSettle`).
    var settle: Duration?
    /// The caller's pre-check: false only pastes.
    var submitIf: Bool
    /// Hold the line, nothing written, while the prompt holds text.
    var holdIfPromptText = false
    /// The host may send it through the run's own channel
    /// (`DeliverRequest.allowNative`); only set for a host with `native_line`.
    var allowNative = false
    /// The conversation id the row holds (`DeliverRequest.conversation`).
    var conversation = ""
}

/// Process-group signalling seam, so tests never signal a real process.
struct ProcessGroupSignaller {
    var signal: (pid_t, Int32) -> Void
    var isAlive: (pid_t) -> Bool
    var sleep: (Duration) async -> Void

    static let live = Self(
        signal: { pid, sig in _ = killpg(pid, sig) },
        isAlive: { pid in kill(pid, 0) == 0 },
        sleep: { step in try? await Task.sleep(for: step) }
    )
}

/// Embedded terminals, one process per `terminal_sessions` row (spec §2), so
/// a project can run several sessions at once. Owned by `AppState`, so a
/// process and its scrollback survive navigation (house rule); closing or
/// quitting hangs the process group up, then kills it after `killGrace` if
/// it is still alive. Nothing here writes the row — the caller does.
@MainActor
@Observable
final class TerminalCenter {
    enum State: Equatable {
        case running
        case exited(Int32?)
        case unavailable(String)
    }

    static let killGrace: Duration = .seconds(3)
    /// How long a close waits for a hosted run's exit after the host's
    /// Stop: the host's own grace (Go `stopGrace`, 3 s) before its SIGKILL,
    /// plus room for the kill and the Exit frame. Past it the app kills.
    static let hostStopWait: Duration = .seconds(5)
    static let pollStep: Duration = .milliseconds(100)

    /// Keyed by `terminal_sessions.id`.
    private(set) var states: [Int64: State] = [:]
    /// Running sessions whose session host connection is lost while the
    /// host may still run them (#1086): the pane shows the disconnected bar
    /// with Reconnect, and no Restart. The state stays `.running` — the run
    /// is not over until the host says so.
    var hostLinks: [Int64: HostedTerminalSession.HostLink] = [:]
    /// Live runs the host holds for a row beside the one the row shows
    /// (#1086: a Restart before this fix could launch one beside a lost
    /// run), by row: never signalled by a reattach, counted live
    /// (`liveIDs`), stopped by the pane's Stop, a close and Start fresh
    /// (`stopLiveHostRuns`), left running by an update's quit.
    private(set) var extraHostRuns: [Int64: [SessionHostSessionInfo]] = [:]
    /// Rows a relaunch was refused for because their live run is in an
    /// earlier session host (#3134): the pane offers the Stop of that run
    /// (`stopLiveHostRuns`), which clears the row here.
    var earlierHostRows: Set<Int64> = []
    /// Sessions whose last prompt went to the clipboard: the terminal pane
    /// shows the ⌘V hint until the owner dismisses it or the next delivery.
    var clipboardHints: Set<Int64> = []
    /// Sessions holding a hand-off pasted but not submitted (ruling R52):
    /// the terminal pane says to press Return until the owner dismisses it
    /// or the next delivery.
    var pasteHints: Set<Int64> = []
    /// Sessions holding an ask's answer not sent yet (board #364): typed but
    /// not submitted, copied, or held behind a permission prompt (board
    /// #379). The pane says so prominently — over `clipboardHints` — until
    /// the owner's next input in that session (a copied one's first input,
    /// the paste, turns it into "press Return"; a held one stays, the input
    /// answers the prompt; input into a permission dialog changes none),
    /// Dismiss, the next delivery or the process's exit.
    var answerHints: [Int64: AnswerHint] = [:]
    /// Each session's draft model (`DraftModel`; none: an empty prompt): the owner's keys
    /// since their last submitting Return, or a line left typed (`left_typed`, inexact).
    /// The app's pre-checks read it, and Workchat observes it only while showing a startup
    /// terminal: a late state read must not hide a draft. The host owns delivery's final check.
    var drafts: [Int64: DraftModel] = [:]
    /// The run whose first prompt Workchat is showing inline. Kept here with
    /// the draft so both survive switching to another session and back.
    private(set) var workchatStartupRuns: [Int64: Int] = [:]
    /// The session's draft model changed through the owner's keys.
    @ObservationIgnored var onDraftChanged: ((Int64) -> Void)?
    /// How many of the owner's key chunks each session's draft model read (`lineLeftTyped`).
    @ObservationIgnored var ownerKeys: [Int64: Int] = [:]
    /// The app's own v2 deliveries, by request id, until both their `left_typed`
    /// event and their reply are in, or they end otherwise (`OwnLine`).
    @ObservationIgnored var ownLines: [String: OwnLine] = [:]
    /// The last line each session's host named as left typed (`HeldLine`).
    @ObservationIgnored var heldLines: [Int64: HeldLine] = [:]
    /// The line whose Return each session's host holds for an open tool call
    /// (`holdReturn`): the bars of a line left typed say it goes by itself.
    var heldReturns: [Int64: String] = [:]
    /// Sessions whose owner pressed Return himself since the hold began.
    @ObservationIgnored var ownerReturnsInHold: Set<Int64> = []
    /// Sessions whose hold may have ended unseen: the pane had lost the host
    /// since the hold began (`hostLinkMoved`).
    @ObservationIgnored var unseenHolds: Set<Int64> = []
    /// The hold each session's run had when the pane saw it end (`restoreHeldReturn`).
    @ObservationIgnored var endedHolds: [Int64: EndedHold] = [:]
    /// The held Return of line `id` ended (`HeldReturnEnd`).
    @ObservationIgnored var onHeldReturnEnded: ((_ id: String, _ end: HeldReturnEnd) -> Void)?
    /// Sessions whose prompt holds a line the host left without its Return
    /// next to other text not submitted (its `left_typed` event with
    /// `beside_text`, board #380). The pane's "press Return" bar says the
    /// Return sends them together. Cleared with `drafts`.
    var sharedPrompts: Set<Int64> = []
    /// Sessions a delivery is going to right now (paste, pause, Return):
    /// the prompt holds that line until it ends.
    @ObservationIgnored var delivering: [Int64: Int] = [:]
    /// The dialog hint each session's host last got (`syncPromptHints`).
    @ObservationIgnored var sentPromptHints: [Int64: Bool] = [:]
    /// v1-only host (`typeLocally`): process runs (`runs`) where a line was
    /// pasted and waits out the pause before the app's own Return (board
    /// #380): another delivery meanwhile only pastes, as over a draft.
    /// Keyed by run, so a relaunch during the pause starts with an empty
    /// prompt (board #387).
    @ObservationIgnored private(set) var pendingReturns: Set<Int> = []
    /// The `pendingReturns` runs where the owner's own submitting Return
    /// came during the pause (board #388): it sent the line.
    @ObservationIgnored var ownerReturnsInPause: Set<Int> = []
    /// Whether the session's agent shows a permission dialog right now (its
    /// agent status is `needsApproval`). Set by `WorkbenchesViewModel`.
    @ObservationIgnored var inputAnswersDialog: (_ sessionID: Int64) -> Bool = { _ in false }
    /// Whether a call of the session may be drawing a dialog of its own that
    /// its state does not show yet (#3700). Set by `WorkbenchesViewModel`.
    @ObservationIgnored var terminalDialogMayBeUp: (_ sessionID: Int64) -> Bool = { _ in false }
    /// Whether a tool call of the session is open (`SessionAgentStatus.toolCallOpen`): a line is pasted, its Return
    /// held. Set by `WorkbenchesViewModel`.
    @ObservationIgnored var toolCallOpen: (_ sessionID: Int64) -> Bool = { _ in false }
    /// Whether a Return may have gone, or would go, into a dialog (Go
    /// `sessionstate.MayShowDialog`): only the two checks after a line's pause ask
    /// it. What the owner types is judged by `inputAnswersDialog` alone: such
    /// a call is mostly under way with no dialog drawn, and text typed into
    /// the prompt then must count as a draft, or the next line's Return would
    /// send it too.
    func dialogMayBeUp(_ sessionID: Int64) -> Bool {
        inputAnswersDialog(sessionID) || terminalDialogMayBeUp(sessionID)
    }
    /// Whether the session's events are lost (`SessionAgentStatus.eventsLost`):
    /// `inputAnswersDialog` then holds for the rest of the run.
    @ObservationIgnored var eventsLost: (_ sessionID: Int64) -> Bool = { _ in false }
    /// Session ids the owner focused, most recent last, without duplicates —
    /// fed to `TerminalSessionPolicy.activeSession`.
    private(set) var focusOrder: [Int64] = []
    /// The latest keyboard focus move asked into a session's terminal
    /// (`requestKeyboardFocus`); its host honours each serial once.
    private(set) var keyboardFocusRequest: KeyboardFocusRequest?
    /// Sessions whose terminal, attached before the stamp passes, leaves
    /// the keyboard where it is (`keepKeyboardOnAttach`, board #412).
    @ObservationIgnored private var keepKeyboardUntil: [Int64: Date] = [:]
    /// How long `keepKeyboardOnAttach` waits for the attach it covers: an
    /// attach it never sees (the session did not come on screen) must not
    /// keep the keyboard from a later one the owner asked for.
    static let keepKeyboardWindow: TimeInterval = 2
    /// When the current process run of each session started — the session
    /// agent state's trust rule (board #312): a hook state stamped before it
    /// belongs to an earlier run. Replaced on every relaunch.
    @ObservationIgnored private(set) var startedAt: [Int64: Date] = [:]
    /// Each session's current process run, a number never handed out twice
    /// (board #387): `start()` relaunches in the same process object, so
    /// only this tells a pause's run from a relaunch that began during it.
    /// Replaced on every relaunch, gone with the session.
    @ObservationIgnored private(set) var runs: [Int64: Int] = [:]
    @ObservationIgnored private var lastRun = 0
    @ObservationIgnored var now: () -> Date = Date.init
    @ObservationIgnored private(set) var processes: [Int64: any TerminalSessionProcess] = [:]
    /// The row each process was started from, so a project's sessions can be
    /// found (and closed) after the project's rows are gone.
    @ObservationIgnored private(set) var rows: [Int64: TerminalSession] = [:]
    /// Sessions an automation run let go of (a refused launch's row): no
    /// later launch carries the run marker, whatever copy of the row the
    /// caller holds.
    @ObservationIgnored private var droppedRunMarkers: Set<Int64> = []
    /// Builds each session's process: by default a `HostedTerminalSession`
    /// on the session host's client — every session runs in the host, never
    /// in the app. nil when there is no client to launch through (the
    /// connection was never begun): the session does not open.
    @ObservationIgnored var makeProcess: () -> (any TerminalSessionProcess)?
    /// The session host whose runs a reattach adopts (board #496): the
    /// client once it answered at launch, nil while it has not.
    @ObservationIgnored var sessionHost: SessionHostClient?
    /// The current workspace's session host scope
    /// (`SessionHostPaths.scope`): hosted launches carry it, and a reattach
    /// touches only runs of it ("" from an older host counts as it).
    @ObservationIgnored var sessionHostScope = ""
    /// The current workspace's database file: a launch of an agent whose
    /// turns the session host reads from its rollout asks the host to
    /// watch it there (`SessionHostWatchSpec`, spec 2026-11-05 §3.5);
    /// "" = no watch request.
    @ObservationIgnored var sessionHostDatabase = ""
    /// The one client `connectSessionHost` made, answering or not. New
    /// sessions launch through it even when it did not answer at launch:
    /// each launch asks it to connect (or respawn the host) once more, and
    /// a launch it cannot make ends with the reason in the pane
    /// (`HostedTerminalSession`).
    @ObservationIgnored private(set) var sessionHostClient: SessionHostClient?
    /// The session hosts at the sockets of earlier builds (#3134, owner ask
    /// #2687): `/tmp`'s and the app's TMPDIR's
    /// (`SessionHostPaths.legacySocketPaths`). A run one still holds blocks
    /// a relaunch of its row, Start fresh stops it there, and placement
    /// counts it. Only asked, never started (no CLI path).
    @ObservationIgnored var legacySessionHosts: [SessionHostClient] = []
    /// Whether something may serve a legacy socket: no file, or a file
    /// nothing listens on, is no host. A seam for tests.
    @ObservationIgnored var legacyHostListens: (String) -> Bool = { SessionHostPaths.socketListens($0) }
    @ObservationIgnored var shell: () -> String? = { ProcessInfo.processInfo.environment["SHELL"] }
    /// Whether a "session_file" agent has a transcript for a session id. A seam for tests.
    @ObservationIgnored var transcriptExists: (String) -> Bool = { ClaudeTranscript.exists(sessionID: $0) }
    /// Whether a "rollout" agent has a rollout for a session id
    /// (`CodexRollout`), given the path its SessionStart stored; throws when
    /// its sessions folder could not be listed. A seam for tests.
    @ObservationIgnored var rolloutExists: (_ sessionID: String, _ storedPath: String?, _ codexHome: URL?) throws -> Bool = {
        try CodexRollout.exists(sessionID: $0, storedPath: $1, codexHome: $2)
    }
    /// Whether a "session_state" agent has an event log for a session id
    /// (`SessionStateTranscript`), given the path its hook stored. A seam for tests.
    @ObservationIgnored var sessionStateExists: (_ sessionID: String, _ storedPath: String?, _ home: URL?) -> Bool = {
        SessionStateTranscript.exists(sessionID: $0, storedPath: $1, home: $2)
    }
    /// `watchtower workbench launch-args` for a `launch_via_cli` agent's
    /// session of a workbench (`WorkbenchCLI.launchArgs`), which also writes
    /// the files the row's session needs; `session` names its id only for an
    /// agent launched per session (`AgentRow.perSessionLaunch`). Nil when
    /// there is no CLI to ask.
    @ObservationIgnored var agentLaunchArgs: LaunchArgsCall?
    /// The mark a row's latest run left before its agent started
    /// (`TerminalSessionQueries.runMark`), for the agents whose runs do.
    @ObservationIgnored var runMark: ((_ rowID: Int64) throws -> String?)?
    /// Where a covered session's first prompt waits (`HeldPromptQueries`).
    @ObservationIgnored var heldPrompts: HeldPromptStore?
    /// The prompts the launches being started stored, by row, for `run`.
    @ObservationIgnored var heldLaunches: [Int64: HeldPromptLaunch.Held] = [:]
    /// Puts what one per-session launch says about the agent's hooks (nil:
    /// they went in) into the row's start notice (`HookNotice.record`),
    /// before the process starts, as Go's start does, while the row is still
    /// at `launchGen` (nil: whatever it is at). A failure is logged and
    /// the launch goes on: the next launch writes the sentence again.
    @ObservationIgnored var recordHookNotice: (
        (_ row: Int64, _ launchGen: Int64?, _ agent: AgentKind, _ sentence: String?) async -> Void
    )?
    /// Start fresh's row hooks per row, for its launch (`FreshStartHooks`).
    @ObservationIgnored var freshStartHooks: [Int64: FreshStartHooks] = [:]
    /// The Start fresh of each row not yet settled (`FreshStartClaim`).
    @ObservationIgnored var unsettledFreshStarts: [Int64: FreshStartClaim] = [:]
    /// The press that has each row next.
    @ObservationIgnored var nextFreshStarts: [Int64: FreshStartClaim] = [:]
    /// `launch_via_cli` launches waiting for their `launch-args`, by row; a close
    /// meanwhile drops the entry, and the launch then starts nothing.
    @ObservationIgnored private var pendingLaunches: [Int64: Int] = [:]
    /// Opens of a row under way (`takeOpen`), from before their write to the
    /// row until their launch is registered or they gave up. `joined`: the
    /// switch ticket of the latest open that came meanwhile.
    @ObservationIgnored private var openings: [Int64: (token: Int, joined: Int?)] = [:]
    /// What an open of a row does here: launches it, joins the launch that is
    /// under way (it then only focuses the row), or finds it running.
    enum OpenTurn: Equatable { case launches(Int), joins, shown }
    /// Tests only: an open of the row has taken this turn.
    @ObservationIgnored var onTakeOpen: ((Int64, OpenTurn) -> Void)?
    /// Sessions whose last launch found no binary for their agent
    /// (`launch-args` exit 3): the typed cause behind their `.unavailable`
    /// text. Gone with the next launch attempt or the session.
    @ObservationIgnored private(set) var missingAgent: [Int64: AgentKind] = [:]
    /// What `launch-args` said the owner should know about a session's last
    /// launch (`AgentLaunchArgs.notice`). Gone with the next launch attempt
    /// or the session.
    @ObservationIgnored private(set) var launchNotice: [Int64: String] = [:]
    /// Every process exit, after `states` records it (the VM's resume-failure
    /// check and placed-session cleanup): session id, exit code, and whether
    /// it is not the session's own exit — Watchtower closed the terminal
    /// (`close`/`closeAll`, which drop the process before signalling it), or
    /// the run never started (`neverStarted`: the session host could not
    /// be reached), so no PROJ-18 cleanup follows it. One subscriber.
    @ObservationIgnored var onSessionExit: ((_ id: Int64, _ code: Int32?, _ closedByApp: Bool) -> Void)?
    /// Every process exit too, by session row id, for a subscriber that
    /// outlives the workbench view model (`AutomationSessionCenter`).
    @ObservationIgnored var onRowExit: ((_ id: Int64) -> Void)?
    /// A row's process was launched here, or a live run of it adopted from
    /// the session host. One subscriber.
    @ObservationIgnored var onRowRunning: ((_ row: TerminalSession) -> Void)?
    /// A ⌘-clicked `path:line` in a workbench session's terminal, resolved
    /// inside its folder (`TerminalPathLinks`): workbench id, session id,
    /// location.
    @ObservationIgnored var onPathLink: ((Int64, Int64, TerminalPathLinks.Location) -> Void)?
    /// The folder a workbench session's `path:line` links resolve in — its
    /// code root (board #565: its worktree when proven): workbench id,
    /// session id. nil, or no answer, = the session's own folder.
    @ObservationIgnored var pathLinkRoot: ((Int64, Int64) -> String?)?
    /// The ask an `ask #N` in a workbench session's terminal names, when it
    /// is that workbench's (board #500): workbench id, ask id.
    @ObservationIgnored var askLinkLookUp: ((Int64, Int64) async -> OwnerAsk?)?
    /// An `ask #N` clicked there: workbench id, ask id.
    @ObservationIgnored var onAskLink: ((Int64, Int64) -> Void)?
    @ObservationIgnored private let signaller: ProcessGroupSignaller

    init(
        makeProcess: (() -> (any TerminalSessionProcess)?)? = nil,
        signaller: ProcessGroupSignaller = .live
    ) {
        // A placeholder: the default factory below captures `self`, which
        // needs every stored property initialised first.
        self.makeProcess = { nil }
        self.signaller = signaller
        self.makeProcess = makeProcess ?? { [weak self] in
            guard let self, let client = sessionHost ?? sessionHostClient else { return nil }
            return makeHosted(client)
        }
    }

    /// The pane's text for a session that could not open because no
    /// session host client exists to launch it through.
    static let noSessionHostReason = "[Watchtower] \(HostedTerminalSession.hostNotRunningReason)"

    /// The connection `startSessionHost` began; a reattach waits for it.
    @ObservationIgnored private(set) var sessionHostConnection: Task<Void, Never>?

    /// Begins `connectSessionHost` once per app run, so a caller that comes
    /// after it can wait for the connection (`sessionHostConnection`).
    func startSessionHost(_ makeClient: @escaping () -> SessionHostClient) {
        guard sessionHostConnection == nil else { return }
        sessionHostConnection = Task { await self.connectSessionHost(makeClient) }
    }

    private func makeHosted(_ client: SessionHostClient) -> HostedTerminalSession {
        HostedTerminalSession(
            client: client,
            scope: { [weak self] in self?.sessionHostScope ?? "" },
            agent: { [weak self] row in self?.rows[row]?.kind.agent?.rawValue ?? "" },
            watch: { [weak self] row in self?.watchSpec(row: row) }
        )
    }

    /// Connects to the session host once per app run: a second call (the
    /// database wired again) reuses the first client and its connection.
    func connectSessionHost(_ makeClient: () -> SessionHostClient) async {
        guard sessionHostClient == nil else { return }
        let client = makeClient()
        sessionHostClient = client
        sessionHost = await client.ensureRunning() ? client : nil
    }

    /// The session host client, connected: the one that answered at launch,
    /// or the launch's client asked to connect (or start a host) once more.
    /// nil when no client was begun or no host answers.
    func connectedSessionHost() async -> SessionHostClient? {
        guard let client = sessionHost ?? sessionHostClient, await client.ensureRunning() else { return nil }
        sessionHost = client
        return client
    }

    var liveIDs: Set<Int64> {
        Set(states.compactMap { $0.value == .running ? $0.key : nil }).union(extraHostRuns.keys)
    }

    /// Whether a session host client was begun, answering or not.
    var hasSessionHostClient: Bool { (sessionHost ?? sessionHostClient) != nil }

    /// Sets row `row`'s other live runs, keeping `session` known meanwhile;
    /// once none is left, a row nothing else holds is let go of.
    func setExtraHostRuns(_ runs: [SessionHostSessionInfo], row: Int64, session: TerminalSession? = nil) {
        extraHostRuns[row] = runs.isEmpty ? nil : runs
        if !runs.isEmpty, rows[row] == nil, let session { rows[row] = session }
        if runs.isEmpty, processes[row] == nil, states[row] == nil, pendingLaunches[row] == nil { rows[row] = nil }
    }

    /// The launch's reattach of the session host's runs is done (or there
    /// was nothing to reattach): from then on `liveIDs` holds every run
    /// that survived the restart. Set once by
    /// `WorkbenchesViewModel.startHostReattach`; the phone's permission
    /// expiry waits for it (#517).
    @ObservationIgnored private(set) var hostRunsSettled = false

    func markHostRunsSettled() {
        hostRunsSettled = true
    }

    /// The live agent sessions (`claude` or `codex`) — the ones whose
    /// workbench hooks report a state, and a live run of a kind this build
    /// does not know (a newer version's, adopted from the host: it may be an
    /// agent, so placement and the branch guard count it, A7b).
    var liveAgentIDs: Set<Int64> {
        let live = liveIDs
        return Set(rows.values.filter { $0.kind.mayRunAgent && live.contains($0.id) }.map(\.id))
    }

    var rowsForCodexScreen: Set<Int64> {
        liveIDs.filter { rows[$0]?.kind.agent?.session.reportsTerminalPermissionPrompt == true }
    }

    /// The live agent rows of `projectID`, as they were started.
    func liveAgentRows(ofWorkbench projectID: Int64) -> [TerminalSession] {
        let live = liveAgentIDs
        return rows.values.filter { $0.projectID == projectID && live.contains($0.id) }
    }

    func process(for sessionID: Int64) -> (any TerminalSessionProcess)? {
        processes[sessionID]
    }

    func setWorkchatStartupTerminal(_ shown: Bool, sessionID: Int64, run: Int) {
        guard runs[sessionID] == run else { return }
        let shownRun = shown ? run : nil
        if workchatStartupRuns[sessionID] != shownRun { workchatStartupRuns[sessionID] = shownRun }
    }

    /// Sessions of `projectID` this center holds a process for (running or not).
    func sessionIDs(ofWorkbench projectID: Int64) -> Set<Int64> {
        Set(rows.values.filter { $0.projectID == projectID }.map(\.id))
    }

    /// The project's active session — the one the Terminal toggle shows
    /// first: its most recently focused live agent session.
    func activeSession(projectID: Int64) -> TerminalSession? {
        TerminalSessionPolicy.activeSession(
            rows.values.filter { $0.projectID == projectID }, live: liveIDs, lastFocused: focusOrder
        )
    }

    /// Whether an agent session (Claude Code or Codex) this app runs works in
    /// the files a branch switch swaps: a live agent row of the workbench, or one (a
    /// standalone terminal, another workbench) whose folder is the
    /// repository's work tree or inside it — a workbench in a subfolder
    /// shares one checkout with the repository root and every sibling
    /// package. Symlinks are resolved on both sides (`/tmp` is
    /// `/private/tmp`). The branch switch's agent guard (#233); a `claude`
    /// in the owner's own terminal app is not seen (v1 limit).
    ///
    /// Since board #565 a row of the workbench counts by `place` (its
    /// session's place, spec §5.3): in the work tree when its folder (the
    /// main folder, or its worktree) is that work tree; anywhere — maybe
    /// here — when its place is unknown or removed, so the confirmation is
    /// skipped only for a session proven to work elsewhere. The default
    /// knows no place: every row of the workbench counts, as before.
    func hasLiveAgentSession(
        workbenchID: Int64,
        workTree: String,
        place: (Int64) -> SessionPlace = { _ in .unknown }
    ) -> Bool {
        let root = Self.resolvedPath(workTree)
        let prefix = root.hasSuffix("/") ? root : root + "/"
        let inWorkTree = { (path: String) -> Bool in
            let resolved = Self.resolvedPath(path)
            return resolved == root || resolved.hasPrefix(prefix)
        }
        let live = liveIDs
        return rows.values.contains { row in
            // A kind this build does not know may be an agent: a newer
            // version's run adopted from the host counts (A7b).
            guard row.kind.mayRunAgent, live.contains(row.id) else { return false }
            guard row.projectID == workbenchID else { return inWorkTree(row.folderPath) }
            return Self.placeMayBeIn(place(row.id), mainFolder: row.folderPath, root: root, inWorkTree: inWorkTree)
        }
    }

    /// Whether a workbench row whose agent works at `place` may work in the
    /// work tree `root`. A worktree is that work tree when its top level is
    /// (a worktree nested in the main folder, `.claude/worktrees/<name>`, is
    /// not the main folder's); without a known top level, when its root is
    /// inside it. The main folder is the row's folder.
    private static func placeMayBeIn(
        _ place: SessionPlace, mainFolder: String, root: String, inWorkTree: (String) -> Bool
    ) -> Bool {
        switch place {
        case .unknown, .removed:
            return true
        case .main:
            return inWorkTree(mainFolder)
        case let .worktree(_, folder, status):
            guard !status.topLevel.isEmpty else { return inWorkTree(folder.path) }
            return resolvedPath(status.topLevel) == root
        }
    }

    func focus(_ sessionID: Int64) {
        // Every click reports here: an unchanged order is not reassigned,
        // so it notifies no observer.
        guard focusOrder.last != sessionID else { return }
        focusOrder.removeAll { $0 == sessionID }
        focusOrder.append(sessionID)
    }

    struct KeyboardFocusRequest: Equatable {
        let sessionID: Int64? // nil: dropped with its session's view; the serial stays, so none repeats
        let serial: Int
        var since: Int? // the asking gesture's TerminalContainerView.keyboardEventCount
    }

    /// Moves the keyboard into the session's terminal once its host is on screen — also when
    /// that host shows it already, where attaching moves no focus (Go to… took it). `since`: #1150.
    func requestKeyboardFocus(_ sessionID: Int64, since: Int? = nil) {
        keyboardFocusRequest = KeyboardFocusRequest(sessionID: sessionID, serial: (keyboardFocusRequest?.serial ?? 0) + 1, since: since)
    }
    private func dropKeyboardRequest() { keyboardFocusRequest = keyboardFocusRequest.map { .init(sessionID: nil, serial: $0.serial) } }

    /// An ask switched from the keyboard (J / K in the drawer, Return on a
    /// card, board #412) puts `sessionID` on screen: its next attach leaves
    /// the keyboard where it is, so keys meant for the asks never land in
    /// the agent's input as an owner draft.
    func keepKeyboardOnAttach(_ sessionID: Int64, now: Date = Date()) {
        keepKeyboardUntil[sessionID] = now.addingTimeInterval(Self.keepKeyboardWindow)
    }

    /// Taken by the host on an attach: whether that attach leaves the
    /// keyboard alone. Once only, and only within the window.
    func takeKeepKeyboard(_ sessionID: Int64, now: Date = Date()) -> Bool {
        guard let until = keepKeyboardUntil.removeValue(forKey: sessionID) else { return false }
        return now < until
    }

    /// The latest request's serial when it is for `sessionID`.
    func keyboardFocusSerial(for sessionID: Int64) -> Int? {
        keyboardFocusRequest.flatMap { $0.sessionID == sessionID ? $0.serial : nil }
    }

    // MARK: A v1-only session host: the app types the line itself

    // A host older than v2 has no `Deliver`. Sessions outlive an app update,
    // so the host the update leaves running may be v1 until its sessions end
    // (Go hub phase 3 Task 19 restarts it once). Its lines are typed here,
    // exactly as before v2: the same PROJ-12 algorithm, guarded by the Swift
    // tests that run on a v1 fake (`FakeTerminalSession.hostDelivers =
    // false`); the v2 host's twin is `internal/sessionhost/deliver.go`.

    enum PromptDelivery: Equatable {
        /// Pasted into the agent's input, no Return (`typeLocally` decides
        /// whether one follows).
        case sent
        /// Bracketed paste was off: the line is on the clipboard instead.
        case copied
        /// Nothing running: the next session gets it from `workbench brief`.
        case noSession
    }

    /// The paste step of `typeLocally`: one prompt text into a running
    /// session, never followed by Enter and never as keystrokes — a
    /// bracketed paste when the session enabled that mode, otherwise the
    /// clipboard (the owner pastes with ⌘V). Typed digits or an Enter could
    /// answer a pending permission prompt the owner has not seen. Never
    /// starts a session. `keepingLineBreaks` keeps a multi-line text (a code
    /// question's hand-off) as several lines inside the one paste.
    func sendPrompt(
        _ line: String, sessionID: Int64, keepingLineBreaks: Bool = false, keepingFormatCharacters: Bool = false
    ) -> PromptDelivery {
        guard states[sessionID] == .running, let process = processes[sessionID] else { return .noSession }
        answerHints[sessionID] = nil
        switch WorkbenchCommentPrompt.terminalPayload(line, bracketedPaste: process.bracketedPasteMode,
                                                      keepingLineBreaks: keepingLineBreaks,
                                                      keepingFormatCharacters: keepingFormatCharacters) {
        case let .paste(bytes):
            clipboardHints.remove(sessionID)
            clearPasteHint(sessionID, pasted: true)
            process.sendInput(bytes)
            drafts[sessionID, default: DraftModel()].appPasted(endingInBackslash: DraftModel.pasteEndsInBackslash(bytes))
            return .sent
        case let .clipboard(text):
            copyToClipboard(text)
            clearPasteHint(sessionID, pasted: false)
            clipboardHints.insert(sessionID)
            return .copied
        }
    }

    /// `deliver` into a run whose host is v1-only: `text` pasted
    /// (`sendPrompt`), then a Return only while `canSubmit` holds and the
    /// prompt held no text before the paste (`drafts`, or a line in
    /// its pause, `pendingReturns`) — both checked before the pause and
    /// again after it, after `refresh` — and only into the same process run
    /// (`runs`), as a write of its own after `delay` (nil: the profile's
    /// `pasteSettle`). An owner's submitting Return during the pause sent
    /// the line, unless the read after it failed or shows a dialog
    /// (`inputAnswersDialog`). Otherwise the paste waits for the owner's own
    /// Return, and the session holds a draft until then; a line sharing the
    /// prompt with other text says so (`sharedPrompts`).
    func typeLocally(
        _ text: String,
        sessionID: Int64,
        keepingLineBreaks: Bool,
        keepingFormatCharacters: Bool,
        delay: Duration?,
        refresh: () async -> Bool,
        submitIf canSubmit: () -> Bool
    ) async -> HandoffDelivery {
        // A running session always has its run: the line never goes
        // untracked by run.
        guard states[sessionID] == .running, let run = runs[sessionID],
              let process = processes[sessionID] else { return .noSession }
        let promptWasEmpty = drafts[sessionID]?.holdsText != true && !pendingReturns.contains(run)
        // Read before the paste, which clears the bars it names.
        let heldBack = promptWasEmpty ? nil : heldBackBeforePause(sessionID, run: run)
        switch sendPrompt(text, sessionID: sessionID, keepingLineBreaks: keepingLineBreaks,
                          keepingFormatCharacters: keepingFormatCharacters) {
        case .noSession: return .noSession
        case .copied: return .copied
        case .sent: break
        }
        // The pair of `promptWasEmpty`: whether the line ends up next to
        // other text not submitted.
        var besideText = !promptWasEmpty
        if let heldBack {
            logWithheld(sessionID, heldBack)
        } else if !canSubmit() {
            logWithheld(sessionID, "the session's state, before the pause")
        } else if Self.lineEndsInBackslash(SessionDeliverLine(
            text: text, keepLineBreaks: keepingLineBreaks, keepFormat: keepingFormatCharacters, submitIf: true
        )) {
            logWithheld(sessionID, "the line ends in a backslash: a Return would be a line break")
        } else {
            let pause = delay ?? inputProfile(sessionID).pasteSettle
            if let delivery = await returnAfterPause(process, sessionID: sessionID, run: run, delay: pause,
                                                     refresh: refresh, canSubmit: canSubmit) {
                return delivery
            }
            // An owner key or another delivery landed during the pause.
            besideText = drafts[sessionID]?.holdsText == true
        }
        // The line sits in the prompt unsubmitted: the next line must not
        // submit it with its own Return.
        leaveDraftInexact(sessionID)
        pasteHints.insert(sessionID)
        if besideText { sharedPrompts.insert(sessionID) }
        return .pasted
    }

    /// Why the prompt held text before the paste, for the log: a bar still
    /// asking for a Return means a line of ours is what it holds.
    private func heldBackBeforePause(_ sessionID: Int64, run: Int) -> String {
        if pendingReturns.contains(run) { return "another line waits for its Return" }
        let lineLeftTyped = pasteHints.contains(sessionID) || answerHints[sessionID] == .typed
        return lineLeftTyped ? "an earlier line left typed" : "the owner's draft"
    }

    /// `typeLocally`'s pause, the read after it and the Return: the delivery
    /// when the line went (or its run did), nil when it stays typed.
    private func returnAfterPause(
        _ process: any TerminalSessionProcess,
        sessionID: Int64,
        run: Int,
        delay: Duration,
        refresh: () async -> Bool,
        canSubmit: () -> Bool
    ) async -> HandoffDelivery? {
        pendingReturns.insert(run)
        defer {
            pendingReturns.remove(run)
            ownerReturnsInPause.remove(run)
        }
        await signaller.sleep(delay)
        let fresh = await refresh()
        // The Return goes only into the run the line was pasted into.
        guard states[sessionID] == .running, runs[sessionID] == run else {
            logWithheld(sessionID, "the run changed during the pause")
            return .noSession
        }
        switch afterPause(sessionID, run: run, fresh: fresh, canSubmit: canSubmit) {
        case .pressReturn:
            process.sendInput(inputProfile(sessionID).submit)
            drafts[sessionID] = nil // the line went: the prompt is empty
            return .submitted
        case .ownerSent:
            logWithheld(sessionID, "the owner pressed Return during the pause")
            return .submitted
        case let .withheld(reason):
            logWithheld(sessionID, reason)
            return nil
        }
    }

    /// What follows a line's pause in its own run.
    private enum AfterPause {
        case pressReturn
        /// The owner's own Return sent the line.
        case ownerSent
        case withheld(String)
    }

    private func afterPause(_ sessionID: Int64, run: Int, fresh: Bool, canSubmit: () -> Bool) -> AfterPause {
        guard fresh else { return .withheld("the state read after the pause failed") }
        if ownerReturnsInPause.contains(run) {
            // `dialogMayBeUp` may have been up to a second stale when
            // that Return came, so it may have gone into a dialog shown
            // during the pause: re-asked after the read, a dialog keeps the
            // line typed (the bar may be a false one, never a Return of
            // ours). The caller's other conditions do not count — the
            // owner's Return starts a turn, and its `working` may land
            // before the read.
            return dialogMayBeUp(sessionID) || toolCallOpen(sessionID)
                ? .withheld("a permission prompt after the owner's Return in the pause") : .ownerSent
        }
        guard canSubmit() else { return .withheld("the session's state, after the pause") }
        guard !toolCallOpen(sessionID) else { return .withheld("a tool call is open") }
        guard drafts[sessionID]?.holdsText != true else { return .withheld("text reached the prompt during the pause") }
        return .pressReturn
    }
    /// Writes the owner's clipboard (the `.copied` delivery). A seam for tests.
    @ObservationIgnored var copyToClipboard: (String) -> Void = { text in
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    /// One Esc (`0x1B`) into a running session, through the app's input
    /// path (never counted as the owner's): the phone's Interrupt (#517).
    /// False without a running process; the caller checks the agent works.
    func sendInterrupt(sessionID: Int64) -> Bool {
        guard states[sessionID] == .running, let process = processes[sessionID] else { return false }
        process.sendInput([0x1B])
        return true
    }

    /// The pause between a hand-off's paste and its Return in a session of
    /// the registry's primary agent (`AgentInputProfile.pasteSettle`).
    nonisolated static var submitDelay: Duration { primaryAgentInput.pasteSettle }
    /// The same pause for an ask's answer (`AgentInputProfile.submitSettle`).
    nonisolated static var answerSubmitDelay: Duration { primaryAgentInput.submitSettle }
    /// The primary agent's composer profile; `.unidentified` without one.
    nonisolated static var primaryAgentInput: AgentInputProfile {
        AgentInputProfile.for(.primary)
    }

    /// The agent a session runs, from its row; nil for a shell or a session
    /// this center never started.
    func agent(of sessionID: Int64) -> AgentKind? {
        rows[sessionID]?.kind.agent
    }

    /// How lines are typed into the session (spec 2026-10-12 §8): its agent's
    /// profile; `.unidentified` (Claude Code's typing, no exact draft) for none.
    func inputProfile(_ sessionID: Int64) -> AgentInputProfile {
        agent(of: sessionID).map(AgentInputProfile.for) ?? .unidentified
    }

    /// The turn of an open of the row, taken before the open writes to it: a
    /// second launch generation would refuse the first launch's start notice.
    /// `.launches` holds the row until `endOpen`, which every exit of that
    /// open calls; a close (Stop, Start fresh) takes it away.
    func takeOpen(_ id: Int64, ticket: Int?) -> OpenTurn {
        let turn = nextTurn(id, ticket: ticket)
        onTakeOpen?(id, turn)
        return turn
    }

    private func nextTurn(_ id: Int64, ticket: Int?) -> OpenTurn {
        if states[id] == .running { return .shown }
        if openings[id] != nil || pendingLaunches[id] != nil {
            if let ticket { openings[id]?.joined = ticket }
            return .joins
        }
        lastRun += 1
        openings[id] = (lastRun, nil)
        return .launches(lastRun)
    }

    /// Whether the open may still act on the row: false once a close (Stop,
    /// Start fresh, a quit) took its turn away. One that holds no turn of its
    /// own (it joined, found the row running, or is a first start) may.
    func holdsOpen(_ id: Int64, _ turn: OpenTurn?) -> Bool {
        guard case let .launches(token)? = turn else { return true }
        return openings[id]?.token == token
    }

    /// Gives the row back; nothing for an open that holds none, or whose
    /// hold a close took away.
    func endOpen(_ id: Int64, _ turn: OpenTurn?) {
        if case .launches? = turn, holdsOpen(id, turn) { openings[id] = nil }
    }

    /// A Start fresh takes the row from an open under way (`beginFreshStart`).
    func dropOpen(_ id: Int64) { openings[id] = nil }

    /// The switch ticket of the latest open that joined this one.
    func joinedTicket(_ id: Int64, _ turn: OpenTurn?) -> Int? {
        guard case .launches? = turn, holdsOpen(id, turn) else { return nil }
        return openings[id]?.joined
    }

    /// Whether a launch of the row is under way here and not registered yet.
    func isLaunching(_ id: Int64) -> Bool { openings[id] != nil || pendingLaunches[id] != nil }

    /// `start`, first asking `launch-args` for a `launch_via_cli` agent's row
    /// (spec 2026-10-12 §4.2, §7); any other row starts at once, its command
    /// built from the registry recipe with no CLI call. Such a launch needs a
    /// workbench (its MCP server and hooks are the workbench's). No binary
    /// found, or a failed call, launches nothing and says why in
    /// the pane (`.unavailable`). A second call while one waits, or a close
    /// meanwhile, launches nothing. `launchGen`: the row's generation of a
    /// relaunch, for its start notice (`recordHookNotice`). Returns the mode it launched.
    @discardableResult
    func launch(
        _ session: TerminalSession,
        fresh: Bool,
        prompt: String? = nil,
        resume: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
        setup: String? = nil,
        launchGen: Int64? = nil,
        claim: FreshStartClaim? = nil
    ) async -> TerminalLaunch.Mode? {
        guard let agent = session.kind.agent, agent.row?.caps.launchViaCLI == true else {
            return start(session, fresh: fresh, prompt: prompt, setup: setup, claim: claim)
        }
        let id = session.id
        guard states[id] != .running, pendingLaunches[id] == nil, mayStart(id, claim: claim),
              let (workbenchID, agentLaunchArgs) = launchArgsSource(session, agent: agent) else { return nil }
        let perSession = agent.row?.perSessionLaunch == true
        lastRun += 1
        let token = lastRun
        pendingLaunches[id] = token
        let prompt = Self.firstPrompt(fresh ? prompt : nil)
        let look = await lookBeforeLaunch(session, agent: agent, fresh: fresh, prompt: prompt) { self.pendingLaunches[id] == token }
        guard pendingLaunches[id] == token else { return nil }
        guard let look else {
            pendingLaunches[id] = nil
            return nil
        }
        var args: AgentLaunchArgs
        do {
            var asked: AgentLaunchSession
            // Asked once more when the run marker was dropped meanwhile: the
            // files the CLI wrote and the launch's environment must agree (a
            // dropped marker never comes back).
            repeat {
                asked = launchSession(session)
                args = try await agentLaunchArgs(agent, workbenchID, asked)
                // Closed, or replaced by a newer launch, meanwhile: the row's
                // notice is that launch's to write.
                guard pendingLaunches[id] == token else { return nil }
                if perSession { await recordHookNotice?(id, launchGen, agent, args.notice) }
            } while perSession && pendingLaunches[id] == token && launchSession(session) != asked
        } catch {
            guard pendingLaunches[id] == token else { return nil }
            pendingLaunches[id] = nil
            if case let .agentNotFound(agent)? = error as? WorkbenchCLIError { missingAgent[id] = agent }
            states[id] = .unavailable(error is WorkbenchCLIError ? error.localizedDescription
                : "Could not prepare the \(agent.displayName) launch: \(error.localizedDescription)")
            return nil
        }
        guard pendingLaunches[id] == token else { return nil }
        let hold = await holdBeforeStart(session, agent: agent, args: args, prompt: prompt, look: look)
        // Closed meanwhile: a stored prompt stays on the row for its next start.
        guard pendingLaunches[id] == token else { return nil }
        pendingLaunches[id] = nil
        guard case let .start(held) = hold else {
            if case let .refused(reason) = hold { refuseLaunch(session, reason: reason) }
            return nil
        }
        heldLaunches[id] = held
        let mode = start(
            session, fresh: fresh, prompt: held == nil ? prompt : nil, launchArgs: args, resume: resume, setup: setup, claim: claim
        )
        await settleHeldLaunch(id)
        if mode != nil { launchNotice[id] = args.notice }
        return mode
    }

    /// What `launch` asks for the row's launch arguments; nil, the row
    /// `.unavailable`, when it cannot.
    private func launchArgsSource(_ session: TerminalSession, agent: AgentKind) -> (Int64, LaunchArgsCall)? {
        let id = session.id
        rows[id] = session
        missingAgent[id] = nil
        launchNotice[id] = nil
        guard let workbenchID = session.projectID else {
            states[id] = .unavailable("\(agent.displayName) sessions run in a workbench.")
            return nil
        }
        guard let agentLaunchArgs else {
            states[id] = .unavailable("\(agent.displayName) cannot be launched: the watchtower CLI is not available.")
            return nil
        }
        // The CLI writes files under the session's id: checked before it is asked.
        if agent.session.caps.appSessionID, chosenSessionID(session, agent: agent) == nil { return nil }
        return (workbenchID, agentLaunchArgs)
    }

    /// The row as `launch-args` is told about it: the same run marker and
    /// origin the process gets (`run`). The row alone for an agent not
    /// launched per session.
    private func launchSession(_ session: TerminalSession) -> AgentLaunchSession {
        guard session.kind.agent?.row?.perSessionLaunch == true else { return AgentLaunchSession(rowID: session.id) }
        let marker = runMarker(session)
        return AgentLaunchSession(sessionID: session.agentSessionID, rowID: session.id,
                                  automationRunID: marker.run, isBackground: !marker.origin.isEmpty)
    }

    /// The automation run and the background origin a launch of the row
    /// carries; none once its marker was dropped (`dropAutomationRun`).
    private func runMarker(_ session: TerminalSession) -> (run: Int64?, origin: [String]) {
        droppedRunMarkers.contains(session.id) ? (nil, []) : (session.automationRunID, session.agentOriginEnvironment)
    }

    /// The row's app-chosen session id; nil, the row `.unavailable`, when it
    /// holds none in the agent's format.
    private func chosenSessionID(_ session: TerminalSession, agent: AgentKind) -> String? {
        if let id = session.agentSessionID, agent.session.isValidSessionID(id) { return id }
        states[session.id] = .unavailable("This session has no valid \(agent.displayName) session id.")
        return nil
    }

    /// Shows `session` as `.unavailable(reason)` without launching it: a
    /// refusal made before the launch (a worktree that could not return).
    func refuseLaunch(_ session: TerminalSession, reason: String) {
        if states[session.id] == .running { return }
        rows[session.id] = session
        states[session.id] = .unavailable(reason)
    }

    /// Starts the row's process unless it is running. A `claude` row resumes
    /// its stored Claude session (`--resume`) when Claude Code has a
    /// transcript for it; without one (the owner never typed, or the first
    /// start failed) `--resume` would be refused on every Restart, so it
    /// starts the same id anew (`--session-id`, no prompt). `fresh: true` —
    /// the row's first start, or Start fresh after the caller stored a new id
    /// — always uses `--session-id` with the optional fixed `prompt`; either
    /// way the process gets the row id (`TerminalLaunch.sessionRowEnv`), so
    /// the project hook can store the id `/clear` moves Claude Code to. A
    /// `launch_via_cli` row runs its agent as `launch` resolved it (`launchArgs`): it resumes
    /// a stored id whose rollout exists, and otherwise starts a new Codex
    /// session (`newAgent` with no id; the caller drops the stored id first). A
    /// `shell` row runs the login shell alone. After an exit it relaunches in
    /// the same process view (scrollback kept). A missing folder or a stored
    /// id not of its agent's format (it goes into a shell command)
    /// launches nothing. Returns the mode it launched, nil when it launched
    /// nothing.
    @discardableResult
    func start(
        _ session: TerminalSession,
        fresh: Bool,
        prompt: String? = nil,
        launchArgs: AgentLaunchArgs? = nil,
        resume: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
        setup: String? = nil,
        claim: FreshStartClaim? = nil
    ) -> TerminalLaunch.Mode? {
        let id = session.id
        if states[id] == .running || !mayStart(id, claim: claim) { return nil }
        // Recorded before the guards, so an unavailable session is still
        // found — and cleaned up — by its project.
        rows[id] = session
        if launchesHeldForHostRestart {
            states[id] = .unavailable(Self.launchHeldReason)
            return nil
        }
        if let unsupported = session.kind.unsupportedMessage {
            // A kind this build has no adapter for runs nothing: never a
            // shell, never Claude Code in its place (A7b).
            states[id] = .unavailable(unsupported)
            return nil
        }
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: session.folderPath, isDirectory: &isDirectory),
              isDirectory.boolValue else {
            states[id] = .unavailable("The folder \(session.folderPath) no longer exists.")
            return nil
        }
        guard let mode = mode(for: session, fresh: fresh, prompt: prompt, resume: resume, launchArgs: launchArgs) else { return nil }
        if let agent = mode.agent, agent.row?.caps.launchViaCLI == true, launchArgs == nil {
            states[id] = .unavailable("\(agent.displayName) cannot be launched without its launch arguments.")
            return nil
        }
        guard let process = processes[id] ?? makeProcess() else {
            states[id] = .unavailable(Self.noSessionHostReason)
            return nil
        }
        run(session, process: process, mode: mode, launchArgs: launchArgs, setup: setup, claim: claim)
        return mode
    }

    /// The launch `start` makes for the row; nil (the row `.unavailable`)
    /// for the row of an agent whose id the app chooses
    /// (`AgentSessionCaps.appSessionID`) without a valid id. The row of an
    /// agent that mints its own resumes as `resume` says when the caller
    /// decided it (`resumesStoredID`, one walk of the transcript tree); else
    /// it looks for the transcript here.
    private func mode(
        for session: TerminalSession,
        fresh: Bool,
        prompt: String?,
        resume: Bool?, // swiftlint:disable:this discouraged_optional_boolean
        launchArgs: AgentLaunchArgs?
    ) -> TerminalLaunch.Mode? {
        guard let agent = session.kind.agent else { return .shell }
        if agent.session.caps.appSessionID {
            guard let uuid = chosenSessionID(session, agent: agent) else { return nil }
            if fresh { return .newAgent(agent, sessionID: uuid, prompt: prompt) }
            // The CLI looked in the agent's own home (Go `sessionstart.resumes`): a
            // session it never created has nothing to resume, unless its hook
            // stored a transcript path.
            let resumes = if agent.row?.perSessionLaunch == true, let launchArgs {
                !launchArgs.neverRan || !(session.transcriptPath ?? "").isEmpty
            } else {
                hasTranscript(session)
            }
            return resumes ? .resumeAgent(agent, sessionID: uuid) : .newAgent(agent, sessionID: uuid, prompt: nil)
        }
        if !fresh, let id = session.agentSessionID, agent.session.isValidSessionID(id),
           resume ?? hasTranscript(session) {
            return .resumeAgent(agent, sessionID: id)
        }
        return .newAgent(agent, sessionID: nil, prompt: fresh ? prompt : nil)
    }

    private func run(
        _ session: TerminalSession,
        process: any TerminalSessionProcess,
        mode: TerminalLaunch.Mode,
        launchArgs: AgentLaunchArgs?,
        setup: String?,
        claim: FreshStartClaim?
    ) {
        wire(process, session: session, startedAt: now())
        if let hooks = freshStartHooks[session.id], hooks.claim === claim {
            freshStartHooks[session.id] = nil
            var prepare: (@MainActor () async throws -> TerminalLaunch)?
            // Another agent's arguments do not depend on the row's conversation.
            if launchArgs != nil, session.kind.agent?.row?.caps.preparesSession == true {
                prepare = { [weak self] in
                    guard let self else { throw CancellationError() }
                    let again = try await self.launchArgsAgain(session)
                    return self.terminalLaunch(session, mode: mode, launchArgs: again, setup: setup)
                }
            }
            hand(hooks, to: process, of: session.id, prepare: prepare)
        }
        let held = heldLaunches.removeValue(forKey: session.id)
        (process as? HostedTerminalSession)?.takeBackPrompt = held.map { held in
            { [weak self, id = session.id] in await self?.takeBack(held, row: id) }
        }
        process.start(terminalLaunch(session, mode: mode, launchArgs: launchArgs, setup: setup))
        onRowRunning?(session)
    }

    private func terminalLaunch(
        _ session: TerminalSession, mode: TerminalLaunch.Mode, launchArgs: AgentLaunchArgs?, setup: String?
    ) -> TerminalLaunch {
        let marker = runMarker(session)
        return .make(shell: shell(), folder: session.folderPath, mode: mode, rowID: session.id, launchArgs: launchArgs, setup: setup,
                     automationRunID: marker.run, originEnvironment: marker.origin)
    }

    /// `launch-args` once more for the row of a running launch (a Start fresh
    /// retry): the CLI prepares the files for the id the row holds now.
    private func launchArgsAgain(_ session: TerminalSession) async throws -> AgentLaunchArgs {
        guard let agent = session.kind.agent, let workbenchID = session.projectID, let agentLaunchArgs else {
            throw WorkbenchCLIError.refused("the watchtower CLI is not available")
        }
        let args = try await agentLaunchArgs(agent, workbenchID, launchSession(session))
        // An arming may have come since the first answer: the host is asked again.
        _ = try await holdPrompt(session, agent: agent, args: args, prompt: nil, mark: .success(""))
        return args
    }

    /// Registers `process` as the row's current run, `.running` from
    /// `startedAt`: exit, owner input and focus, links, and a fresh run's
    /// prompt state. The caller then starts or attaches it.
    private func wire(_ process: any TerminalSessionProcess, session: TerminalSession, startedAt started: Date) {
        let id = session.id
        rows[id] = session
        process.onExit = { [weak self, weak process] code in
            guard let self else { return }
            // The owner's stop (the host's requested exit) is the app's too.
            let closedByApp = process.map { self.processes[id] !== $0 || $0.neverStarted || $0.exitRequested } ?? true
            if let process, processes[id] === process { workchatStartupRuns[id] = nil }
            states[id] = .exited(code)
            hostLinks[id] = nil
            rememberHeldReturn(id, run: (process as? HostedTerminalSession)?.key?.run)
            answerHints[id] = nil
            // A session being closed is not followed any more (`onDeliveryEvent` below): a Return pressed meanwhile was missed.
            endHeldReturnWithItsRun(id, seenToEnd: process.map { self.processes[id] === $0 } ?? false)
            onSessionExit?(id, code, closedByApp)
            onRowExit?(id)
        }
        process.onOwnerInput = { [weak self] bytes in self?.ownerInput(id, bytes) }
        hostLinks[id] = nil
        // Its hook plugin's run marks itself; any other agent's first hook does.
        let marks = session.kind.agent?.row?.caps.hookPlugin == true
        (process as? HostedTerminalSession)?.waitsForHost = Self.waitsForHost(session)
        (process as? HostedTerminalSession)?.runMark = marks ? runMark.map { read in { try read(id) } } : nil
        (process as? HostedTerminalSession)?.onHostLinkChange = { [weak self, weak process] link in
            guard let self, let process, processes[id] === process else { return }
            hostLinks[id] = link == .connected ? nil : link
            hostLinkMoved(id, connected: link == .connected)
        }
        process.onDeliveryEvent = { [weak self, weak process] event in
            guard let self, let process, processes[id] === process else { return }
            deliveryEvent(id, event)
        }
        // A click into one terminal of a split makes it the active session.
        process.onOwnerFocus = { [weak self] in self?.focus(id) }
        processes[id] = process
        if let workbenchID = session.projectID {
            // ⌘-click on `path:line` in a workbench session opens Files;
            // the path resolves in the session's code root (board #565).
            let folder = session.folderPath
            process.setPathLinkHandler(
                folder: { [weak self] in self?.pathLinkRoot?(workbenchID, id) ?? folder },
                open: { [weak self] location in self?.onPathLink?(workbenchID, id, location) }
            )
            // `ask #N` links to that ask of this workbench (board #500).
            process.setAskLinkHandler(
                lookUp: { [weak self] askID in await self?.askLinkLookUp?(workbenchID, askID) },
                open: { [weak self] askID in self?.onAskLink?(workbenchID, askID) }
            )
        }
        startedAt[id] = started
        lastRun += 1
        runs[id] = lastRun
        workchatStartupRuns[id] = nil
        // A new run starts with an empty prompt: no line of the last run
        // waits for a Return there (board #389), and its host has no hint.
        clearPromptDraft(id)
        pasteHints.remove(id)
        endHeldReturnWithItsRun(id, seenToEnd: false)
        sentPromptHints[id] = nil
        states[id] = .running
    }

    // MARK: Reattach at launch (board #496)

    /// Takes over a run the session host still holds for `session` — one
    /// started before the app last quit or was updated — as `.running`,
    /// without launching anything: no `TerminalLaunch`, no `--resume`, no
    /// new process. `startedAt` is the host's, so a hook state stamped
    /// during the run stays trusted. An exited run is adopted the same way
    /// and reports its exit once the replay is in. Nothing happens while the row already
    /// runs here or no host is connected. On a v1-only host the adopted run's draft mirror is inexact.
    func adopt(_ session: TerminalSession, info: SessionHostSessionInfo) {
        guard let host = sessionHost, states[session.id] != .running else { return }
        let process: HostedTerminalSession
        if let hosted = processes[session.id] as? HostedTerminalSession {
            process = hosted
        } else {
            // A process of an earlier, ended run that is not the host's
            // client's: its view leaves the pane for the adopted one.
            if let earlier = processes.removeValue(forKey: session.id) {
                if keyboardFocusRequest?.sessionID == session.id { dropKeyboardRequest() } // as `forget`
                earlier.onExit = nil
                earlier.onOwnerInput = nil
                earlier.onOwnerFocus = nil
                earlier.onDeliveryEvent = nil
                earlier.detach()
            }
            process = makeHosted(host)
        }
        wire(process, session: session, startedAt: Date(timeIntervalSince1970: Double(info.startedAtMs) / 1000))
        restoreHeldReturn(session.id, info: info)
        // The run's prompt may hold text typed before the restart. A v2 host knows it and holds a line by itself,
        // so the mirror starts exact and empty; with a v1-only host the Mac types and adds its own Return, so the
        // mirror cannot vouch for an empty prompt until a submit (final review, codex #1) — nor for what precedes the
        // cursor: a saved prompt ending in `\` makes the owner's Return a line break (#2386 N1).
        if !process.hostDelivers { drafts[session.id, default: DraftModel()].markUnknown() }
        process.attach(info)
        if !info.exited { onRowRunning?(session) }
    }

    /// Sorts out what the host listed at launch against the rows that still
    /// exist (`rows`, by id). Only runs of this workspace's scope
    /// (`sessionHostScope`, or "" from an older host) are touched: row ids
    /// of another workspace's database mean other rows. A running run of a
    /// row this center does not run yet is adopted (the newest, when the
    /// host holds several). The newest exited run of a row nothing runs for
    /// is adopted too, so the pane shows its last output: its session
    /// reports the exit once through `onSessionExit` as a natural exit and
    /// forgets it; every other exited run is forgotten here. A running run
    /// whose row is gone is stopped (hang-up, then kill after `killGrace`)
    /// and forgotten in `strayStops`, which the caller need not wait for.
    /// A running run of a row that still exists is never signalled
    /// (#1086): one the row does not show — an older run beside the adopted
    /// one, or one beside the run the row already shows — may be an agent
    /// still at work, so it is kept in `extraHostRuns` (replaced by each
    /// call) for the owner to stop. Runs this
    /// center already holds are left to their session. Safe to call again:
    /// a second call finds its own runs held.
    func reattach(_ listed: [SessionHostSessionInfo], rows existing: [Int64: TerminalSession]) async {
        guard let host = sessionHost else { return }
        let scope = sessionHostScope
        let unheld = listed.filter { info in
            (info.scope.isEmpty || info.scope == scope)
                && (processes[info.row] as? HostedTerminalSession)?.key != SessionHostAttachRequest(row: info.row, run: info.run)
        }
        var strays: [SessionHostSessionInfo] = []
        var extras: [Int64: [SessionHostSessionInfo]] = [:]
        let running = Dictionary(grouping: unheld.filter { !$0.exited }, by: \.row)
        for (row, runs) in running {
            guard let session = existing[row] else {
                strays += runs
                continue
            }
            var newestFirst = runs.sorted { $0.startedAtMs > $1.startedAtMs }
            if states[row] != .running, let newest = newestFirst.first {
                adopt(session, info: newest)
                newestFirst.removeFirst()
            }
            if !newestFirst.isEmpty {
                NSLog("TerminalCenter: session %lld has %ld other live hosted runs: kept for the owner to stop",
                      row, newestFirst.count)
                extras[row] = newestFirst
            }
        }
        let ended = Set(extraHostRuns.keys).subtracting(extras.keys)
        extraHostRuns = extras
        for id in ended { setExtraHostRuns([], row: id) }
        let exited = Dictionary(grouping: unheld.filter(\.exited), by: \.row)
        var shown: [Int64: String] = [:] // row → the exited run attached
        for (row, runs) in exited {
            guard let session = existing[row], running[row] == nil, processes[row] == nil,
                  let last = runs.max(by: { $0.startedAtMs < $1.startedAtMs }) else { continue }
            adopt(session, info: last)
            shown[row] = last.run
        }
        for info in unheld where info.exited && shown[info.row] != info.run {
            await host.forget(row: info.row, run: info.run)
        }
        guard !strays.isEmpty else { return }
        strayStops = Task {
            await withTaskGroup(of: Void.self) { group in
                for info in strays {
                    group.addTask { @MainActor in _ = await self.stopStray(info, host: host) }
                }
            }
        }
    }

    /// The stops of the last `reattach`'s stray runs (tests await it).
    @ObservationIgnored private(set) var strayStops: Task<Void, Never>?

    /// After a kill, how many `pollStep`s a stray's stop waits for the host
    /// to reap the child, so the host accepts its forget.
    static let reapPolls = 10

    /// Stops a hosted run nothing here shows — its row is gone, or the
    /// owner stopped a row's other run (`stopLiveHostRuns`) — the way
    /// `close` stops a session, then forgets it in the host. A cancelled
    /// stop (Start fresh's retry under Keep Sessions and Quit, PROJ-20)
    /// leaves a live run alone: cancelled before the hang-up it signals
    /// nothing, and cancelled during the grace it never kills; it forgets
    /// only a run that is gone. A run still alive after the kill and its
    /// reap polls is not forgotten either. True only when the run is
    /// confirmed gone (exited, or no pid to signal); false when it left the
    /// run alone or the run outlived the kill.
    @discardableResult
    func stopStray(_ info: SessionHostSessionInfo, host: SessionHostClient) async -> Bool {
        let pid = pid_t(info.pid)
        if pid > 0 {
            if Task.isCancelled { return false }
            signaller.signal(pid, SIGHUP)
            var waited: Duration = .zero
            while waited < Self.killGrace, signaller.isAlive(pid), !Task.isCancelled {
                await signaller.sleep(Self.pollStep)
                waited += Self.pollStep
            }
            if Task.isCancelled, signaller.isAlive(pid) { return false }
            if signaller.isAlive(pid) {
                signaller.signal(pid, SIGKILL)
                for _ in 0..<Self.reapPolls where signaller.isAlive(pid) {
                    await signaller.sleep(Self.pollStep)
                }
            }
            if signaller.isAlive(pid) {
                NSLog("TerminalCenter: run %@ of session %lld is still alive after the kill", info.run, info.row)
                return false
            }
        }
        await forgetReaped(info, host: host)
        return true
    }

    /// The group is gone, but the host may not have reaped the child yet
    /// and refuses to forget a running run: asked again once.
    private func forgetReaped(_ info: SessionHostSessionInfo, host: SessionHostClient) async {
        let forgot = await host.forget(row: info.row, run: info.run)
        if !forgot {
            await signaller.sleep(Self.pollStep)
            await host.forget(row: info.row, run: info.run)
        }
    }

    // MARK: The one-time v1-host restart (go hub spec §8 p. 4b)

    /// Stops one run of a v1 session host for `HostRestartStep` as Stop
    /// Sessions does, then forgets it in the host. The run this center
    /// holds for its row goes through `close`: dropped from `processes`
    /// first, then hung up and killed after `killGrace`, so its exit reports
    /// `closedByApp` and no PROJ-18 cleanup touches its worktree or branch
    /// before the resume. A run nothing here holds (another workspace's, or
    /// one the reattach left) is hung up and killed by pid the same way; an
    /// exited one is only forgotten.
    /// Whether the host forgot the run: a refused forget (the child not
    /// reaped yet) is asked again, up to `reapPolls` times.
    @discardableResult
    func stopForHostRestart(_ info: SessionHostSessionInfo) async -> Bool {
        guard let host = sessionHost else { return false }
        let key = SessionHostAttachRequest(row: info.row, run: info.run)
        let held = (info.scope.isEmpty || info.scope == sessionHostScope)
            && (processes[info.row] as? HostedTerminalSession)?.key == key
        if held {
            await close(sessionID: info.row)
        } else if !info.exited {
            await hangUpUntilGone(pid_t(info.pid))
        }
        for attempt in 0...Self.reapPolls {
            if attempt > 0 { await signaller.sleep(Self.pollStep) }
            if await host.forget(row: info.row, run: info.run) { return true }
        }
        return false
    }

    /// A hang-up, `killGrace`, then SIGKILL and a short wait for the reap.
    private func hangUpUntilGone(_ pid: pid_t) async {
        guard pid > 0 else { return }
        signaller.signal(pid, SIGHUP)
        var waited: Duration = .zero
        while waited < Self.killGrace, signaller.isAlive(pid) {
            await signaller.sleep(Self.pollStep)
            waited += Self.pollStep
        }
        guard signaller.isAlive(pid) else { return }
        signaller.signal(pid, SIGKILL)
        for _ in 0..<Self.reapPolls where signaller.isAlive(pid) {
            await signaller.sleep(Self.pollStep)
        }
    }

    /// While the v1-host restart stops the old host's runs (go hub spec §8
    /// p. 4b step 2), no session launches: a run started then would land on
    /// the host about to go. A launch meanwhile says why in its pane.
    @ObservationIgnored var launchesHeldForHostRestart = false

    static let launchHeldReason = "[Watchtower] Sessions are restarting after the update. Try again in a moment."

    /// A row the v1-host restart found no conversation for (no transcript,
    /// no rollout): shown as a stopped session whose resume failed, the
    /// state a failed `--resume` ends in, so the pane offers Start fresh and
    /// nothing starts it anew on its own.
    func showResumeFailure(_ session: TerminalSession) {
        guard states[session.id] != .running else { return }
        rows[session.id] = session
        states[session.id] = .exited(nil)
    }

    /// The owner closes the session: a hosted run gets the host's Stop
    /// (hang-up, then kill after the host's grace; its exit is `requested`),
    /// any other one — or a run the host cannot stop — a hang-up from here,
    /// then a kill after `killGrace` while it is still alive. Either way its
    /// exit is not the session's own (no PROJ-18 cleanup). Nothing of the row
    /// is launched after it (`cancelBeforeLaunch`).
    func close(sessionID: Int64, by press: FreshStartClaim? = nil) async {
        // The open and the launch under way end here, before any await: one
        // that comes while the run stops (a Restart) is not this close's.
        openings[sessionID] = nil
        // A disconnected run's stop may not reach it: the host is asked again below (#1086).
        let wasDisconnected = hostLinks[sessionID] != nil
        pendingLaunches[sessionID] = nil
        cancelBeforeLaunch(sessionID, by: press)
        guard let process = processes.removeValue(forKey: sessionID) else {
            if extraHostRuns[sessionID] != nil { await stopOtherRuns(of: sessionID) }
            forget(sessionID)
            return
        }
        if states[sessionID] == .running, process.isHosted, await process.requestStop() {
            // The host stops it; the close returns once the run is gone, so
            // nothing after it (a cleanup plan) runs beside a live agent.
            if !(await process.waitForExit(timeout: Self.hostStopWait)) {
                let pid = await process.signalablePID()
                if pid > 0 { signaller.signal(pid, SIGKILL) }
            }
        } else if states[sessionID] == .running {
            await hangUp(process, sessionID: sessionID)
        }
        process.onExit = nil
        process.onOwnerInput = nil
        process.onOwnerFocus = nil
        process.onDeliveryEvent = nil
        process.detach()
        // The row's other live runs go with it (#1086).
        if wasDisconnected || extraHostRuns[sessionID] != nil { await stopOtherRuns(of: sessionID) }
        forget(sessionID)
    }

    /// A close's stop of the row's other live runs (#1086); one the host could not be
    /// asked about stays in `extraHostRuns` (live, its bar shown) and is logged.
    private func stopOtherRuns(of sessionID: Int64) async {
        if let failure = await stopLiveHostRuns(of: sessionID) {
            NSLog("TerminalCenter: session %lld closed, but its other runs could not be stopped: %@", sessionID, failure)
        }
    }

    /// Closes every matching session at once, so the wait is one grace, not
    /// N — the quit path (all) and project delete (that project's ids).
    /// Returns once their pending Start freshes are settled, or after
    /// `freshStartQuitWait`.
    func closeAll(where predicate: (Int64) -> Bool = { _ in true }) async {
        let starting = Set(pendingLaunches.keys).union(openings.keys).union(unsettledFreshStarts.keys)
        let ids = starting.union(processes.keys).union(states.keys).union(extraHostRuns.keys).filter(predicate)
        for id in ids { cancelBeforeLaunch(id) }
        await withTaskGroup(of: Void.self) { group in
            for id in ids {
                group.addTask { @MainActor in await self.close(sessionID: id) }
            }
        }
        await freshStartsSettled(ids, within: Self.freshStartQuitWait)
    }

    /// Lets go of every session for a quit that keeps them (an update, a
    /// logout, the owner's Keep Sessions and Quit; PROJ-20): a hosted
    /// session's connection closes and the host keeps its process running —
    /// it is never signalled — for the next launch to reattach; any other
    /// process is closed as `closeAll` closes it.
    func detachAll() async {
        for id in unsettledFreshStarts.keys { cancelBeforeLaunch(id) }
        // A row's other live runs keep running too (#1086).
        for id in extraHostRuns.keys { setExtraHostRuns([], row: id) }
        for (id, process) in processes {
            guard let hosted = process as? HostedTerminalSession else { continue }
            processes[id] = nil
            hosted.onOwnerInput = nil
            hosted.onOwnerFocus = nil
            hosted.detachFromHost()
            hosted.detach()
            forget(id)
        }
        await closeAll()
    }

    /// The rows' run marker is gone from the database
    /// (`AutomationQueries.disownUnattachedSessions`): their next launch
    /// runs without it.
    func dropAutomationRun(sessionIDs: [Int64]) {
        for id in sessionIDs {
            droppedRunMarkers.insert(id)
            rows[id]?.automationRunID = nil
        }
    }

    private func forget(_ sessionID: Int64) {
        // A Restart's run came up while the close waited: the row is its own.
        guard processes[sessionID] == nil else { return }
        missingAgent[sessionID] = nil
        launchNotice[sessionID] = nil
        states[sessionID] = nil
        // A row with other runs not stopped stays known (workbench delete, live checks).
        if extraHostRuns[sessionID] == nil { rows[sessionID] = nil }
        startedAt[sessionID] = nil
        runs[sessionID] = nil
        workchatStartupRuns[sessionID] = nil
        clearPromptDraft(sessionID)
        ownerKeys[sessionID] = nil
        heldLines[sessionID] = nil
        endHeldReturnWithItsRun(sessionID, seenToEnd: false)
        endedHolds[sessionID] = nil
        sentPromptHints[sessionID] = nil
        clipboardHints.remove(sessionID)
        pasteHints.remove(sessionID)
        answerHints[sessionID] = nil
        hostLinks[sessionID] = nil
        if keyboardFocusRequest?.sessionID == sessionID { dropKeyboardRequest() } // a later view attaches plainly (#1150)
        // `extraHostRuns` stays: only a stop that worked, a reattach or an update's quit drops it.
        focusOrder.removeAll { $0 == sessionID }
    }

    /// The app's own stop: a hang-up of the pid it may signal, then a kill
    /// after `killGrace` while it is still alive.
    private func hangUp(_ process: any TerminalSessionProcess, sessionID: Int64) async {
        let pid = await process.signalablePID()
        guard pid > 0 else { return }
        signaller.signal(pid, SIGHUP)
        var waited: Duration = .zero
        while waited < Self.killGrace, isRunning(sessionID, pid) {
            await signaller.sleep(Self.pollStep)
            waited += Self.pollStep
        }
        if isRunning(sessionID, pid) { signaller.signal(pid, SIGKILL) }
    }

    private func isRunning(_ sessionID: Int64, _ pid: pid_t) -> Bool {
        states[sessionID] == .running && signaller.isAlive(pid)
    }
}

extension TerminalLaunch {
    /// The environment the launch's process starts with in the session
    /// host: SwiftTerm's terminal basics (`TERM=xterm-256color`,
    /// the locale, the owner's `USER`/`HOME`), `SHELL`, then the launch's
    /// own entries. A config file the app was pointed at goes along (Go:
    /// `configScopeEnv`): the session's hooks and MCP server judge by it what
    /// stays on this Mac.
    func processEnvironment(app: [String: String] = Constants.appEnvironment()) -> [String] {
        var processEnvironment = Terminal.getEnvironmentVariables(termName: "xterm-256color")
        processEnvironment.append("SHELL=\(executable)")
        if let path = app[Constants.configPathEnv] { processEnvironment.append("\(Constants.configPathEnv)=\(path)") }
        processEnvironment.append(contentsOf: environment)
        return processEnvironment
    }
}
