import AppKit
import Darwin
import os
import WatchtowerCore

/// A terminal session whose process the session host owns (board #496), so
/// it outlives the app. The view is a `PalettedTerminalView` — SwiftTerm
/// still parses every byte here, so bracketed
/// paste, links, owner input and focus behave as before — but its input and
/// size go to the host, and the host's output is fed into it. One host
/// connection per process run; a relaunch (`start` after an exit) opens a
/// new one with a new run token. A run keeps its session alive until it
/// ends (`keepAlive`): `TerminalCenter.close` drops the session before the
/// host reports the exit, and that exit must still be forgotten in the
/// host (or a hang-up still sent, `hangUpOnBind`).
@MainActor
final class HostedTerminalSession: TerminalSessionProcess {
    private static let logger = Logger(subsystem: Constants.bundleID, category: "SessionHost")

    private let client: SessionHostClient
    /// The workspace scope a launch carries (`SessionHostPaths.scope`), read
    /// at each launch.
    private let scope: () -> String
    /// The agent a launch of a row runs (`claude`, `codex`, "" for a shell),
    /// read at each launch: the host types lines with its input profile.
    private let agent: (Int64) -> String
    /// The host's watch request for a row's launch (`TerminalCenter`'s:
    /// a rollout-watched agent and the workspace database); nil = none.
    private let watch: (Int64) -> SessionHostWatchSpec?
    private let terminal: PalettedTerminalView
    private var transport: (any SessionHostTransport)?
    /// The host's key of the current run.
    private(set) var key: SessionHostAttachRequest?
    /// The host's launch counter of the current run (Launched/Attached);
    /// 0 until the host reported it, or from a v1 host. A delivery and a
    /// stop name it.
    private(set) var launch: UInt64 = 0
    /// The host's delivery events for the current run (v2): the pane's
    /// hints. Main thread.
    var onDeliveryEvent: ((SessionHostDeliveryEvent) -> Void)?
    /// The current run's exit followed a host Stop (the owner stopped it).
    private(set) var exitRequested = false
    /// The Launch or Attach went out on `transport`: input and resizes may
    /// follow it.
    private var requested = false
    /// The host answered Launched or Attached: the connection holds the run.
    private var bound = false
    /// The current run is over (or none started): its output is ignored.
    private var exited = true
    /// A Start fresh launch (#2965), set by `TerminalCenter` for the next
    /// `start` only: a launch the host refuses because another run holds
    /// the row is not attached (that run keeps the conversation Start fresh
    /// replaced). `stillOwns` first: a row launched since Start fresh is
    /// held by a newer run, which is never stopped; the launch ends with
    /// the line and no `undo`. Otherwise `stopLive` stops the winning run
    /// (only the one the refusal named) and waits for its exit or its
    /// forget (nil), or says why it could not; `reclaim` then writes
    /// Start fresh's conversation back over the id the winner's hook
    /// stored, `prepare` makes the launch anew for that conversation, and it
    /// goes again once, if the row is still Start fresh's (`stillOwns`
    /// again: a launch of the row meanwhile ends the retry with the line and
    /// no `undo`; files that could not be prepared end it with their reason
    /// and the `undo`). A second refusal, a stop
    /// that could not be confirmed, and any failure of the retry before its
    /// child starts (a launch error, a connection lost before the launch
    /// went out) show `freshRefusedLine` or the error, run `undo` (the
    /// replaced conversation id back) and end the run without attaching. A
    /// connection lost after the retry's launch went out but before
    /// Launched keeps the `undo` pending: the host's list decides (`lookUp`:
    /// the run token listed → no `undo`, the row stays on the new
    /// conversation; not listed → `undo`), and a pane closed meanwhile runs
    /// it once the host lists the run stopped or gone, never while it runs
    /// (`detach`). A pane closed during the stop ends the run with the
    /// `undo`; a row `reclaim` cannot take back (deleted, marked deleting,
    /// on another conversation, or launched since Start fresh: the newer
    /// launch owns it) ends it with the line and no `undo`.
    ///
    /// One rule for all of these: a Start fresh is settled exactly once
    /// (`settleFresh`), as "its run started" or as "nothing started", and
    /// the second always runs the `undo`, which itself leaves a row a newer
    /// launch took. The first launch is no exception: refused for any reason,
    /// or lost before it went out, it started nothing. The run started once
    /// the host has it; for an agent whose runs mark the row (`runMark`) only
    /// once that mark is there, so such a run that ends without it started
    /// nothing. A launch that went out and was never answered may run, so it
    /// stays unsettled until the host's list says, and an app that lets go
    /// of it first settles it as started. An `undo` that fails is not tried
    /// again: the pane says that the previous conversation was not given back.
    ///
    /// The row's conversation id has these writers while a retry is in
    /// flight: Start fresh's own write and `reclaim` (before the launch),
    /// the retry run's SessionStart hook in Go (`SwitchTerminalAgentSessionID`
    /// for Claude, storing the same Start fresh id over any other;
    /// `SetTerminalAgentSessionID` for Codex, the id it minted over NULL),
    /// another run's hook (a wake's resume of the replaced id), and `undo`.
    /// `undo` writes only over Start fresh's id, so any other id a hook
    /// stored wins; the retry's own Claude hook stores that same id, which
    /// is why `undo` waits for the host's answer rather than run at once.
    /// A launch of the row after Start fresh — a reopen in the Desktop or
    /// in Go, or Start fresh again — bumps the row's `launch_gen` in the
    /// statement or transaction that reads the id; `undo` writes only while
    /// the row still holds the generation Start fresh (or this retry's
    /// `reclaim`) got (`WorkbenchesViewModel.freshStartHooks`), so a late
    /// `undo` never lands under a reopened run.
    /// The Claude hook's guard is only "not already this id", so a late
    /// SessionStart of a retry run that started after all moves the row
    /// back onto Start fresh's id after an `undo`: the row then names the
    /// conversation that run opened.
    struct FreshStart {
        /// Throws when the row could not be read, which is not a lost row:
        /// the winner is not stopped, or the retry ends with the reason if it
        /// already was; the `undo` runs.
        let stillOwns: @MainActor () async throws -> Bool
        let stopLive: @MainActor (_ run: String) async -> String?
        /// False: the row cannot be taken back. Throws when the write failed,
        /// which ends the retry with the reason and the `undo`.
        let reclaim: @MainActor () async throws -> Bool
        /// Makes the retry's launch anew once the row is taken back: the
        /// files and environment an agent's launch had prepared
        /// (`launch-args --row`) may since have been prepared for the
        /// winner's conversation. nil for a launch with nothing prepared: it
        /// goes again as it is. Throws why it could not.
        var prepare: (@MainActor () async throws -> TerminalLaunch)?
        /// Throws when the row could not be written; a row that is no longer
        /// Start fresh's is no failure.
        let undo: @MainActor () async throws -> Void
        /// The launch is settled, a pending `undo` done: the row is free for
        /// its next start.
        var settled: @MainActor () -> Void = {}
    }

