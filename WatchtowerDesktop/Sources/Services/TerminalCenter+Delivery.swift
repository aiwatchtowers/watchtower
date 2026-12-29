import AppKit
import WatchtowerCore

/// The app's lines into a session through its host's `Deliver` (PROJ-12) and the
/// Mac's mirror of each session's prompt (`drafts`): the owner's keys, the
/// host's delivery events, and what the app's pre-checks read from them.
extension TerminalCenter {
    /// How a line reached the session.
    enum HandoffDelivery: Equatable {
        /// Pasted, then Return — the host's, or the owner's own during the
        /// pause.
        case submitted
        /// Pasted; the owner presses Return (`pasteHints`).
        case pasted
        /// Pasted; the host presses Return itself once the open tool call
        /// ends (`heldReturns`). `onHeldReturnEnded` says how line `id` ended.
        case returnHeld(id: String)
        /// Bracketed paste was off: on the clipboard (`clipboardHints`).
        case copied
        /// `holdIfPromptText` and the prompt held text: nothing written.
        case held
        /// The host took the line but its connection ended (dropped, or no
        /// answer in time) before it said what it did: the line may be in
        /// the prompt, submitted or not. The pane asks for Return.
        case mayBeTyped
        /// A line that may go through the run's own channel (`allowNative`)
        /// that the channel did not confirm, or whose delivery broke after
        /// the request went out: it may have reached the session. The same
        /// for one whose held Return ended after the owner pressed his own
        /// (`HeldReturnEnd.unknown`). Never sent again, never "typed", no
        /// paste hint (P25).
        case unknown
        case noSession
    }

    /// The session's host may send a line through the run's own channel
    /// (`native_line`): a native line then takes `SessionLineDelivery`'s
    /// guard of its own, beside the paste's.
    func nativeLine(_ sessionID: Int64) -> Bool {
        guard states[sessionID] == .running, let process = processes[sessionID] else { return false }
        return process.hostDelivers && process.nativeLine
    }

