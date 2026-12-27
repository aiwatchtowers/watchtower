import Foundation
import WatchtowerCore

/// The one path a line takes into a Claude Code session's prompt for the
/// app — an owner ask's answer (PROJ-12), and the phone's session input
/// after it (mobile POC spec §6.6) — so every line follows PROJ-12's rules:
/// held while the session waits on a permission prompt or its state cannot
/// be read right before the paste, pasted as one line, and submitted only
/// where the session's hooks vouch for this run and no draft is in the
/// prompt. Owned by `AppState` (through `WorkbenchesViewModel`).
///
/// One queue per session: while a line is going to a session (paste,
/// pause, Return) another one for it waits, so two lines never share a
/// prompt. On a host with `native_line` the lines that go through the
/// session's own channel (`LineKey.goesNative`) take a guard of their own:
/// a paste does not wait for a native send's confirmation, and native lines
/// still go one at a time, each after a paste going now (P9); a line with no
/// conversation to go to is a paste. Held lines live in memory only, and go on the next read of the
/// session states that succeeds (`deliverHeld`, wired to
/// `SessionAgentStateCenter.onChange`/`onRead`) or once the owner erased the
/// session's draft (`draftChanged`) — never on a timer.
@MainActor
final class SessionLineDelivery {
    /// Where a line went (PROJ-12, board #379).
    enum Delivery: Equatable {
        /// Pasted into the session and submitted with Return (or by the
        /// owner's own Return during the pause).
        case submitted
        /// Pasted without Return — the session's hooks reported nothing this
        /// run, its prompt held text not submitted (the owner's, or another
        /// line's — a hand-off's too, even one still in its pause), a state
        /// read failed, or a permission prompt
        /// appeared during the pause: the owner presses it.
        case typed
        /// Pasted; the session host presses Return itself once the agent's
        /// open tool call ends. How it ended comes as one more
        /// `HeldEvent.tried`: `.submitted`, `.typed` when the host left the
        /// Return to the owner, `.ownerReturned` when he had pressed it
        /// already, `.noSession` when its run ended first, or `.unknown` when
        /// the run ended and nobody here saw whether the Return went.
        case returnHeld
        /// Pasted, its Return held by the host, and then the owner pressed
        /// Return there himself: nothing is left to press, no hint asks.
        case ownerReturned
        /// Bracketed paste was off: on the clipboard, nothing typed.
        case copied
        /// The session waits on a permission prompt, or its state could not
        /// be read: nothing typed yet; the line goes on a later read
        /// (`deliverHeld`).
        case held
        /// Another line is going to the session right now: nothing typed
        /// yet; the line goes right after it.
        case queued
        /// No session running (or a new run started since): the session's
        /// next brief has it.
        case noSession
        /// It went through the session's own channel (`goesNative`), which
        /// did not confirm it, or its delivery broke after the request went
        /// out: it may have reached the session. Never typed, never sent
        /// again, never queued (P25); the answer or review stays saved. The
        /// same for a line whose run ended while its Return was held, when the
        /// pane had lost the host meanwhile.
        case unknown
    }

    /// Under a review round or a spec review line whose delivery is
    /// `.unknown` (P25): it is not sent again; the round is stored.
    nonisolated static let reviewUnknownNote = "May not have reached the session. The review is saved."

    /// Whose line it is: an owner ask's answer, or another line (the
    /// phone's input, by its action id).
    enum LineKey: Hashable {
        case ask(Int64)
        case input(String)
        /// A review round's line (board #328), by round id.
        case review(Int64)
        /// A line from the Workchat composer (#711), by its bubble's id.
        case workchat(UUID)
        /// A spec review round's findings line for the author (#1121), by
        /// ask id.
        case specReview(Int64)
        /// A Discuss thread's question to the author (spec 2026-11-08 §3),
        /// by question id. It shares the session's order with `specReview`
        /// lines (`SpecReviewLineOrder`).
        case specReviewQuestion(Int64)
        /// The owner's correction of a Watchman decision (the morning
        /// journal's Correct…, spec 2026-11-16 §10), by item id.
        case watchmanCorrection(Int64)
    }

    /// Why a line's last try held it (`holdCause`).
    enum HoldCause: Equatable {
        /// The state read before the paste failed: the reason is not known.
        case stateReadFailed
        /// The session waits on a permission prompt.
        case needsApproval
        /// Watchtower lost the agent's events: a permission prompt may be up
        /// with nobody to tell.
        case eventsLost
        /// The line's own gate held it.
        case gate
    }