    var freshStart: FreshStart?
    /// Takes the launch's first prompt back off its row
    /// (`HeldPromptQueries.takeBack`): run once, when the host answers that
    /// the row already runs. Set anew for each launch (`TerminalCenter.run`);
    /// any other end of the launch leaves the prompt for the row's next start.
    var takeBackPrompt: (@MainActor () async -> Void)?
    /// The mark the row's runs leave before their agent starts; its `read` is
    /// nil for an agent whose runs leave none.
    private var markCheck = SessionRunMarkCheck()
    var runMark: (() throws -> String?)? {
        get { markCheck.read }
        set { markCheck.read = newValue }
    }
    var runRecord: SessionRunRecord { markCheck.current }
    var endedUnmarked: Bool { markCheck.endedUnmarked }
    /// The Start fresh of the current run until `settleFresh`.
    private var unsettledFresh: FreshStart?
    /// The current run's Start fresh launch until the host says that it has
    /// the run, and whether it was retried.
    private var fresh: (start: FreshStart, launch: TerminalLaunch, retried: Bool)?
    /// The stop and retry of a refused Start fresh launch (`freshRefused`).
    private var freshRetry: Task<Void, Never>?
    static let freshRefusedLine = "Start fresh did not happen: the session is running elsewhere"
    /// `detach` came before the host reported the run's pid, so the app
    /// could not hang it up: it is hung up once the pid arrives.
    private var hangUpOnBind = false
    /// The run of a closed Start fresh whose row is free again (`releaseFresh`).
    private var releasedRun: String?
    /// The current launch's Launch frame has not gone to the host: it still
    /// starts it, or waits for its answer. Never true for an attach.
    private(set) var launchUnsent = false
    /// The current launch ended before its Launch went out: nothing ran.
    private(set) var endedUnsent = false
    /// Holds this session while a run is live; released when it ends or
    /// the app lets go of it (`detachFromHost`).
    private var keepAlive: HostedTerminalSession?
    /// The host reported the current run (Launched or Attached) since the
    /// last `start` or `attach`: from then on a lost connection is a
    /// disconnect to recover from (#1086), never the run's end, until the
    /// host lists the run as exited or no longer lists it. Also set for a
    /// Start fresh launch lost after it went out (`runLost`): the host may
    /// hold that run.
    private var hostHeld = false
    /// The pane's link to the host for the current run (#1086).
    enum HostLink: Equatable {
        case connected
        /// The connection was lost while the run may still be going: the
        /// session retries on its own with a growing pause.
        case reconnecting
        /// The automatic retries stopped without the host saying the run
        /// ended — `reconnectGiveUp` passed, or the host refused the
        /// reattach the same way `refusalsBeforeLost` times — with the
        /// last reason: only the owner's `reconnectNow`.
        case lost(String)
    }

    private(set) var hostLink: HostLink = .connected {
        didSet { if hostLink != oldValue { onHostLinkChange?(hostLink) } }
    }

    /// Every change of `hostLink`. Main thread.
    var onHostLinkChange: ((HostLink) -> Void)?
    /// Failed reconnects in the current outage: the next one's pause.
    private var failedReconnects = 0
    /// When the current outage began; nil when there was none, or the
    /// connection then stayed up `stableAfter`. A drop sooner after the
    /// reattach continues the outage, so a run dropped again and again
    /// under load is not replayed in a tight loop.
    private var outageStart: ContinuousClock.Instant?
    /// When the host last answered Launched or Attached.
    private var attachedAt: ContinuousClock.Instant?
    /// The latest reason the run could not be reached, shown when the host
    /// no longer has the run and on the `.lost` bar.
    private var lostReason = ""
    /// The host's last refusal of a reattach, and how many times in a row.
    private var lastRefusal = ""
    private var refusals = 0
    /// The launch counter the host last reported for the run (Launched or
    /// Attached); kept while disconnected, so a Stop still names it.
    private var heldLaunch: UInt64 = 0
    /// The longest pause between two reconnects.
    static let maxReconnectDelay: Duration = .seconds(10)
    /// How long the automatic reconnects go on (wall time from the
    /// outage's start); after it the pane waits for the owner's Reconnect
    /// and never reports an exit.
    static let reconnectGiveUp: Duration = .seconds(300)
    /// How long a reattached connection stays up before a new drop starts
    /// a new outage with no pause.
    static let stableAfter: Duration = .seconds(30)
    /// The same refusal of a reattach this many times in a row stops the
    /// automatic retries (`.lost` with the host's message).
    static let refusalsBeforeLost = 3
    /// How long a disconnected run the app let go of is looked up for its
    /// end (`settleDisconnected`).
    static let settleWait: Duration = .seconds(10)
    /// After a disconnected run was stopped or let go of: the look-ups
    /// until the host says it ended (tests await it).
    private(set) var settling: Task<Void, Never>?
    /// Seams for tests: the clock, and the pauses between reconnects.
    var now: () -> ContinuousClock.Instant = { .now }
    var reconnectSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// The connect of the current run (tests await it).
    private(set) var connecting: Task<Void, Never>?
    /// The look-up after a dropped connection (tests await it).
    private(set) var recovering: Task<Void, Never>?
    /// After Attached, how long the terminal's own replies stay unsent: the
    /// replay re-runs old queries (device attributes, cursor reports) whose
    /// answers would reach the program as stray input.
    static let replayQuietPeriod: Duration = .milliseconds(250)
    /// A seam for tests.
    var sleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// A notice to show once the attached run's replay is in
    /// (`endReplayQuiet`), or when the run ends before that.
    private var lineAfterReplay: String?