    /// "Hand to Claude Code" (spec 2026-10-02 §9.5) and every line the app
    /// types into a session (PROJ-12, board #379) — through the session
    /// host's `Deliver` (Go hub phase 3, spec §8 p. 4b): the host pastes
    /// `text` as one bracketed paste (a hand-off keeps its line breaks, an
    /// answer line passes `keepingLineBreaks: false`) and writes a Return of
    /// its own only when `canSubmit` held before the paste and, after the
    /// pause (`delay`, nil = the agent profile's `pasteSettle`), its
    /// re-check finds `refresh` succeeded (the caller re-reads the agent
    /// state, its poll may be up to 1 s stale), `canSubmit` still holds and
    /// no permission dialog is up (`dialogMayBeUp`) — and only into the
    /// same process run and a prompt that held nothing before and after the
    /// pause, which the host keeps (`internal/sessionhost/deliver.go`). An
    /// owner's submitting Return in the pause sent the line unless that
    /// re-check failed or shows a dialog. Without bracketed paste the line
    /// goes to the clipboard, nothing typed. The app never writes the line
    /// to the PTY itself; the pane's hints follow the host's delivery
    /// events (`deliveryEvent`). A second delivery while one is in its
    /// pause is only pasted, beside it (the host's pending Return).
    /// `copyingWithoutPaste: false`: without bracketed paste nothing is
    /// written and the clipboard is left alone (`.copied` all the same).
    func deliver(
        _ text: String,
        sessionID: Int64,
        keepingLineBreaks: Bool = true,
        keepingFormatCharacters: Bool = false,
        delay: Duration? = nil,
        holdIfPromptText: Bool = false,
        copyingWithoutPaste: Bool = true,
        allowNative: Bool = false,
        conversation: String = "",
        refresh: @escaping @MainActor () async -> Bool = { true },
        submitIf canSubmit: @escaping @MainActor () -> Bool
    ) async -> HandoffDelivery {
        guard states[sessionID] == .running, let process = processes[sessionID] else { return .noSession }
        guard process.hostDelivers else {
            // A v1-only host: typed here, as before v2 — and held here over text in the prompt when asked, as a v2
            // host holds it (#2732 J4).
            if let refused = v1Refusal(sessionID, bracketedPaste: process.bracketedPasteMode,
                                       holdIfPromptText: holdIfPromptText, copyingWithoutPaste: copyingWithoutPaste) {
                return refused
            }
            return await typeLocally(text, sessionID: sessionID, keepingLineBreaks: keepingLineBreaks,
                                     keepingFormatCharacters: keepingFormatCharacters, delay: delay,
                                     refresh: refresh, submitIf: canSubmit)
        }
        let native = allowNative && process.nativeLine
        var line = SessionDeliverLine(
            id: "mac-\(UUID().uuidString)", text: text, keepLineBreaks: keepingLineBreaks,
            keepFormat: keepingFormatCharacters, settle: delay, submitIf: false, holdIfPromptText: holdIfPromptText,
            allowNative: native, conversation: native ? conversation : ""
        )
        let id = line.id
        let startedRun = runs[sessionID] // PROJ-12: the run this line was meant for
        ownLines[id] = OwnLine(sessionID: sessionID, keysAtStart: ownerKeys[sessionID, default: 0])
        // A native line writes nothing into the prompt while it waits for
        // its confirmation: a paste does not wait for it (P9). Should the
        // host paste it instead, the host's own pending Return holds the
        // next line's Return, and its `pasted` event shows it.
        countDelivering(sessionID, native: native, by: 1)
        defer { countDelivering(sessionID, native: native, by: -1) }
        replaceBars(sessionID, native: native)
        let endsInBackslash = Self.lineEndsInBackslash(line)
        line.submitIf = asksForReturn(sessionID, canSubmit: canSubmit(), endsInBackslash: endsInBackslash)
        let outcome = await process.deliver(line) { [weak self] in
            let fresh = await refresh()
            // An open tool call alone keeps the Return back: the host holds it (Go `sessionline.Gate`).
            let may = canSubmit(), open = self?.toolCallOpen(sessionID) ?? false
            let reply = DeliverCheckReply(
                fresh: fresh, canSubmit: may && !open, answersDialog: self?.dialogMayBeUp(sessionID) ?? true, toolOpen: may && open
            )
            if !reply.fresh { self?.logWithheld(sessionID, "the state read after the pause failed") }
            return reply
        }
        // The process object survives a restart: the run token tells the runs apart.
        let sameRun = processes[sessionID] === process && runs[sessionID] == startedRun
        let own = ownLines[id] // read before the reply applies it
        ownLineReplied(id, sessionID: sessionID, outcome: outcome, sameRun: sameRun, endsInBackslash: endsInBackslash)
        nativeLineReplied(id, sessionID, native: native, outcome: outcome, sameRun: sameRun, own: own)
        switch outcome {
        case .submitted:
            return .submitted
        case .typed:
            return .pasted
        case .returnHeld:
            return returnHeldReplied(id, sessionID: sessionID, sameRun: sameRun, own: own)
        case let .held(reason):
            logWithheld(sessionID, "held by the session host (\(reason))")
            return .held
        case .noPasteMode:
            if copyingWithoutPaste {
                copyForNoPaste(text, sessionID: sessionID, keepingLineBreaks: keepingLineBreaks,
                               keepingFormatCharacters: keepingFormatCharacters)
            }
            return .copied
        case .interrupted:
            // The host had the line; it may sit in the prompt, Return or
            // not. Never "no session": the owner checks and presses Return.
            logWithheld(sessionID, "the delivery's connection ended before the host answered")
            if sameRun { pasteHints.insert(sessionID) }
            return .mayBeTyped
        case .unknown:
            // It may have reached the session through its channel: no
            // paste hint, no Return asked for, never sent again (P25).
            logWithheld(sessionID, "the session's channel did not confirm the line")
            return .unknown
        case .noSession:
            return .noSession
        }
    }

    private func asksForReturn(_ sessionID: Int64, canSubmit: Bool, endsInBackslash: Bool) -> Bool {
        guard canSubmit else {
            logWithheld(sessionID, "the session's state, before the paste")
            return false
        }
        guard !endsInBackslash else {
            // Never asked for, so a host that would still press it (an older
            // v2 one, adopted across an update) leaves the line typed too.
            logWithheld(sessionID, "the line ends in a backslash: a Return would be a line break")
            return false
        }
        return true
    }