    /// What became of a held line when the held lines were tried again.
    enum HeldEvent: Equatable {
        /// Its session still waits on a permission prompt: not tried.
        case awaitingApproval
        /// Watchtower lost its session's events: not tried, for this run.
        case eventsLost
        /// Tried: where it went (`.held`/`.queued`: still held).
        case tried(Delivery)
    }

    /// A line's own condition on top of PROJ-12's — the phone's (PROJ-16:
    /// the agent idle, no draft in the prompt, the device still allowed):
    /// asked right before the paste, after the fresh state read and the
    /// permission-prompt hold.
    typealias Gate = @MainActor (_ sessionID: Int64) -> GateAnswer

    /// A line's own condition only an async read can tell (`deliverLine`'s `freshCheck`): false drops it.
    typealias FreshCheck = @MainActor () async -> Bool

    /// A line's own condition for its Return on top of PROJ-12's (`mayReturn`): asked with them right before the
    /// paste and again after the pause, on the states read then. False leaves the line typed.
    typealias ReturnCheck = @MainActor (_ sessionID: Int64) -> Bool

    enum GateAnswer {
        /// Paste it.
        case go
        /// Hold it (`.held`), nothing typed.
        case hold
        /// It is over (cancelled, its owner gone): nothing typed, it leaves
        /// the queue (`.noSession`).
        case drop
    }

    /// Whether a session's agent waits on a permission prompt, or a call of
    /// it may be drawing its own dialog (`SessionAgentStatus.promptUp`): a
    /// line is held, never typed into the prompt.
    var needsApproval: (_ sessionID: Int64) -> Bool = { _ in false }
    /// Whether Watchtower lost the session's events in this run
    /// (`SessionAgentStatus.eventsLost`): a permission prompt may be up with
    /// nobody to tell, so a line is held as for `needsApproval`, and no
    /// Return follows a paste made before the loss was known.
    var eventsLost: (_ sessionID: Int64) -> Bool = { _ in false }
    /// Whether the session's hooks reported during its current run — a
    /// state, or the mark of a run the agent has not turned to yet
    /// (`SessionAgentStatus.hooksReported`, board #396): only then may a
    /// line's Return follow — without hooks the app cannot tell a
    /// permission prompt is on screen.
    var hasHookState: (_ sessionID: Int64) -> Bool = { _ in false }
    /// A fresh read of the session states, before a line goes and again
    /// after the paste's pause (the poll may be up to 1 s stale); returns
    /// whether the read succeeded — a Return needs both reads.
    var refreshStates: () async -> Bool = { false }
    /// The conversation id the session's row holds now (Go reads
    /// `terminal_sessions.agent_session_id` the same way): the host sends a
    /// native line only into that conversation's channel. nil or "": paste.
    var conversation: (_ sessionID: Int64) async -> String? = { _ in nil }
    /// The clock of `submittedAt`.
    var now: () -> Date = Date.init

    private let terminalCenter: TerminalCenter?
    /// Each session's held and queued lines, oldest first.
    private var queues: [Int64: [HeldLine]] = [:]
    /// Sessions a line is going to right now (paste, pause, Return).
    private var delivering: Set<Int64> = []
    /// Sessions a native line is going to right now (`goesNative` on a host
    /// with `native_line`): its own guard, beside `delivering` (P9).
    private var nativeDelivering: Set<Int64> = []
    private var heldCount = 0
    /// State reads a delivery is making right now: a read a line's own try
    /// made is not a read that tries the held lines again (PROJ-16: retried
    /// on each successful state read — not on its own).
    private var ownReads = 0
    /// Every later try of the held lines not yet ended (a test seam:
    /// `settled`).
    private var retries: [Int: Task<Void, Never>] = [:]
    private var retriesStarted = 0
    /// When a line was last submitted into each session.
    private var lastSubmit: [Int64: Date] = [:]
    /// Why each line's last try was held (`.held`); gone once a try is not.
    private var holdCauses: [LineKey: HoldCause] = [:]
    /// The lines whose last try was cut off mid-way (`.typed` from the host's
    /// `.mayBeTyped`): the line may or may not be in the prompt.
    private var cutOff: Set<LineKey> = []
    /// The request ids of the lines whose last try was `.returnHeld`.
    private var returnHeldIDs: [LineKey: String] = [:]
    /// Who hears how each held Return ended (`followHeldReturn`), by request id.
    private var heldReturns: [String: (sessionID: Int64, onEvent: (HeldEvent) -> Void)] = [:]
    /// The spec review lines' own order per session: a round's findings
    /// line and a thread's question go one at a time, in filing order.
    private(set) lazy var specReviewLines = SpecReviewLineOrder { [weak self] line, key, sessionID, onHeldEvent in
        // No delivery left (the app is going away): held, never "no session".
        await self?.deliverSpecReviewKeyed(line, key: key, sessionID: sessionID, onHeldEvent: onHeldEvent) ?? .held
    }