    private(set) var pid: pid_t = 0
    var onExit: ((Int32?) -> Void)?
    var onOwnerInput: (([UInt8]) -> Void)? {
        get { terminal.onOwnerInput }
        set { terminal.onOwnerInput = newValue }
    }
    var onOwnerFocus: (() -> Void)? {
        get { terminal.onOwnerFocus }
        set { terminal.onOwnerFocus = newValue }
    }
    var isHosted: Bool { true }
    /// The run's agent is only launched on a host known to answer now: a
    /// slow one gets `SessionHostClient.launchAnswerTimeout` rather than a
    /// request's time (`TerminalCenter.waitsForHost`).
    var waitsForHost = false
    /// The host watches the current run's transcript (its Launched or
    /// Attached reply said so); false until it answered.
    private(set) var isHostWatched = false
    /// The current run has not reached the host yet: no Launched or
    /// Attached since the last `start` or `attach`. An exit while it holds
    /// (the host could not be reached or started) means the run never ran.
    /// Set again by a run that ends without its mark (`runRecord`).
    private(set) var neverStarted = false
    /// The pane's reason when the host cannot be reached or started.
    static let hostNotRunningReason = "the session host is not running"

    init(
        client: SessionHostClient,
        scope: @escaping () -> String = { "" },
        agent: @escaping (Int64) -> String = { _ in "" },
        watch: @escaping (Int64) -> SessionHostWatchSpec? = { _ in nil }
    ) {
        self.client = client
        self.scope = scope
        self.agent = agent
        self.watch = watch
        terminal = PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 800, height: 500))
        terminal.font = NSFont.monospacedSystemFont(ofSize: 12, weight: .regular)
        terminal.hostInput = { [weak self] bytes, owner in self?.sendToHost(bytes, owner: owner) }
        terminal.hostResize = { [weak self] cols, rows in self?.resizeHost(cols: cols, rows: rows) }
    }

    var view: NSView { terminal }
    var bracketedPasteMode: Bool { terminal.terminalInputStateSnapshot()?.bracketedPasteMode ?? false }

    /// Launches `launch` in the host under a fresh run token, with the
    /// launch's environment (`processEnvironment(app:)`), the app's config
    /// file set past the owner's profile (`withConfigFile`), and the
    /// view's size when the request goes out. A launch with no row has no
    /// host key: it is reported as an exit at once.
    func start(_ launch: TerminalLaunch) {
        unsettledFresh = freshStart
        fresh = freshStart.map { ($0, launch, false) }
        freshStart = nil
        launchRun(launch)
    }

    private func launchRun(_ launch: TerminalLaunch) {
        guard let row = launch.rowID else {
            Self.logger.error("hosted launch without a session row")
            settleFresh(started: false)
            onExit?(nil)
            return
        }
        let key = SessionHostAttachRequest(row: row, run: UUID().uuidString.lowercased())
        pid = 0
        newRun()
        markCheck.begin(launching: true)
        neverStarted = true
        terminal.dropsTerminalReplies = false
        let scope = scope()
        let agent = agent(row)
        let watch = watch(row)
        let launch = launch.withConfigFile(Constants.configPath)
        connect(key) { [weak self, terminal] in
            self?.markCheck.readBefore()
            return .json(.launch, SessionHostLaunchRequest(
                row: key.row, run: key.run, executable: launch.executable, args: launch.args,
                env: launch.processEnvironment(), cwd: launch.currentDirectory,
                cols: terminal.terminalDimensions.cols, rows: terminal.terminalDimensions.rows, scope: scope, agent: agent,
                watch: watch
            ))
        }
        launchUnsent = true
        endedUnsent = false
    }

    /// The owner closed the pane, or the app quits: a launch whose Launch has
    /// not gone out never sends it. Nothing started, so a Start fresh gives
    /// the row back, and a first prompt stored for the launch stays on the row
    /// for its next start. A Start fresh retry between its launches sends no
    /// second one. True when the launch ended here (no exit is reported).
    @discardableResult
    func cancelUnsentLaunch() -> Bool {
        if freshRetry != nil { hangUpOnBind = true }
        guard launchUnsent, !exited else { return false }
        takeBackPrompt = nil
        settleFresh(started: false)
        exited = true
        endOutage()
        closeTransport()
        keepAlive = nil
        return true
    }

    /// The caller waited long enough for an unsent launch: it ends as one
    /// whose host could not be reached.
    func giveUpUnsentLaunch() {
        guard launchUnsent, let transport else { return }
        runLost(transport, reason: Self.hostNotRunningReason)
    }

    /// Attaches to a run the host already holds: the view is reset, the
    /// host replays the run's recent output, then streams it live; the
    /// pane's size goes to the host once it answers. The terminal's own
    /// replies are dropped until `replayQuietPeriod` after Attached.
    func attach(_ info: SessionHostSessionInfo) {
        fresh = nil
        hangUpOnBind = false
        newRun()
        markCheck.begin(launching: false)
        neverStarted = true
        reattach(info)
    }

    /// A `start` or `attach` begins with nothing to recover.
    private func newRun() {
        recovering?.cancel()
        recovering = nil
        settling = nil
        hostHeld = false
        heldLaunch = 0
        endedUnsent = false
        endOutage()
    }

    /// A launch the host refused because the row already runs `key.run`:
    /// the pane attaches that run instead (its pid comes with Attached).
    private func attachLive(_ key: SessionHostAttachRequest) {
        terminal.resetToInitialState()
        terminal.dropsTerminalReplies = true
        pid = 0
        if let takeBack = takeBackPrompt {
            takeBackPrompt = nil
            Task { await takeBack() }
        }
        // `connect` clears a pending hang-up: a pane closed before the
        // refusal still hangs the attached run up once its pid arrives.
        let pending = hangUpOnBind
        markCheck.attachInstead()
        connect(key) { .json(.attach, key) }
        hangUpOnBind = pending
    }

    /// A Start fresh launch the host refused because another run holds the
    /// row: the first refusal stops that run and launches again; the
    /// second ends the run with the line, and the replaced id comes back.
    /// A pane closed while the winning run stops launches nothing and gets
    /// the replaced id back, as does a stop that could not be confirmed
    /// (with the line: the winner may still run); a row the retry cannot
    /// take back launches nothing and keeps what it holds. A `winner` newer
    /// than Start fresh (the row launched since: `stillOwns` false) is not
    /// stopped: it keeps the row, nothing is undone, and the pane shows the
    /// line and attaches that run, as a plain launch refused as row_running
    /// does (#2965); a pane closed meanwhile attaches nothing.
    private func freshRefused(_ attempt: (start: FreshStart, launch: TerminalLaunch, retried: Bool), winner: String) {
        closeTransport()
        guard !attempt.retried else {
            endFresh(line: true, undo: true)
            return
        }
        fresh = (attempt.start, attempt.launch, true)
        let refusedKey = key
        freshRetry = Task { [weak self] in
            let owns = try? await attempt.start.stillOwns()
            guard let self, self.waitsForRetry(refusedKey) else { return }
            guard let owns else {
                // Not read: the winner goes on, and the row returns to its
                // conversation unless a newer launch has it (`undo` checks).
                settleFresh(started: false)
                return adoptWinner(winner)
            }
            guard owns else { return adoptWinner(winner) }
            let stopFailure = await attempt.start.stopLive(winner)
            guard waitsForRetry(refusedKey) else { return }
            if hangUpOnBind { return endFresh(line: false, undo: true) }
            if let stopFailure {
                Self.logger.error("Start fresh: the winning run was not stopped: \(stopFailure, privacy: .public)")
                return endFresh(line: true, undo: true)
            }
            let reclaimed: Bool
            do {
                reclaimed = try await attempt.start.reclaim()
            } catch {
                return endUnprepared(error, refusedKey: refusedKey)
            }
            guard waitsForRetry(refusedKey) else { return }
            if hangUpOnBind { return endFresh(line: false, undo: true) }
            guard reclaimed else { return endFresh(line: true, undo: false) }
            guard let launch = await preparedAgain(attempt, refusedKey: refusedKey) else { return }
            freshRetry = nil
            fresh = (attempt.start, launch, true)
            launchRun(launch)
        }
    }

    /// The retry's launch, prepared again for the conversation `reclaim` put
    /// on the row; nil when the retry ended meanwhile, or ends here: the
    /// pane closed, the files not prepared, or the row launched by another.
    private func preparedAgain(
        _ attempt: (start: FreshStart, launch: TerminalLaunch, retried: Bool), refusedKey: SessionHostAttachRequest?
    ) async -> TerminalLaunch? {
        guard let prepare = attempt.start.prepare else { return attempt.launch }
        let launch: TerminalLaunch
        let owns: Bool
        do {
            launch = try await prepare()
            // A launch of the row while the files were prepared may have had
            // them prepared for its own conversation: that launch has the row.
            owns = try await attempt.start.stillOwns()
        } catch {
            endUnprepared(error, refusedKey: refusedKey)
            return nil
        }
        guard waitsForRetry(refusedKey) else { return nil }
        if hangUpOnBind {
            endFresh(line: false, undo: true)
            return nil
        }
        guard owns else {
            endFresh(line: true, undo: false)
            return nil
        }
        return launch
    }

    /// A retry that failed on this side after the winner was stopped: the pane
    /// says why and the replaced conversation comes back.
    private func endUnprepared(_ error: any Error, refusedKey: SessionHostAttachRequest?) {
        guard waitsForRetry(refusedKey) else { return }
        if !hangUpOnBind {
            terminal.feed(text: "\r\n[Watchtower] Start fresh did not happen: \(error.localizedDescription)\r\n")
        }
        endFresh(line: false, undo: true)
    }

    /// The refused Start fresh launch `refusedKey` still waits for its retry.
    private func waitsForRetry(_ refusedKey: SessionHostAttachRequest?) -> Bool {
        !Task.isCancelled && key == refusedKey && !exited && transport == nil
    }

    /// A Start fresh launch lost to a run newer than it: the pane shows that
    /// run (`attachLive`) and the refusal line once its replay is in
    /// (`lineAfterReplay`), so a replay that clears the screen cannot hide
    /// it; the conversation stays the winner's, so nothing is undone. A
    /// pane closed meanwhile ends instead.
    private func adoptWinner(_ winner: String) {
        guard !hangUpOnBind, let key else { return endFresh(line: false, undo: false) }
        settleFresh(started: true)
        freshRetry = nil
        Self.logger.info("session \(key.row): Start fresh lost to a newer run; attaching it")
        lineAfterReplay = Self.freshRefusedLine
        attachLive(SessionHostAttachRequest(row: key.row, run: winner))
    }

    /// Feeds the line held for after the replay, once.
    private func feedLineAfterReplay() {
        guard let line = lineAfterReplay else { return }
        lineAfterReplay = nil
        terminal.feed(text: "\r\n[Watchtower] \(line)\r\n")
    }

    /// Ends a Start fresh launch that will not run; without `undo` the row is
    /// a newer launch's, or gone.
    private func endFresh(line: Bool, undo: Bool) {
        freshRetry = nil
        if line { terminal.feed(text: "\r\n[Watchtower] \(Self.freshRefusedLine)\r\n") }
        settleFresh(started: !undo)
        finishRun(code: nil, forget: false)
    }

    /// Settles the current run's Start fresh, once: later calls do nothing.
    /// `started` false gives the replaced conversation back first, after
    /// `earlier`. When that fails the row stays on Start fresh's
    /// conversation, and the pane says so: at once, or after the replay of
    /// the run it is about to show.
    private func settleFresh(started: Bool, after earlier: Task<Void, Never>? = nil) {
        fresh = nil
        guard let start = unsettledFresh else { return }
        unsettledFresh = nil
        guard !started else { return start.settled() }
        Task {
            await earlier?.value
            do {
                try await start.undo()
            } catch {
                let line = "The previous conversation was not given back: \(error.localizedDescription)"
                if let held = lineAfterReplay {
                    lineAfterReplay = "\(held)\r\n[Watchtower] \(line)"
                } else {
                    terminal.feed(text: "\r\n[Watchtower] \(line)\r\n")
                }
            }
            start.settled()
        }
    }

    /// The host has the run. An agent whose runs mark the row has started
    /// only with its mark, which `finishRun` reads.
    private func hostHasRun() {
        fresh = nil
        if runMark == nil { settleFresh(started: true) }
    }

    /// `attach` within the current run (`lookUp`).
    private func reattach(_ info: SessionHostSessionInfo) {
        terminal.resetToInitialState()
        terminal.dropsTerminalReplies = true
        // An exited run's pid may already belong to another process group.
        pid = info.exited ? 0 : pid_t(info.pid)
        let key = SessionHostAttachRequest(row: info.row, run: info.run)
        // As in `attachLive`: a pane closed before the host answered.
        let pending = hangUpOnBind
        connect(key) { .json(.attach, key) }
        hangUpOnBind = pending
    }

    /// Drops the view from its host. A run still going keeps its connection
    /// so its exit is still forgotten in the host; one whose pid the host
    /// has not reported yet (so `TerminalCenter.close` could not signal it)
    /// is hung up once it does. A disconnected run (#1086) stops
    /// reconnecting and is looked up until it ended (`settleDisconnected`).
    /// A launch not sent yet is never sent (`cancelUnsentLaunch`).
    func detach() {
        terminal.removeFromSuperview()
        if cancelUnsentLaunch() { return }
        if !exited, hostHeld, !bound, let key {
            // Disconnected: no more reconnects; the run is looked up until
            // it ended, then forgotten. A Start fresh launch lost before the
            // host answered whether it runs keeps its undo pending through
            // that look-up: `TerminalCenter.close` stops the row's runs
            // after this detach, so the undo runs (`finishRun`) only once
            // the host lists the run exited or not at all; a run that
            // outlives `settleWait` keeps Start fresh's conversation and
            // drops the undo.
            settleDisconnected(key)
            return
        }
        if !exited, pid == 0 { hangUpOnBind = true }
        releaseFresh()
    }

    /// The Start fresh of a pane let go of after its Launch went out is
    /// settled within `settleWait`, whatever the host does: one that never
    /// answers must not hold the row until the app restarts. Whether a run
    /// lives is not known by then, so nothing is undone: the row keeps Start
    /// fresh's conversation, the host refuses a second run beside a live one
    /// (`row_running`), and the run's mark tells whether its agent started.
    /// A retry between its launches ends by itself, with the undo.
    private func releaseFresh() {
        guard !exited, unsettledFresh != nil else { return }
        let released = key
        Task { [weak self, sleep] in
            await sleep(Self.settleWait)
            guard let self, key == released, freshRetry == nil, unsettledFresh != nil else { return }
            Self.logger.error("the session host did not say whether a closed Start fresh runs; its row is free")
            releasedRun = released?.run
            settleFresh(started: true)
        }
    }

    /// Lets go of the run without stopping it (an update's quit): the
    /// connection closes, the host keeps the process, and no exit is
    /// reported.
    ///
    /// A Start fresh whose launch has not gone out started nothing: its undo
    /// runs, after a retry under way has made its last write. One that went
    /// out may run in the host, which keeps it: no undo.
    func detachFromHost() {
        onExit = nil
        exited = true
        // A Start fresh retry waiting on the winner's stop signals nothing.
        let retry = freshRetry
        retry?.cancel()
        freshRetry = nil
        settleFresh(started: fresh == nil || requested || hostHeld, after: retry)
        recovering?.cancel()
        endOutage()
        closeTransport()
        keepAlive = nil
    }

    func sendInput(_ bytes: [UInt8]) {
        terminal.sendAppInput(bytes)
    }

    func setPathLinkHandler(folder: @escaping () -> String, open: @escaping (TerminalPathLinks.Location) -> Void) {
        terminal.setPathLinks(folder: folder, open: open)
    }

    func setAskLinkHandler(lookUp: @escaping (Int64) async -> OwnerAsk?, open: @escaping (Int64) -> Void) {
        terminal.setAskLinks(lookUp: lookUp, open: open)
    }

    // MARK: Protocol v2

    /// The host types the app's lines (`deliver`) — a v2 host. A v1-only
    /// host (one an app update left running) does not: the app types them
    /// itself, as before v2 (`TerminalCenter.typeLocally`).
    var hostDelivers: Bool { client.speaksV2 }

    /// The host may send a line through the run's own channel: it
    /// announced `native_line` (`SessionHostClient.hostSendsNative`).
    var nativeLine: Bool { client.speaksV2 && client.hostSendsNative }

    /// The host types `line` into the current run (`SessionHostClient.deliver`,
    /// PROJ-12): nothing here writes the PTY. No bound run, or a run whose
    /// launch the host has not reported, is no session; so is a host that
    /// could not be reached or refused the request (logged).
    func deliver(_ line: SessionDeliverLine, check: @escaping @MainActor () async -> DeliverCheckReply) async -> DeliverOutcome {
        guard let key, bound, !exited, launch > 0 else { return .noSession }
        let request = DeliverRequest(
            id: line.id, row: key.row, run: key.run, launch: launch, text: line.text,
            keepLineBreaks: line.keepLineBreaks, keepFormat: line.keepFormat,
            settleMs: line.settle.map(Self.milliseconds) ?? 0,
            submitIf: line.submitIf, holdIfPromptText: line.holdIfPromptText,
            allowNative: line.allowNative, conversation: line.conversation
        )
        do {
            return try await client.deliver(request, check: check)
        } catch SessionHostError.deliveryInterrupted {
            Self.logger.error("deliver row \(key.row): the connection ended before the host answered")
            return .interrupted
        } catch {
            // Refused or never reached: nothing was typed.
            Self.logger.error("deliver row \(key.row): \(String(describing: error), privacy: .public)")
            return .noSession
        }
    }

    /// Asks the host to stop the current run (`SessionHostClient.stop`,
    /// on the control connection: it names the run and its launch, so the
    /// host checks it is still that run); its Exit then carries
    /// `requested`. A disconnected run (#1086) is stopped the same way and
    /// then looked up until it ended (`settleDisconnected`), since no Exit
    /// comes on a closed connection. False when there is no run the host
    /// reported, or the host could not take the request: the caller
    /// signals the process group itself (`signalablePID`).
    func requestStop() async -> Bool {
        guard client.speaksV2, let key, hostHeld, !exited, heldLaunch > 0 else { return false }
        do {
            try await client.stop(row: key.row, run: key.run, launch: heldLaunch)
        } catch {
            Self.logger.error("stop row \(key.row): \(String(describing: error), privacy: .public)")
            return false
        }
        if !bound, !exited, self.key == key {
            exitRequested = true
            settleDisconnected(key)
        }
        return true
    }

    /// The pid the app may signal for the current run: the one the host
    /// reported on the live connection; for a disconnected run only when
    /// the host still lists it running with that pid (it may have reaped
    /// the child and the pid may belong to another process now), else 0 —
    /// also when the host cannot be asked.
    func signalablePID() async -> pid_t {
        guard !exited, pid > 0 else { return 0 }
        guard hostHeld, !bound, let key else { return pid }
        let expected = pid
        guard let sessions = try? await client.list(),
              let info = sessions.first(where: { $0.row == key.row && $0.run == key.run }),
              !info.exited, pid_t(info.pid) == expected else { return 0 }
        return expected
    }

    /// How often `waitForExit` looks.
    static let exitPollStep: Duration = .milliseconds(50)

    /// Waits until the current run's Exit came (or the run was let go of),
    /// at most `timeout`; true when it ended.
    func waitForExit(timeout: Duration) async -> Bool {
        var waited: Duration = .zero
        while !exited, waited < timeout {
            await sleep(Self.exitPollStep)
            waited += Self.exitPollStep
        }
        return exited
    }

    /// Tells the host whether a permission dialog is up in the run, so it
    /// counts no dialog key as a draft and withholds a Return over one.
    /// False when it was not sent (a v1 host, a run not bound yet).
    @discardableResult
    func sendPromptHint(dialog: Bool) -> Bool {
        // Only on a bound connection: before Launched an Error frame would
        // read as the launch failing.
        guard client.speaksV2, let key, let transport, bound, !exited, launch > 0 else { return false }
        transport.send(.json(.promptHint, SessionHostPromptHint(row: key.row, run: key.run, dialog: dialog)))
        return true
    }

    private static func milliseconds(_ duration: Duration) -> Int {
        let (seconds, attoseconds) = duration.components
        return Int(seconds) * 1000 + Int(attoseconds / 1_000_000_000_000_000)
    }

    // MARK: Host connection

    private func connect(_ key: SessionHostAttachRequest, request: @escaping () -> SessionHostFrame) {
        closeTransport()
        self.key = key
        launch = 0
        exitRequested = false
        exited = false
        hangUpOnBind = false
        keepAlive = self
        let transport = client.makeSessionTransport()
        self.transport = transport
        connecting = Task { [weak self, client, waitsForHost] in
            let answered = waitsForHost ? await client.versionForLaunch() : nil
            let running = waitsForHost ? answered != nil : await client.ensureRunning()
            guard let self, self.transport === transport else { return }
            guard running else {
                runLost(transport, reason: Self.hostNotRunningReason)
                return
            }
            do {
                try await transport.open(
                    onFrame: { [weak self, weak transport] frame in
                        guard let self, let transport else { return }
                        received(frame, on: transport)
                    },
                    onClose: { [weak self, weak transport] in
                        guard let self, let transport else { return }
                        runLost(transport, reason: "the session host closed the connection")
                    }
                )
            } catch {
                runLost(transport, reason: "could not reach the session host: \(error.localizedDescription)")
                return
            }
            guard self.transport === transport else { return }
            // The version the control connection settled: a v1 host refuses v2.
            transport.send(.json(.hello, SessionHostHello(version: answered ?? client.hostVersion)))
            transport.send(request())
            requested = true
            launchUnsent = false
        }
    }

    private func received(_ frame: SessionHostFrame, on transport: any SessionHostTransport) {
        guard self.transport === transport, !exited else { return }
        switch frame.type {
        case .launched, .attached:
            guard let info = try? frame.decoded(SessionHostSessionInfo.self) else { return }
            pid = info.exited ? 0 : pid_t(info.pid)
            launch = info.launch
            heldLaunch = info.launch
            isHostWatched = info.watched
            bound = true
            hostHeld = true
            neverStarted = false
            hostHasRun()
            takeBackPrompt = nil
            attachedAt = now()
            lastRefusal = ""
            refusals = 0
            hostLink = .connected
            if hangUpOnBind, pid > 0 {
                hangUpOnBind = false
                client.signalGroup(pid, SIGHUP)
            }
            if frame.type == .attached {
                let sizeLater = !info.exited && nudgeRedraw()
                endReplayQuiet(after: transport, thenReportSize: sizeLater)
            }
        case .output:
            terminal.feed(byteArray: frame.payload[...])
        case .exit:
            neverStarted = false // the host ran it
            hostHasRun()
            let exit = try? frame.decoded(SessionHostExit.self)
            // A requested exit is the owner's stop: no PROJ-18 cleanup.
            exitRequested = exit?.requested == true
            finishRun(code: exit?.code.map { Int32(clamping: $0) }, forget: true)
        case .deliveryEvent:
            guard let event = try? frame.decoded(SessionHostDeliveryEvent.self),
                  event.row == key?.row, event.run == key?.run else { return }
            onDeliveryEvent?(event)
        case .error:
            refused(frame, on: transport)
        default:
            break // HelloOK; unknown types are skipped by the decoder
        }
    }

    /// An Error frame: a launch refused because another run holds the row
    /// attaches that run (or, for Start fresh, `freshRefused`); otherwise
    /// a takeover, a refused reattach, or the launch failing.
    private func refused(_ frame: SessionHostFrame, on transport: any SessionHostTransport) {
        let refusal = try? frame.decoded(SessionHostErrorMessage.self)
        let message = refusal?.message ?? "unreadable error"
        if !bound, !hostHeld, refusal?.code == SessionHostErrorMessage.rowRunning,
           let live = refusal?.run, let key {
            if let fresh {
                freshRefused(fresh, winner: live)
                return
            }
            // The row was let go of before this answer (`releaseFresh`): the
            // live run may be the owner's next start, never hung up here.
            if releasedRun == key.run {
                finishRun(code: nil, forget: false)
                return
            }
            // Another client launched the row first (the host keeps one
            // live run per row): the pane shows that run, no error.
            Self.logger.info("session \(key.row): attaching the run another client launched")
            attachLive(SessionHostAttachRequest(row: key.row, run: live))
            return
        }
        Self.logger.error("session host: \(message, privacy: .public)")
        if bound, message == SessionHostErrorMessage.takenOver {
            lostToTakeover()
        } else if !bound, hostHeld {
            reattachRefused(message, on: transport)
        } else if !bound {
            // Before the host took the run, an error is the launch or
            // attach failing: the run is over.
            terminal.feed(text: "\r\n[Watchtower] \(message)\r\n")
            finishRun(code: nil, forget: false)
        }
    }

    /// Makes the child redraw at the pane's size after an attach. A resize
    /// to the same size does not make every program redraw (Node/Ink
    /// ignores it), and two resizes back to back are read as one (Node
    /// reads the size when its loop wakes), so the pane goes out one column
    /// narrower now and at its real size after the replay's quiet period.
    /// Returns whether the real size is still to be sent; with one column
    /// it goes at once.
    private func nudgeRedraw() -> Bool {
        let size = terminal.terminalDimensions
        guard size.cols > 1 else {
            terminal.reportHostSize()
            return false
        }
        resizeHost(cols: size.cols - 1, rows: size.rows)
        return true
    }

    /// Another app instance attached this run (a dev build shares the
    /// host with the installed app): it is that window's now. The pane
    /// says so and lets go — no reattach, which would take it back and
    /// loop, and no exit, since the run goes on. The pid is dropped so
    /// closing the pane signals nothing.
    private func lostToTakeover() {
        terminal.feed(text: "\r\n[Watchtower] Another Watchtower window took this session over.\r\n")
        settleFresh(started: true)
        exited = true
        pid = 0
        endOutage()
        closeTransport()
        terminal.dropsTerminalReplies = false
        keepAlive = nil
    }

    /// Lets the terminal answer again once the replay is in.
    /// With `thenReportSize`, the pane's real size goes to the host then
    /// too (`nudgeRedraw`).
    private func endReplayQuiet(after transport: any SessionHostTransport, thenReportSize: Bool) {
        Task { [weak self, sleep] in
            await sleep(Self.replayQuietPeriod)
            guard let self, self.transport === transport else { return }
            terminal.dropsTerminalReplies = false
            feedLineAfterReplay()
            if thenReportSize, !exited { terminal.reportHostSize() }
        }
    }

    /// The connection ended without an Exit. Before the host took the run
    /// it is gone. A run the host reported may still be going (the host
    /// dropped a slow reader, #1086), so the pane is disconnected and asks
    /// the host (`lookUp`) until it answers: a running run is reattached —
    /// after any number of drops —, an exited one reports its code, and one
    /// the host no longer lists is gone, with `reason` shown in the pane.
    /// No answer is never an exit.
    ///
    /// A Start fresh launch, first or retried, that went out but whose
    /// Launched never came may run on in the host (PROJ-20 keeps a child
    /// through a disconnect): it is looked up like a held run, its undo
    /// pending (`lookUp` and `detach` decide it). A host
    /// that never answers leaves it pending: past `reconnectGiveUp` the
    /// pane is `.lost` until Reconnect or a close decides it. An app crash
    /// or Keep Sessions and Quit (`detachFromHost`) while it is pending
    /// loses it (the run may live, so the quit cannot give the row back): the
    /// row stays on Start fresh's id, a conversation that may never have run;
    /// the row's next run starts on that id, or a switch of conversation
    /// replaces it, which heals it.
    private func runLost(_ transport: any SessionHostTransport, reason: String) {
        guard self.transport === transport, !exited else { return }
        Self.logger.error("hosted session lost: \(reason, privacy: .public)")
        let launchSent = requested
        closeTransport()
        if launchSent, fresh != nil { hostHeld = true }
        guard hostHeld, let key else {
            terminal.feed(text: "\r\n[Watchtower] \(reason)\r\n")
            finishRun(code: nil, forget: false)
            return
        }
        lostReason = reason
        if hostLink != .connected {
            failedReconnects += 1 // a reattach of this outage failed
        } else if outageStart != nil, let attachedAt, now() - attachedAt < Self.stableAfter {
            failedReconnects += 1 // dropped again soon after the reattach: the same outage
        } else {
            outageStart = now()
            failedReconnects = 0
        }
        hostLink = .reconnecting
        lookUp(key)
    }

    /// The host refused a reattach (an Error before Attached): its list says
    /// what became of the run. The same refusal `refusalsBeforeLost` times in
    /// a row stops the retries with that message on the pane.
    private func reattachRefused(_ message: String, on transport: any SessionHostTransport) {
        refusals = message == lastRefusal ? refusals + 1 : 1
        lastRefusal = message
        guard refusals >= Self.refusalsBeforeLost else {
            runLost(transport, reason: message)
            return
        }
        Self.logger.error("the session host refused the reattach \(self.refusals) times: \(message, privacy: .public)")
        closeTransport()
        lostReason = message
        hostLink = .lost(message)
    }

    /// The owner's Reconnect: a disconnected run is looked up now, and the
    /// automatic retries start over. Nothing while connected, or while a
    /// reattach is under way.
    func reconnectNow() {
        guard hostLink != .connected, !exited, transport == nil, settling == nil, let key else { return }
        recovering?.cancel()
        failedReconnects = 0
        outageStart = now()
        lastRefusal = ""
        refusals = 0
        hostLink = .reconnecting
        lookUp(key)
    }

    /// The pause before reconnect number `failures + 1` of an outage: none
    /// for the first, then 0.5 s doubling up to `maxReconnectDelay`.
    static func reconnectDelay(after failures: Int) -> Duration {
        guard failures > 0 else { return .zero }
        let doubled = Duration.milliseconds(500) * (1 << min(failures - 1, 8))
        return min(doubled, maxReconnectDelay)
    }

    /// After the pause for this outage's failures, asks the host — started
    /// again when none answers — for the run. A host that cannot be reached
    /// or does not answer is retried later; `reconnectGiveUp` after the
    /// outage began the pane stays `.lost` until the owner's Reconnect.
    private func lookUp(_ key: SessionHostAttachRequest) {
        if let start = outageStart, now() - start >= Self.reconnectGiveUp {
            Self.logger.error("row \(key.row): the session host did not answer; waiting for Reconnect")
            hostLink = .lost(lostReason)
            return
        }
        let delay = Self.reconnectDelay(after: failedReconnects)
        recovering = Task { [weak self, client, reconnectSleep] in
            if delay > .zero { await reconnectSleep(delay) }
            guard let self, isRecovering(key) else { return }
            let sessions: [SessionHostSessionInfo]
            do {
                guard await client.ensureRunning() else { throw SessionHostError.disconnected }
                sessions = try await client.list()
            } catch {
                guard isRecovering(key) else { return }
                Self.logger.error("row \(key.row): could not ask the session host: \(String(describing: error), privacy: .public)")
                lostReason = error.localizedDescription
                failedReconnects += 1
                lookUp(key)
                return
            }
            guard isRecovering(key) else { return }
            guard let info = sessions.first(where: { $0.row == key.row && $0.run == key.run }) else {
                // A pending Start fresh undo runs here: its launch never
                // reached the host (`finishRun`). What the host's order
                // guarantees: a close the host made comes after its read
                // loop handled the Launch or failed before it — it reads a
                // connection's frames one at a time and closes it only once
                // that loop ends (internal/sessionhost/server.go `handle`,
                // :301-:320), and `launch` lists the run before Launched is
                // queued (:441, :451); its other closes come after the run
                // is listed (a full queue, a failed write: `send`,
                // `writeLoop`) or at its shutdown, which closes the listener
                // first, so this list reaches a new host and the old host's
                // runs end with it (their PTYs close). A close the client
                // made (`UnixSocketTransport.finish` on a decode or send
                // error) guarantees nothing: a Launch still buffered on the
                // host would start after this list, on the undone row. It
                // does not happen here: the decoder fails only on a payload
                // over `maxPayload`, which the host never writes (its
                // `WriteFrame` refuses one, frame.go `MaxPayload`, the same
                // 1 MiB); a send error on a Unix socket is the host's end
                // gone (EPIPE, ECONNRESET: a host-side close, above) or the
                // kernel out of buffers (ENOBUFS), the one case left, where
                // a late child runs detached and the row names the replaced
                // conversation (Claude's SessionStart hook takes the row
                // back to the run's id; Codex's ignores it).
                terminal.feed(text: "\r\n[Watchtower] \(lostReason)\r\n")
                finishRun(code: nil, forget: false)
                return
            }
            // The host holds the run token: a pending Start fresh's child
            // started, so the row stays on Start fresh's conversation and its
            // undo is dropped, whether the run still goes or ended (but for a
            // run whose agent never started, `finishRun`).
            hostHasRun()
            takeBackPrompt = nil
            neverStarted = false
            if info.exited {
                finishRun(code: info.code.map { Int32(clamping: $0) }, forget: true)
            } else {
                reattach(info)
            }
        }
    }

    /// The current task still looks up `key`: not cancelled (a Reconnect
    /// replaced it), the run not over, no connection opened meanwhile.
    private func isRecovering(_ key: SessionHostAttachRequest) -> Bool {
        !Task.isCancelled && !exited && transport == nil && self.key == key && hostLink == .reconnecting
    }

    /// The outage, if any, is over: connected, counters reset.
    private func endOutage() {
        failedReconnects = 0
        outageStart = nil
        attachedAt = nil
        lastRefusal = ""
        refusals = 0
        hostLink = .connected
    }

    /// A disconnected run the app stopped or let go of: no more reconnects
    /// or attaches. The host is asked for it every `exitPollStep` for up to
    /// `settleWait`: once it lists the run exited the exit is reported and
    /// the run forgotten in the host (so the next launch does not adopt it
    /// as a natural exit); a run it no longer lists is over. Past the wait
    /// the session lets go of it (logged).
    private func settleDisconnected(_ key: SessionHostAttachRequest) {
        recovering?.cancel()
        recovering = nil
        closeTransport()
        endOutage()
        guard settling == nil else { return }
        settling = Task { [client, sleep] in
            var waited: Duration = .zero
            while !exited, self.key == key {
                if let sessions = try? await client.list(), !exited, self.key == key {
                    guard let info = sessions.first(where: { $0.row == key.row && $0.run == key.run }) else {
                        finishRun(code: nil, forget: false)
                        return
                    }
                    if info.exited {
                        finishRun(code: info.code.map { Int32(clamping: $0) }, forget: true)
                        return
                    }
                }
                guard waited < Self.settleWait else {
                    Self.logger.error("row \(key.row): the stopped run did not end in the session host; letting go of it")
                    // A lost Start fresh launch that survived the close runs
                    // on Start fresh's conversation: no undo.
                    settleFresh(started: true)
                    exited = true
                    keepAlive = nil
                    return
                }
                await sleep(Self.exitPollStep)
                waited += Self.exitPollStep
            }
        }
    }

    /// Ends the run; the session may be released by the last line.
    private func finishRun(code: Int32?, forget: Bool) {
        let record = markCheck.end(code: code, reached: !neverStarted || code != nil)
        // `fresh` is still set when the host never said that it has the run:
        // the launch was refused, never went out, or is not in the host's
        // list. Nothing started then, nor in a run that ended without its
        // mark. A run that marked itself started, listed or not. An attached
        // run's mark is another client's: its end is not ours.
        if record == .recorded {
            if markCheck.launched { neverStarted = false }
        } else if record == .missing {
            neverStarted = true
        }
        settleFresh(started: record == .recorded || (record != .missing && fresh == nil))
        exited = true
        feedLineAfterReplay()
        endOutage()
        closeTransport()
        terminal.dropsTerminalReplies = false
        onExit?(code)
        if forget, let key {
            Task { [client] in await client.forget(row: key.row, run: key.run) }
        }
        keepAlive = nil
    }

    private func closeTransport() {
        transport?.close()
        transport = nil
        requested = false
        if launchUnsent { endedUnsent = true }
        launchUnsent = false
        bound = false
    }

    /// The most bytes of one `inputTo` frame: base64 grows them by a third,
    /// `JSONEncoder` may write each base64 `/` as `\/` (at worst twice that),
    /// and the JSON around them stays well under the 4 KiB left over.
    static let inputToChunk = (SessionHostFrame.maxPayload - 4096) / 8 * 3

    /// The bytes for the run, split into frames the host accepts. Owner
    /// keystrokes and pastes go as `input`: the host counts them as the
    /// owner's draft in the prompt (PROJ-12). The terminal's own replies
    /// (focus reports, device attributes, mouse reports) and the app's input
    /// go as `inputTo`, which writes the PTY and leaves the prompt alone —
    /// as `input` a window's focus change read as a draft, and an ask's
    /// answer then waited for the owner's Return (#1743). Before the host
    /// reported the launch, or to a v1 host (no `inputTo`; it never
    /// delivers either), they go as `input` too: before Launched an Error
    /// frame would read as the launch failing. The one connection keeps
    /// both kinds in order.
    private func sendToHost(_ bytes: [UInt8], owner: Bool) {
        guard let transport, requested, !exited else { return }
        if !owner, client.speaksV2, let key, bound, launch > 0 {
            for chunk in Self.chunks(bytes, of: Self.inputToChunk) {
                transport.send(.json(.inputTo, SessionHostInputTo(row: key.row, run: key.run, launch: launch, data: Data(chunk))))
            }
            return
        }
        for chunk in Self.chunks(bytes, of: SessionHostFrame.maxPayload) {
            transport.send(SessionHostFrame(type: .input, payload: Array(chunk)))
        }
    }

    private static func chunks(_ bytes: [UInt8], of size: Int) -> [ArraySlice<UInt8>] {
        stride(from: 0, to: bytes.count, by: size).map { bytes[$0..<min($0 + size, bytes.count)] }
    }

    private func resizeHost(cols: Int, rows: Int) {
        guard let transport, requested, !exited else { return }
        transport.send(.json(.resize, SessionHostResize(cols: cols, rows: rows)))
    }
}