    /// The host presses the line's Return itself; its end may have come
    /// before this reply (another connection).
    private func returnHeldReplied(_ id: String, sessionID: Int64, sameRun: Bool, own: OwnLine?) -> HandoffDelivery {
        if own?.event == .submitted { return .submitted }
        // Before the run's end: the owner's own Return may have sent it.
        if own?.returnUnsure == true { return .unknown }
        // Its run ended with the Return held: not sent, if the pane saw all of it.
        guard sameRun, states[sessionID] == .running else { return own?.linkDropped == false ? .noSession : .unknown }
        guard let own, !own.returnGivenUp else { return .pasted }
        holdReturn(sessionID, id: id)
        return .returnHeld(id: id)
    }

    /// The next delivery replaces the bars of the last one. A native line
    /// writes nothing into the prompt: a line left typed there, or one
    /// waiting on the clipboard, keeps its "press Return" bar; only an
    /// answer's waiting bar (held, queued) goes, as that answer may be the
    /// one going now.
    private func replaceBars(_ sessionID: Int64, native: Bool) {
        guard native else {
            clipboardHints.remove(sessionID)
            dropPasteHint(sessionID) // a bar cleared, nothing pasted yet: its `pasted` event follows
            answerHints[sessionID] = nil
            return
        }
        switch answerHints[sessionID] {
        case .held?, .stillHeld?, .heldEventsLost?, .queued?: answerHints[sessionID] = nil
        case .typed?, .copied?, nil: break
        }
    }

    /// A native-capable line the host pasted after all (no usable channel)
    /// and left typed — the channel never answers `typed`. The prompt now
    /// holds it, so an earlier answer's typed or copied bar no longer
    /// tells the owner what to do (it would hide this line's "press
    /// Return"): it goes, and the line's own bar shows. An answer's waiting
    /// bar set meanwhile stays.
    /// The reply says what the line's `left_typed` event says, on another
    /// connection, so it shows the hint unless the owner dismissed it or the
    /// event stream went past the line: a paste after its `left_typed` (the
    /// host sends a line's own `pasted` before that) is a later line's, and
    /// has the last word (`LineEvent.pastedOver`), or the owner's dismissal
    /// (`PasteHint.isFinal`) does. `own` is the delivery's
    /// entry read before the reply applied it (nil: the prompt was cleared
    /// meanwhile).
    private func nativeLineReplied(
        _ id: String, _ sessionID: Int64, native: Bool, outcome: DeliverOutcome, sameRun: Bool, own: OwnLine?
    ) {
        guard native, outcome == .typed || outcome == .returnHeld, sameRun else { return }
        switch answerHints[sessionID] {
        case .typed?, .copied?: answerHints[sessionID] = nil
        case .held?, .stillHeld?, .heldEventsLost?, .queued?, nil: break
        }
        // `own`, not the entry: the reply drops an entry its event applied, and
        // with it the owner's dismissal of the hint that event showed.
        guard let own, own.event != .pastedOver, own.event != .submitted, !own.returnGivenUp, !own.hint.isFinal else { return }
        showPasteHint(sessionID, for: id)
    }

    /// Shows the paste hint ("press Return") for line `id`: the app's own
    /// (`ownLines`), another client's, or nil from a host before the id.
    /// Never over an ask's answer bar (`answerHints`), never again for an
    /// own line whose hint the owner dismissed or an answer's typed bar took
    /// over (`PasteHint.isFinal`).
    private func showPasteHint(_ sessionID: Int64, for id: String?) {
        guard answerHints[sessionID] == nil else { return }
        if let id, let own = ownLines[id] {
            guard !own.hint.isFinal else { return }
            ownLines[id]?.hint = .shown
        }
        pasteHints.insert(sessionID)
    }

    /// The session's paste hint goes without the owner (a paste, the next
    /// delivery, an answer's bar): an own line's shown hint is only cleared,
    /// so its `left_typed` event, or its reply, may show it again. Only a
    /// paste (`pasted`: a `pasted` event, the app's own paste) moves the
    /// paste order on: a line whose `left_typed` came already is then past,
    /// and its reply shows nothing. A bar cleared with nothing pasted (the
    /// next delivery before its paste, an answer's bar, the owner's Dismiss
    /// of another bar) leaves the order alone.
    func clearPasteHint(_ sessionID: Int64, pasted: Bool) {
        pasteHints.remove(sessionID)
        for (id, own) in ownLines where own.sessionID == sessionID {
            if own.hint == .shown { ownLines[id]?.hint = .cleared }
            if pasted, own.event == .leftTyped { ownLines[id]?.event = .pastedOver }
        }
    }