    init(terminalCenter: TerminalCenter?) {
        self.terminalCenter = terminalCenter
        terminalCenter?.onDraftChanged = { [weak self] in self?.draftChanged($0) }
        terminalCenter?.onHeldReturnEnded = { [weak self] in self?.heldReturnEnded($0, as: $1) }
    }

    /// Whether a tool call of the session is open (`TerminalCenter.toolCallOpen`).
    func toolCallOpen(_ sessionID: Int64) -> Bool { terminalCenter?.toolCallOpen(sessionID) ?? false }

    /// What a surface says in place of "press Return" about a line left typed
    /// in the session (`WorkchatOutgoing.lookFirst`); nil = the plain words.
    func lookFirst(_ sessionID: Int64) -> String? {
        WorkchatOutgoing.lookFirst(eventsLost: eventsLost(sessionID), toolOpen: toolCallOpen(sessionID))
    }

    /// The line `key` just came to `delivery`: a Return the host holds is
    /// told to `onEvent` once it ends.
    private func followHeldReturn(_ delivery: Delivery, key: LineKey, sessionID: Int64, onEvent: @escaping (HeldEvent) -> Void) {
        guard delivery == .returnHeld, let id = returnHeldIDs.removeValue(forKey: key) else { return }
        // The host holds one Return per session: an earlier line's is over.
        heldReturns = heldReturns.filter { $0.value.sessionID != sessionID }
        heldReturns[id] = (sessionID, onEvent)
    }

    private func heldReturnEnded(_ id: String, as end: TerminalCenter.HeldReturnEnd) {
        guard let line = heldReturns[id] else { return }
        // Kept when the run ended: the pane may take the same run over again
        // (`TerminalCenter.adopt`), and its host then says how the Return ended.
        if end != .sessionEnded, end != .unknown { heldReturns[id] = nil }
        switch end {
        case .submitted:
            lastSubmit[line.sessionID] = now()
            line.onEvent(.tried(.submitted))
        case .givenUp: line.onEvent(.tried(.typed))
        case .ownerReturned: line.onEvent(.tried(.ownerReturned))
        case .sessionEnded: line.onEvent(.tried(.noSession))
        case .unknown: line.onEvent(.tried(.unknown))
        }
    }

    /// The owner's draft in a session changed (`TerminalCenter.onDraftChanged`):
    /// once its prompt holds no text, its held lines are tried again now
    /// (spec 2026-11-24-workchat-polish §6.2) — each through its own check
    /// (`SessionControl.lineCheck`/`workchatLineCheck` in its gate) and the
    /// host's hold, as on a state read.
    func draftChanged(_ sessionID: Int64) {
        guard queues[sessionID] != nil, terminalCenter?.promptHoldsText(sessionID) == false else { return }
        deliverHeldLater()
    }

    /// Sends `line` to the session now, or holds it (`.held`/`.queued`):
    /// a held line goes later, and `onHeldEvent` hears each try. It is
    /// called only for a held line, or one whose Return is held
    /// (`.returnHeld`), never for the result returned here.
    /// `gate`, when given, is asked before every paste of the line (its
    /// first and each held retry). `freshCheck`, when given, is awaited once
    /// the synchronous checks let the line go — then the state is read again
    /// and they run again on it — and a false one drops the line
    /// (`.noSession`): a condition only an async read can tell (the Watchman
    /// courier's phone grant, #2811). `copyingWithoutPaste: false` (the Watchman
    /// courier's line, #2732): a session without bracketed paste gets nothing
    /// and the clipboard is left alone — `.copied` says it did not go.
    /// `returnCheck`, when given, may withhold the Return (`.typed`), on the
    /// first try and on each held retry.
    func deliverLine(
        _ line: String,
        key: LineKey,
        sessionID: Int64,
        gate: Gate? = nil,
        freshCheck: FreshCheck? = nil,
        copyingWithoutPaste: Bool = true,
        returnCheck: ReturnCheck? = nil,
        onHeldEvent: @escaping (HeldEvent) -> Void
    ) async -> Delivery {
        let delivery = await deliver(line, key: key, sessionID: sessionID, gate: gate, freshCheck: freshCheck,
                                     copying: copyingWithoutPaste, returnCheck: returnCheck)
        if delivery == .held || delivery == .queued {
            heldCount += 1
            queueHeldLine(HeldLine(order: heldCount, key: key, sessionID: sessionID, line: line,
                                   run: terminalCenter?.runs[sessionID], gate: gate, freshCheck: freshCheck,
                                   copying: copyingWithoutPaste, returnCheck: returnCheck,
                                   behindAnother: delivery == .queued, onEvent: onHeldEvent))
        }
        followHeldReturn(delivery, key: key, sessionID: sessionID, onEvent: onHeldEvent)
        return delivery
    }

    /// The session states changed or were read again
    /// (`SessionAgentStateCenter.onChange`/`onRead`): each held line whose
    /// session no longer waits on a permission prompt goes now — answers by
    /// ask id (as before the extraction), then other lines oldest first.
    /// One whose session stopped or started again meanwhile goes nowhere —
    /// the session's brief has it.
    func deliverHeld() async {
        let held = queues.values.joined().sorted {
            ($0.key.askID ?? .max, $0.order) < ($1.key.askID ?? .max, $1.order)
        }
        // Native lines go in a sweep of their own: a paste never waits for a
        // native send's confirmation (P9). Without `native_line` none is.
        let native = held.filter { goesNative($0.key, sessionID: $0.sessionID) }
        let nativeSweep = native.isEmpty ? nil : Task { [weak self] in
            for line in native { await self?.retryHeldLine(line) }
        }
        for line in held where !native.contains(where: { $0.order == line.order }) {
            await retryHeldLine(line)
        }
        await nativeSweep?.value
    }

    /// Follows `agentStates`: the permission-prompt hold, the Return's hook
    /// check, the fresh reads, and the held lines tried again on each of its
    /// reads and changes that no delivery made itself (the app's wiring).
    func follow(_ agentStates: SessionAgentStateCenter?) {
        needsApproval = { [weak agentStates] id in agentStates?.statuses[id]?.promptUp == true }
        eventsLost = { [weak agentStates] id in agentStates?.statuses[id]?.eventsLost == true }
        hasHookState = { [weak agentStates] id in agentStates?.statuses[id]?.hooksReported == true }
        // A failed read (or no states at all) vouches for nothing: no Return.
        refreshStates = { [weak agentStates] in await agentStates?.poll() ?? false }
        agentStates?.onChange = { [weak self] in self?.statesRead() }
        // Also on an unchanged read: a line held because a read failed.
        agentStates?.onRead = { [weak self] in self?.statesRead() }
    }

    /// The session states were read or changed: the held lines are tried
    /// again — unless a delivery's own read did it (each try would set off
    /// the next one without end).
    func statesRead() {
        // Each read tells the hosts whether a dialog is up (Go `PromptHint`).
        terminalCenter?.syncPromptHints()
        guard ownReads == 0 else { return }
        deliverHeldLater()
    }

    /// `deliverHeld` in a task of its own.
    private func deliverHeldLater() {
        retriesStarted += 1
        let id = retriesStarted
        retries[id] = Task { [weak self] in
            await self?.deliverHeld()
            self?.retries[id] = nil
        }
    }

    /// Returns once no later try of the held lines is left, one such a try
    /// starts included (a test seam).
    func settled() async {
        while let retry = retries.values.first { await retry.value }
    }

    /// The launch's reattach of the session host's runs is done
    /// (`TerminalCenter.hostRunsSettled`): before it, a session not live may
    /// only be one not reattached yet.
    var hostRunsSettled: Bool { terminalCenter?.hostRunsSettled == true }

    /// The session's current process run (`TerminalCenter.runs`); nil = none.
    func run(_ sessionID: Int64) -> Int? {
        terminalCenter?.runs[sessionID]
    }

    /// Whether the session runs now.
    func isLive(_ sessionID: Int64) -> Bool {
        terminalCenter?.liveIDs.contains(sessionID) == true
    }