    /// A paste going to the session (`delivering`) — a native line never
    /// counts (P9).
    private func countDelivering(_ sessionID: Int64, native: Bool, by step: Int) {
        guard !native else { return }
        let count = delivering[sessionID, default: 0] + step
        delivering[sessionID] = count > 0 ? count : nil
    }

    /// Why a v1-only host's line is not typed: no bracketed paste for a line that may not use the clipboard, or
    /// text in the prompt for a line asked to hold over it; nil = it is typed.
    private func v1Refusal(
        _ sessionID: Int64, bracketedPaste: Bool, holdIfPromptText: Bool, copyingWithoutPaste: Bool
    ) -> HandoffDelivery? {
        if !copyingWithoutPaste, !bracketedPaste { return .copied }
        guard holdIfPromptText, promptHoldsText(sessionID) else { return nil }
        logWithheld(sessionID, "held: the prompt holds text")
        return .held
    }

    /// A session without bracketed paste: the line goes to the clipboard, with the pane's hint.
    private func copyForNoPaste(_ text: String, sessionID: Int64, keepingLineBreaks: Bool, keepingFormatCharacters: Bool) {
        if case let .clipboard(copy) = WorkbenchCommentPrompt.terminalPayload(
            text, bracketedPaste: false, keepingLineBreaks: keepingLineBreaks,
            keepingFormatCharacters: keepingFormatCharacters
        ) {
            copyToClipboard(copy)
        }
        dropPasteHint(sessionID)
        clipboardHints.insert(sessionID)
    }

    /// The host's reply to the app's own line `id`. A line that sits (or may sit) in the
    /// prompt unsubmitted goes into the mirror from this reply or its `left_typed` event,
    /// whichever came first (an interrupted one's event may never come: its entry goes with
    /// the run, or with a host that names no line); any other outcome ends the entry.
    private func ownLineReplied(
        _ id: String, sessionID: Int64, outcome: DeliverOutcome, sameRun: Bool, endsInBackslash: Bool
    ) {
        switch outcome {
        case .typed where sameRun, .returnHeld where sameRun, .interrupted where sameRun:
            lineLeftTyped(sessionID, id: id, endsInBackslash: endsInBackslash)
        case .typed, .returnHeld, .interrupted, .submitted, .held, .noPasteMode, .noSession, .unknown:
            ownLines[id] = nil
        }
    }

    /// A delivery event of the session's current run (the host's, for any
    /// client's delivery — the app's or the hub's): the pane's bars.
    func deliveryEvent(_ sessionID: Int64, _ event: SessionHostDeliveryEvent) {
        switch event.kind {
        case .pasted:
            clipboardHints.remove(sessionID)
            dropPasteHint(sessionID, pasted: true)
        case .leftTyped where !event.returnHeld && event.id != nil && heldReturns[sessionID] == event.id:
            heldReturnGivenUp(sessionID, besideText: event.besideText)
        case .leftTyped:
            if event.returnHeld, let id = event.id { holdReturn(sessionID, id: id) }
            if event.id == nil {
                // A host before the id: no event will name the app's lines. A reply still to
                // come for one of them then misses `ownLines` and reads as another client's
                // line (`\` unknown): a false hold at worst, never a false empty.
                ownLines = ownLines.filter { $0.value.sessionID != sessionID || !$0.value.applied }
            }
            // Before `lineLeftTyped`, which drops an entry the reply applied: the
            // hint shows unless the owner dismissed it for this line (a `pasted`
            // since the reply showed it only cleared it).
            if let id = event.id { ownLines[id]?.event = .leftTyped }
            showPasteHint(sessionID, for: event.id)
            lineLeftTyped(sessionID, id: event.id, endsInBackslash: event.endsInBackslash)
            if event.besideText { sharedPrompts.insert(sessionID) }
        case .submitted:
            if let id = event.id { heldLineSubmitted(sessionID, id: id) }
        }
    }

    /// The host pressed the Return it held for an open tool call: the line it
    /// had named as left typed is sent, so the bars that ask for its Return
    /// go. The prompt is empty again, unless the owner's key reached the Mac
    /// since: the host may have read that key after its Return.
    private func heldLineSubmitted(_ sessionID: Int64, id: String) {
        guard let held = heldLines[sessionID], held.id == id else { return }
        heldLines[sessionID] = nil
        ownLines[id]?.event = .submitted
        dropPasteHint(sessionID)
        if answerHints[sessionID] == .typed { answerHints[sessionID] = nil }
        defer { endHeldReturn(sessionID, as: .submitted) }
        guard held.keys == ownerKeys[sessionID, default: 0] else { return leaveDraftInexact(sessionID) }
        drafts[sessionID] = nil
    }