    /// When a line was last submitted into the session (its Return sent);
    /// nil when none was this launch.
    func submittedAt(_ sessionID: Int64) -> Date? {
        lastSubmit[sessionID]
    }

    /// Why the line `key`'s last try was held; nil when it was not.
    func holdCause(_ key: LineKey) -> HoldCause? { holdCauses[key] }

    /// Whether the line `key`'s last try (`.typed`) was cut off mid-way, so
    /// nobody knows it reached the prompt — the courier does not count it
    /// sent (#2732).
    func wasCutOff(_ key: LineKey) -> Bool { cutOff.contains(key) }

    /// Tries the held line `key` now under `gate` in place of its own (kept for
    /// its later tries), ahead of any earlier held line but back at its own place
    /// in the queue when held again, and only into the run it was held for: its
    /// run ended or changed since, `.noSession`. nil when it is not held (gone,
    /// or its retry under way). No `onEvent` is sent: the caller has the result.
    func retryHeld(sessionID: Int64, key: LineKey, gate: @escaping Gate) async -> Delivery? {
        guard var held = queues[sessionID]?.first(where: { $0.key == key }) else { return nil }
        held.gate = gate
        removeHeldLine(held)
        let sameRun = terminalCenter?.runs[sessionID] == held.run
        let delivery = sameRun
            ? await deliver(held.line, key: key, sessionID: sessionID, gate: gate, freshCheck: held.freshCheck,
                            copying: held.copying, returnCheck: held.returnCheck)
            : .noSession
        if delivery == .held || delivery == .queued {
            held.behindAnother = delivery == .queued
            queueHeldLine(held)
        }
        followHeldReturn(delivery, key: key, sessionID: sessionID, onEvent: held.onEvent)
        return delivery
    }

    /// The keys of a session's held and queued lines.
    func heldKeys(sessionID: Int64) -> Set<LineKey> {
        Set((queues[sessionID] ?? []).map(\.key))
    }

    /// Drops a session's held lines `include` picks: they are not typed at
    /// all. Returns their keys; no event is sent for them.
    @discardableResult
    func dropHeld(sessionID: Int64, where include: (LineKey) -> Bool) -> [LineKey] {
        let dropped = (queues[sessionID] ?? []).filter { include($0.key) }
        for line in dropped { holdCauses[line.key] = nil }
        queues[sessionID]?.removeAll { include($0.key) }
        if queues[sessionID]?.isEmpty == true { queues[sessionID] = nil }
        return dropped.map(\.key)
    }

    /// `snapshot` is a sweep's copy (`deliverHeld`): the line is tried as the
    /// live queue holds it now — gone, or with the gate a `retryHeld` set since.
    private func retryHeldLine(_ snapshot: HeldLine) async {
        guard let held = queues[snapshot.sessionID]?.first(where: { $0.order == snapshot.order }),
              !isGoing(held.key, sessionID: held.sessionID) else { return }
        if needsApproval(held.sessionID) {
            held.onEvent(.awaitingApproval)
            return
        }
        // The run it was held for may be over: then it goes the way of any
        // held line of an ended run, below.
        if eventsLost(held.sessionID), terminalCenter?.runs[held.sessionID] == held.run {
            held.onEvent(.eventsLost)
            return
        }
        // Taken before any wait, so an overlapping call never sends it twice.
        removeHeldLine(held)
        let sameRun = terminalCenter?.runs[held.sessionID] == held.run
        let delivery = sameRun
            ? await deliver(held.line, key: held.key, sessionID: held.sessionID, gate: held.gate,
                            freshCheck: held.freshCheck, copying: held.copying, returnCheck: held.returnCheck)
            : .noSession
        if delivery == .held || delivery == .queued {
            var again = held
            again.behindAnother = delivery == .queued
            queueHeldLine(again)
        }
        held.onEvent(.tried(delivery))
        followHeldReturn(delivery, key: held.key, sessionID: held.sessionID, onEvent: held.onEvent)
    }