    /// The host holds line `id`'s Return for an open tool call: the bars of
    /// a line left typed say so and ask for nothing, as the owner's Return
    /// could answer the prompt that call waits at. A host before `return_held`
    /// never says it, so its lines ask for a Return.
    private func holdReturn(_ sessionID: Int64, id: String) {
        guard heldReturns[sessionID] != id else { return }
        endHeldReturn(sessionID, as: .givenUp)
        heldReturns[sessionID] = id
        ownerReturnsInHold.remove(sessionID)
        if hostLinks[sessionID] != nil || ownLines[id]?.linkDropped == true { unseenHolds.insert(sessionID) }
    }

    /// The host gave the held Return up (the owner typed, another line came):
    /// the owner presses it now, so the bar asks for it, also after a Dismiss
    /// of the one that said it goes by itself. After a Return of the owner's
    /// own since the hold began nobody knows: it sent the line, or answered a
    /// prompt of the open call the agent does not report. No bar asks for
    /// another, and the draft stays inexact, as the line may still be there.
    private func heldReturnGivenUp(_ sessionID: Int64, besideText: Bool) {
        if let id = heldReturns[sessionID] { ownLines[id]?.returnGivenUp = true }
        heldLines[sessionID] = nil
        leaveDraftInexact(sessionID)
        if ownerReturnsInHold.contains(sessionID) {
            if let id = heldReturns[sessionID] { ownLines[id]?.returnUnsure = true }
            endHeldReturn(sessionID, as: .unknown)
            dropPasteHint(sessionID)
            if answerHints[sessionID] == .typed { answerHints[sessionID] = nil }
            return
        }
        if answerHints[sessionID] == nil { pasteHints.insert(sessionID) }
        if besideText { sharedPrompts.insert(sessionID) }
        endHeldReturn(sessionID, as: .givenUp)
    }

    /// The pane lost the session's host, or has it back.
    /// While it is away the host may press a Return it holds: the mark stays
    /// when the link is back, as a finished run reads connected right before
    /// its exit.
    func hostLinkMoved(_ sessionID: Int64, connected: Bool) {
        guard !connected else { return }
        if heldReturns[sessionID] != nil { unseenHolds.insert(sessionID) }
        for (id, own) in ownLines where own.sessionID == sessionID { ownLines[id]?.linkDropped = true }
    }

    /// How a Return the host held ended.
    enum HeldReturnEnd: Equatable {
        /// The host pressed it.
        case submitted
        /// The host left it to the owner: the line sits in the prompt.
        case givenUp
        /// Its run ended under the pane's eyes with no event: the line was not sent, and no prompt holds it.
        case sessionEnded
        /// The pane had lost the run's host for a while since the hold began,
        /// or let the run go without seeing it end: the host may press the
        /// Return unseen. Or the owner pressed his own Return during the hold:
        /// it sent the line, or answered a prompt the open call waited at.
        case unknown
    }

    /// Nothing holds the session's Return any more (`end`). Known limit: an
    /// event lost with the pane's connection leaves the bar as it was, which
    /// asks the owner for nothing.
    func endHeldReturn(_ sessionID: Int64, as end: HeldReturnEnd) {
        guard let id = heldReturns.removeValue(forKey: sessionID) else { return }
        ownerReturnsInHold.remove(sessionID)
        unseenHolds.remove(sessionID)
        onHeldReturnEnded?(id, end)
    }

    /// The session's run ended, or the pane let it go, with the Return held.
    /// A Return of the owner's own since the hold began may have sent the line,
    /// so that end is unknown even when seen. `seenToEnd`: this is the run's
    /// exit; without it the host may still run it and press the Return.
    func endHeldReturnWithItsRun(_ sessionID: Int64, seenToEnd: Bool) {
        let ownerReturned = ownerReturnsInHold.contains(sessionID)
        if ownerReturned, let id = heldReturns[sessionID] { ownLines[id]?.returnUnsure = true }
        endHeldReturn(sessionID, as: seenToEnd && !ownerReturned && !unseenHolds.contains(sessionID) ? .sessionEnded : .unknown)
    }

    /// A Return the host held when the pane saw its run end, and the bar that
    /// said it goes by itself (neither: the owner dismissed it).
    struct EndedHold: Equatable {
        let run: String
        let id: String
        let answerBar: Bool
        let pasteBar: Bool
        /// The owner had pressed Return himself during the hold.
        let ownerReturned: Bool
    }

    /// The pane sees run `run` end. The run may live on in the host (the pane
    /// lost it), which then still presses the Return: `restoreHeldReturn`.
    func rememberHeldReturn(_ sessionID: Int64, run: String?) {
        guard let run, let id = heldReturns[sessionID] else { return }
        endedHolds[sessionID] = EndedHold(
            run: run, id: id, answerBar: answerHints[sessionID] == .typed, pasteBar: pasteHints.contains(sessionID),
            ownerReturned: ownerReturnsInHold.contains(sessionID)
        )
    }

    /// The pane took over a live run: the hold of that same run is back, with
    /// its bar; any other run holds nothing. Known limit, as `endHeldReturn`'s:
    /// an end the host told meanwhile is not told again.
    func restoreHeldReturn(_ sessionID: Int64, info: SessionHostSessionInfo) {
        guard let hold = endedHolds.removeValue(forKey: sessionID), hold.run == info.run, !info.exited else { return }
        heldReturns[sessionID] = hold.id
        unseenHolds.insert(sessionID)
        if hold.ownerReturned { ownerReturnsInHold.insert(sessionID) }
        leaveDraftInexact(sessionID)
        if hold.answerBar { answerHints[sessionID] = .typed }
        if hold.pasteBar { pasteHints.insert(sessionID) }
    }

    /// Sends each live session's host whether a permission dialog is up
    /// (`inputAnswersDialog`), when it changed since the last hint: the
    /// host then counts no dialog key as a draft and withholds a Return
    /// over one (Go `PromptHint`). Called on every read of the states.
    func syncPromptHints() {
        for id in liveIDs {
            guard let process = processes[id] else { continue }
            let dialog = inputAnswersDialog(id) // not `dialogMayBeUp`: the host judges the owner's keys by it
            guard sentPromptHints[id] != dialog else { continue }
            // Recorded only once sent: a hint the run could not take yet
            // (not bound) goes on the next read.
            if process.sendPromptHint(dialog: dialog) { sentPromptHints[id] = dialog }
        }
    }

    /// Whether the session's prompt holds text not submitted right now, as
    /// the app sees it: the owner's draft, a line the host left typed, or a
    /// line still going to it. The phone's lines are held then (PROJ-16);
    /// the host holds them too (`holdIfPromptText`).
    func promptHoldsText(_ sessionID: Int64) -> Bool {
        if drafts[sessionID]?.holdsText == true || delivering[sessionID] != nil { return true }
        guard let run = runs[sessionID] else { return false }
        return pendingReturns.contains(run)
    }

    /// Why no Return of the app's own was asked for (board #396); the
    /// caller's `canSubmit` logs its own reasons.
    func logWithheld(_ sessionID: Int64, _ reason: String) {
        NSLog("TerminalCenter: session %lld: Return withheld — %@", sessionID, reason)
    }

    /// The owner closed the pane's bar: an own line whose paste hint it was
    /// never shows it again (its later reply or `left_typed` event).
    func dismissClipboardHint(sessionID: Int64) {
        if pasteHints.contains(sessionID) {
            for (id, own) in ownLines where own.sessionID == sessionID && own.hint == .shown {
                ownLines[id]?.hint = .dismissed
            }
        }
        clipboardHints.remove(sessionID)
        dropPasteHint(sessionID)
        answerHints[sessionID] = nil
    }

    private func dropPasteHint(_ sessionID: Int64, pasted: Bool = false) {
        clearPasteHint(sessionID, pasted: pasted)
        sharedPrompts.remove(sessionID)
    }

    /// The prompt holds nothing not submitted any more.
    func clearPromptDraft(_ sessionID: Int64) {
        drafts[sessionID] = nil
        sharedPrompts.remove(sessionID)
        ownLines = ownLines.filter { $0.value.sessionID != sessionID }
    }