    /// The line goes to a running session: queued while another line is
    /// going to it, held while it waits on a permission prompt (a Return
    /// could confirm the prompt's default) or while its state cannot be read
    /// right before the paste, otherwise pasted, and submitted after
    /// the agent's `AgentInputProfile.submitSettle` only when the state read after the
    /// pause succeeded too, the session's hooks
    /// reported this run (a state, or the run's mark) and still show no
    /// permission prompt after
    /// the pause, and its prompt held no text not submitted; else the paste
    /// waits for the owner's Return. While the agent works, Claude Code
    /// queues the submitted line for its next turn. Without bracketed paste
    /// the line is copied, never typed. A line's `gate` that holds it holds
    /// it before the paste; `copying: false` leaves the clipboard alone.
    private func deliver(
        _ line: String,
        key: LineKey,
        sessionID: Int64,
        gate: Gate?,
        freshCheck: FreshCheck? = nil,
        copying: Bool = true,
        returnCheck: ReturnCheck? = nil
    ) async -> Delivery {
        holdCauses[key] = nil
        cutOff.remove(key)
        guard let center = terminalCenter, center.liveIDs.contains(sessionID),
              let run = center.runs[sessionID] else { return .noSession }
        let nativeKind = goesNative(key, sessionID: sessionID)
        // A native-kind paste waits for a native send too: the host may be
        // pasting that one (no usable channel), and the app cannot tell.
        guard !isGoing(native: nativeKind, sessionID: sessionID) else { return .queued }
        // Reserved before the conversation read, with nothing awaited since
        // the guard, so a line that comes during the read queues behind this
        // one (#3436). A native-kind line holds both slots over the read: with
        // no conversation the host pastes it, under the paste's guard.
        var holdsPaste = true
        var holdsNative = nativeKind
        delivering.insert(sessionID)
        if nativeKind { nativeDelivering.insert(sessionID) }
        defer {
            if holdsPaste { delivering.remove(sessionID) }
            if holdsNative { nativeDelivering.remove(sessionID) }
            // The lines queued behind this one go next — only those whose
            // guard is free now: one still behind a native send waits for
            // that send's end. Lines held for a reason of their own wait for
            // the next state read: retrying them here would only hold them
            // again, and again after that.
            if queues[sessionID]?.contains(where: { $0.behindAnother && !isGoing($0.key, sessionID: sessionID) }) == true {
                deliverHeldLater()
            }
        }
        let conversation = nativeKind ? await self.conversation(sessionID) ?? "" : ""
        // The session may have started a new run during the read: the line
        // was meant for the one before (PROJ-12), and must not queue under
        // the new run's stamp.
        guard center.liveIDs.contains(sessionID), center.runs[sessionID] == run else { return .noSession }
        let native = !conversation.isEmpty
        if native {
            // A native send holds no paste (P9): the pastes queued during the
            // read go now.
            delivering.remove(sessionID)
            holdsPaste = false
            if queues[sessionID]?.contains(where: { $0.behindAnother && !isGoing($0.key, sessionID: sessionID) }) == true {
                deliverHeldLater()
            }
        } else if holdsNative {
            nativeDelivering.remove(sessionID)
            holdsNative = false
        }
        // A failed read leaves the last good state, which may miss a
        // permission prompt shown since: hold, and try again on the next
        // read that succeeds (`SessionAgentStateCenter.onRead`).
        let fresh = await ownRead()
        if let refused = refusal(key: key, sessionID: sessionID, run: run, fresh: fresh, gate: gate) { return refused }
        // The line's own async condition (a CLI call) only for a line the free checks above let go; the state may
        // change during its await, so the state is read again after it (a permission prompt shown meanwhile is seen,
        // PROJ-12, #2732 R1) and the checks run again on that read, with nothing awaited between them and the paste.
        if let freshCheck {
            guard await freshCheck() else {
                NSLog("%@: session %lld: %@ dropped — its fresh check refused it", key.logSource, sessionID, key.logNoun)
                // `.noSession`, as a gate's `.drop`: the line is over and leaves the queue. The caller that passed
                // the check knows its own reason (the Watchman courier records it, #2811).
                return .noSession
            }
            let freshAgain = await ownRead()
            if let refused = refusal(key: key, sessionID: sessionID, run: run, fresh: freshAgain, gate: gate) {
                return refused
            }
        }
        // The session host types it (`Deliver`): the pre-check and the
        // re-check after the pause are this side's, the paste, the pause,
        // the run and the prompt state the host's.
        let reread: @MainActor () async -> Bool = { [weak self] in await self?.ownRead() ?? false }
        let result = await center.deliver(line, sessionID: sessionID, keepingLineBreaks: key.keepsLineBreaks,
                                          keepingFormatCharacters: key.keepsFormatCharacters,
                                          delay: center.inputProfile(sessionID).submitSettle,
                                          holdIfPromptText: key.holdsOverPromptText,
                                          copyingWithoutPaste: copying,
                                          allowNative: native, conversation: conversation,
                                          refresh: reread) { [weak self] in
            self?.mayReturn(key: key, sessionID: sessionID, returnCheck: returnCheck) ?? false
        }
        return settled(result, key: key, sessionID: sessionID)
    }

    /// What the host's delivery means for the line.
    private func settled(_ result: TerminalCenter.HandoffDelivery, key: LineKey, sessionID: Int64) -> Delivery {
        switch result {
        case .submitted:
            lastSubmit[sessionID] = now()
            return .submitted
        // A delivery cut off mid-way may have typed the line: the owner
        // checks the prompt and presses Return — never "no session", which
        // would also send the answer to the brief.
        case .pasted: return .typed
        case let .returnHeld(id):
            returnHeldIDs[key] = id
            return .returnHeld
        case .ownerReturned: return .ownerReturned
        case .mayBeTyped:
            cutOff.insert(key)
            return .typed
        case .copied: return .copied
        case .held: return .held
        // No paste hint, not cut off: nobody asks for a Return (P25).
        case .unknown: return .unknown
        case .noSession: return .noSession
        }
    }

    /// The synchronous checks before a paste: what becomes of the line when one refuses it, nil when all let it go.
    private func refusal(key: LineKey, sessionID: Int64, run: Int, fresh: Bool, gate: Gate?) -> Delivery? {
        // A relaunch during the read is a new run: the line was meant for
        // the one before, whose brief has it (board #387).
        guard let center = terminalCenter, center.liveIDs.contains(sessionID), center.runs[sessionID] == run else {
            return .noSession
        }
        let cause: HoldCause? = if !fresh {
            .stateReadFailed
        } else if needsApproval(sessionID) {
            .needsApproval
        } else if eventsLost(sessionID) {
            .eventsLost
        } else {
            nil
        }
        if let cause {
            NSLog("%@: session %lld: %@ held — %@", key.logSource, sessionID, key.logNoun, cause.logReason)
            holdCauses[key] = cause
            return .held
        }
        switch gate?(sessionID) ?? .go {
        case .go:
            return nil
        case .hold:
            NSLog("%@: session %lld: %@ held — %@", key.logSource, sessionID, key.logNoun, HoldCause.gate.logReason)
            holdCauses[key] = .gate
            return .held
        case .drop:
            NSLog("%@: session %lld: %@ dropped — it is over", key.logSource, sessionID, key.logNoun)
            return .noSession
        }
    }

    /// The line goes through the session's own channel: a line of that
    /// kind (`goesNative`) to a host that announced `native_line`.
    private func goesNative(_ key: LineKey, sessionID: Int64) -> Bool {
        key.goesNative && terminalCenter?.nativeLine(sessionID) == true
    }

    /// A line of `key`'s kind is going to the session right now.
    private func isGoing(_ key: LineKey, sessionID: Int64) -> Bool {
        isGoing(native: goesNative(key, sessionID: sessionID), sessionID: sessionID)
    }

    /// A paste waits only for a paste, never for a native send's
    /// confirmation (P9). A line of a native kind waits for a native one —
    /// whether it goes natively or, with no conversation, as a paste: the
    /// line in flight may be a fallback the host is pasting — and for a
    /// paste going now too: should the host paste it after all (no usable
    /// channel), it would land in that paste's pause, and both would stay
    /// in the prompt unsent.
    private func isGoing(native: Bool, sessionID: Int64) -> Bool {
        delivering.contains(sessionID) || native && nativeDelivering.contains(sessionID)
    }

    /// A delivery's own fresh read of the states.
    private func ownRead() async -> Bool {
        ownReads += 1
        defer { ownReads -= 1 }
        return await refreshStates()
    }

    /// Whether the line's Return may follow after the pause; the condition
    /// that withholds it is logged.
    private func mayReturn(key: LineKey, sessionID: Int64, returnCheck: ReturnCheck?) -> Bool {
        let withheld: String? = if eventsLost(sessionID) {
            HoldCause.eventsLost.logReason
        } else if !hasHookState(sessionID) {
            "no hook state this run"
        } else if needsApproval(sessionID) {
            HoldCause.needsApproval.logReason
        } else if returnCheck?(sessionID) == false {
            "the agent is not idle any more and takes no input mid-turn"
        } else {
            nil
        }
        if let withheld { NSLog("%@: session %lld: Return withheld — %@", key.logSource, sessionID, withheld) }
        return withheld == nil
    }