    /// A line of the app's own may sit in the prompt: only a submit empties it.
    func leaveDraftInexact(_ sessionID: Int64) {
        drafts[sessionID, default: DraftModel()].markInexact()
    }

    /// One of the app's own v2 deliveries (`ownLines`): the owner's key count when it began
    /// and whether its `left_typed` event or its reply already put its line in the mirror.
    struct OwnLine: Equatable {
        let sessionID: Int64
        let keysAtStart: Int
        var applied = false
        /// The line's paste hint, from its reply or its `left_typed` event.
        var hint = PasteHint.notShown
        /// Where the session's event stream is with this line.
        var event = LineEvent.pending
        /// The host held the line's Return and gave it up.
        var returnGivenUp = false
        /// The owner had pressed Return himself during the hold: the line may have gone.
        var returnUnsure = false
        /// The pane lost the session's host while the line was under way.
        var linkDropped = false
    }

    /// A line the host named as left typed, and the owner's key count then.
    struct HeldLine: Equatable {
        let id: String
        let keys: Int
    }

    /// The event stream and one own line: its `left_typed` has not come
    /// (`pending`), came (`leftTyped`), or a paste cleared the hint after it
    /// (`pastedOver`: a later line's paste; the line's reply shows nothing),
    /// or came and the host then pressed the Return it held (`submitted`).
    enum LineEvent: Equatable {
        case pending
        case leftTyped
        case pastedOver
        case submitted
    }

    /// One own line's paste hint. `cleared` (a paste, the next delivery) is
    /// not `dismissed` (the owner closed the bar) nor `answered` (an answer's
    /// typed bar asks for the line's Return in its place, so its Dismiss or
    /// the owner's Return is the line's too): only these two keep the line's
    /// later reply or `left_typed` event from showing it.
    enum PasteHint: Equatable {
        case notShown
        case shown
        case cleared
        case dismissed
        case answered

        var isFinal: Bool { self == .dismissed || self == .answered }
    }

    /// The host left a line typed, or may have (`DraftModel.hostLeftTyped`), from its
    /// `left_typed` event or, for the app's own line (`id` in `ownLines`), its reply: the first
    /// of the two applies it, the second nothing, in either order. `endsInBackslash`: the line's
    /// own (nil, a host before the flag: unknown). An owner's key since the app's own line
    /// began may have landed after the paste, and the mirror read it without the line before
    /// the cursor: the `\` is then unknown too. Another client's line always leaves it unknown:
    /// the Mac cannot order the owner's keys against a paste it did not ask for (a key the host
    /// read after that paste may reach the mirror before the `pasted` event does). Unknown reads
    /// as a `\` (a Return holds). Known limit: a key the Mac fed just before its own line's
    /// request but the host read after the paste counts as before it.
    func lineLeftTyped(_ sessionID: Int64, id: String?, endsInBackslash: Bool?) { // swiftlint:disable:this discouraged_optional_boolean
        if let id, heldLines[sessionID]?.id != id, ownLines[id]?.applied != true {
            heldLines[sessionID] = HeldLine(id: id, keys: ownLines[id]?.keysAtStart ?? ownerKeys[sessionID, default: 0])
        }
        var fresh = false
        if let id, var own = ownLines[id] {
            guard !own.applied else {
                ownLines[id] = nil
                return
            }
            own.applied = true
            ownLines[id] = own
            fresh = own.keysAtStart == ownerKeys[sessionID, default: 0]
        }
        drafts[sessionID, default: DraftModel()].hostLeftTyped(endingInBackslash: !fresh || (endsInBackslash ?? true))
    }

    /// An ask's answer line is waiting in or for a running session: its pane
    /// shows `hint` in place of the clipboard one. Never types anything.
    /// A typed answer's bar asks for the Return of the line its reply left
    /// typed, whose `left_typed` event has not come yet: that event then shows
    /// no paste hint of its own, after the bar's Dismiss or the owner's
    /// Return (`PasteHint.answered`).
    func showAnswerHint(_ hint: AnswerHint, sessionID: Int64) {
        guard states[sessionID] == .running else { return }
        clipboardHints.remove(sessionID)
        clearPasteHint(sessionID, pasted: false)
        if hint == .typed {
            for (id, own) in ownLines where own.sessionID == sessionID && own.applied && own.event == .pending
                && !own.hint.isFinal {
                ownLines[id]?.hint = .answered
            }
        }
        answerHints[sessionID] = hint
    }