    /// Back in its session's queue at its own place: a line held again
    /// keeps its turn.
    private func queueHeldLine(_ held: HeldLine) {
        var queue = queues[held.sessionID] ?? []
        let index = queue.firstIndex { $0.order > held.order } ?? queue.count
        queue.insert(held, at: index)
        queues[held.sessionID] = queue
    }

    /// Out of the queue, its last hold's cause with it (a try that holds it again sets a new one).
    private func removeHeldLine(_ held: HeldLine) {
        holdCauses[held.key] = nil
        queues[held.sessionID]?.removeAll { $0.order == held.order }
        if queues[held.sessionID]?.isEmpty == true { queues[held.sessionID] = nil }
    }
}

extension SessionLineDelivery.HoldCause {
    /// The app log's words for it.
    fileprivate var logReason: String {
        switch self {
        case .stateReadFailed: "state read failed"
        case .needsApproval: "permission prompt (needsApproval)"
        case .eventsLost: "the agent's events are lost, a permission prompt may be up"
        case .gate: "its own condition"
        }
    }
}

extension SessionLineDelivery.LineKey {
    /// The ask an answer's line is for; nil for another line.
    var askID: Int64? {
        if case let .ask(id) = self { id } else { nil }
    }

    /// The line may go through the session's own channel (`allowNative`,
    /// P17): an answer, a review round and the spec review's lines — the
    /// app's own words. The owner's own words — the phone's input (a
    /// Watchman correction typed as input too), the Workchat's and a
    /// Watchman correction — always paste.
    var goesNative: Bool {
        switch self {
        case .ask, .review, .specReview, .specReviewQuestion: true
        case .input, .workchat, .watchmanCorrection: false
        }
    }

    /// The owner's own text — the phone's, the Workchat's and a Watchman
    /// correction — keeps its format characters (emoji joiners); an
    /// answer's and a review's lines are the app's own.
    var keepsFormatCharacters: Bool {
        switch self {
        case .input, .workchat, .watchmanCorrection: true
        case .ask, .review, .specReview, .specReviewQuestion: false
        }
    }

    /// Only the phone's lines are held by the host, nothing written, while
    /// the prompt holds text (PROJ-16); every other line is typed beside
    /// it without its Return (PROJ-12).
    var holdsOverPromptText: Bool {
        if case .input = self { true } else { false }
    }

    /// Only the Workchat's lines keep their paragraphs (owner ask #421,
    /// PROJ-12 amended); every other line is pasted as one line.
    var keepsLineBreaks: Bool {
        if case .workchat = self { true } else { false }
    }

    /// The app log's source: an answer's lines keep `OwnerAsks` (PROJ-12).
    fileprivate var logSource: String {
        switch self {
        case .ask: "OwnerAsks"
        case .input: "SessionInput"
        case .review: "review"
        case .workchat: "Workchat"
        case .specReview: "SpecReviewLoop"
        case .specReviewQuestion: "SpecReviewThread"
        case .watchmanCorrection: "WatchmanJournal"
        }
    }

    fileprivate var logNoun: String {
        switch self {
        case .ask: "answer"
        case .input, .review, .workchat, .specReview, .specReviewQuestion, .watchmanCorrection: "line"
        }
    }
}

/// A line waiting for its session to leave a permission prompt, or for the
/// line before it.
private struct HeldLine {
    /// When it was first held: the queue's order.
    let order: Int
    let key: SessionLineDelivery.LineKey
    let sessionID: Int64
    let line: String
    /// The session's process run (`TerminalCenter.runs`) when the line was
    /// held; it never goes into a later run (that run's brief has it).
    let run: Int?
    var gate: SessionLineDelivery.Gate?
    let freshCheck: SessionLineDelivery.FreshCheck?
    /// False: without bracketed paste it is not put on the clipboard (`deliverLine`'s `copyingWithoutPaste`).
    let copying: Bool
    let returnCheck: SessionLineDelivery.ReturnCheck?
    /// Its last try found another line going to the session (`.queued`):
    /// that line's end tries it again.
    var behindAnother: Bool
    let onEvent: (SessionLineDelivery.HeldEvent) -> Void
}