    /// The owner's keys, through the draft model (twin of Go `promptState.ownerInput`;
    /// dialog input changes nothing). A submit in a line's pause sent that line;
    /// any other key but Shift+Tab there reaches the pasted line: inexact. A copied
    /// answer's hint turns into "press Return" (the paste was the first step); a
    /// typed one has done its job; a held one waits for its delivery. With the
    /// events lost every key reads as a dialog's until the run ends, so there
    /// the owner's Return, which a typed line's bar asks for, ends that bar.
    func ownerInput(_ sessionID: Int64, _ bytes: [UInt8]) {
        // Taken out of `drafts` and compared by its length only, so the run's
        // buffer has one owner and a key appends to it in place, never copies it.
        var draft = drafts.removeValue(forKey: sessionID) ?? DraftModel()
        let before = (draft.count, draft.exact, hasText: draft.holdsText)
        let inPause = runs[sessionID].map { pendingReturns.contains($0) && !ownerReturnsInPause.contains($0) } ?? false // line unsent
        // Not `dialogMayBeUp`: with no dialog drawn yet the keys go into the prompt.
        let key = draft.feed(bytes, profile: inputProfile(sessionID), dialog: inputAnswersDialog(sessionID))
        switch key {
        case .ignored:
            endTypedBarOfLostEvents(sessionID, bytes)
        case .submit:
            sharedPrompts.remove(sessionID)
            // Typed without a link to the host too: the call was open when the link dropped, so nobody knows.
            if heldReturns[sessionID] != nil { ownerReturnsInHold.insert(sessionID) }
            if let run = runs[sessionID] {
                // An empty Return can confirm a startup prompt before the first message.
                if before.hasText { setWorkchatStartupTerminal(false, sessionID: sessionID, run: run) }
                if inPause { ownerReturnsInPause.insert(run) }
            }
        case .edit where inPause:
            draft.markInexact()
        case .edit, .neutral:
            break
        }
        drafts[sessionID] = draft == DraftModel() ? nil : draft
        guard key != .ignored else { return }
        ownerKeys[sessionID, default: 0] += 1
        if (draft.count, draft.exact, draft.holdsText) != before { onDraftChanged?(sessionID) }
        switch answerHints[sessionID] {
        case nil, .held?, .stillHeld?, .heldEventsLost?, .queued?: break
        case .copied?: answerHints[sessionID] = .typed
        // The host tells whether this key made it give a held Return up.
        case .typed?: if heldReturns[sessionID] == nil { answerHints[sessionID] = nil }
        }
    }

    /// `ownerInput` with the events lost: the owner's Return ends a typed line's bar.
    private func endTypedBarOfLostEvents(_ sessionID: Int64, _ bytes: [UInt8]) {
        guard answerHints[sessionID] == .typed, eventsLost(sessionID) else { return }
        var keys = DraftModel()
        if keys.feed(bytes, profile: inputProfile(sessionID), dialog: false) == .submit { answerHints[sessionID] = nil }
    }
}

extension TerminalCenter {
    /// The session's terminal prompt line as its screen shows it now (the
    /// cursor's row, the prompt box's borders dropped), for the Workchat's
    /// held line (spec 2026-11-24-workchat-polish §6.3). Display only: the
    /// prompt state is the draft model's. nil without a terminal or a line, or
    /// while the owner has scrolled the terminal back.
    func promptPreview(sessionID: Int64) -> String? {
        guard let view = processes[sessionID]?.view as? PalettedTerminalView,
              let row = view.cursorRowText() else { return nil }
        return Self.promptPreview(row: row)
    }

    /// `row` without the prompt box's borders and the spaces around them.
    nonisolated static func promptPreview(row: String) -> String? {
        let border = CharacterSet(charactersIn: "│┃╭╮╰╯─━").union(.whitespaces)
        let text = row.trimmingCharacters(in: border)
        return text.isEmpty ? nil : text
    }
}

extension PalettedTerminalView {
    /// The text of the cursor's screen row; nil while the view is scrolled back
    /// (the snapshot holds the rows shown, the cursor's row is the live screen's).
    func cursorRowText() -> String? {
        guard !canScroll || scrollPosition >= 1 else { return nil }
        let screen = terminalStateSnapshot()
        return screen.visibleRows.first { $0.row == screen.cursor.row }?.text
    }
}
