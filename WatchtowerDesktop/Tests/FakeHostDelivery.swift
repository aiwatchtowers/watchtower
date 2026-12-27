import Foundation
@testable import WatchtowerDesktop
import WatchtowerCore

/// A stand-in for a v2 session host's `Deliver` (Go
/// `internal/sessionhost/deliver.go`) behind a test's fake process. The
/// host's algorithm — the prompt state, the pause, the run check, the
/// owner's keys — is pinned by its own Go tests (`TestProj12_*` in
/// `internal/sessionhost/deliver_test.go`); this replays its visible shape,
/// so a Desktop test can see what the app asked (`lines`), how it answered
/// the re-check (`replies`) and what reached the "PTY" (`write`): the
/// paste, the pause, the re-check, then the Return only when the line asked
/// for one, the re-check is fresh, allows it and shows no dialog, and the
/// prompt held nothing before or during the pause. The owner's keys
/// (`ownerInput`) feed the host's draft model (`DraftModel`, the shared key
/// table of `draft_cases.json`): typed text holds a line, an erased one no
/// longer does; their Return during the pause sent the line. A pasted line
/// restarts the draft's run and sets its `\` (`appPasted`), as the host's
/// `promptState.pasted` does. A relaunch (`newRun`) during the pause is no
/// session.
@MainActor
final class FakeHostDelivery {
    private(set) var lines: [SessionDeliverLine] = []
    private(set) var replies: [DeliverCheckReply] = []
    /// The host's pause between the paste and the re-check.
    var pause: (_ settle: Duration?) async -> Void = { _ in }
    /// Whether the program enabled bracketed paste (2004).
    var bracketedPaste: () -> Bool = { true }
    /// The bytes the host writes to the PTY.
    var write: ([UInt8]) -> Void = { _ in }
    /// The host's delivery events to the attached pane.
    var event: (SessionHostDeliveryEvent) -> Void = { _ in }
    /// Holds each `left_typed` event back (`deferredEvents`) until the test
    /// sends it (`sendDeferredEvents`): the event and the requester's reply
    /// travel on different connections, so the reply may come first.
    var defersLeftTyped = false
    /// Holds each `pasted` event back the same way.
    var defersPasted = false
    /// Runs as a line is left typed, after its events went (or were held
    /// back), before its `.typed` reply: events sent here reach the app
    /// before the reply.
    var beforeTypedReply: (() -> Void)?
    private(set) var deferredEvents: [SessionHostDeliveryEvent] = []
    /// Whether a permission dialog is up (the host's PromptHint): the
    /// owner's keys then change nothing.
    var dialog: () -> Bool = { false }
    /// An answer to give without typing anything (`.interrupted`: the
    /// connection ended mid-delivery).
    var forced: DeliverOutcome?
    /// The host announced `native_line` (Go `native.go`): a line with
    /// `allowNative` goes through the session's own channel (`nativeSend`),
    /// nothing typed into the prompt.
    var nativeLine = false
    /// The native send's answer (the channel's confirmation, or none).
    var nativeSend: (SessionDeliverLine) async -> DeliverOutcome = { _ in .submitted }
    /// The channel is not usable (Go `channelFor`): a line with
    /// `allowNative` is pasted as any other.
    var nativeFallsBack = false
    /// A line of this fake sits in the prompt without its Return.
    var leftTyped = false
    /// The owner's draft, by the host's draft model.
    private(set) var draft = DraftModel()
    /// The session's agent profile (the draft model's key table).
    var profile: AgentInputProfile = .claude
    private var run = 0
    /// Lines in their pause; whether another line or the owner's text
    /// reached the prompt meanwhile (the host's `text_during_pause`); whether
    /// the owner's own Return sent the line.
    private var pausing = 0
    private var textDuringPause = false
    private var ownerReturnedInPause = false
    /// The line whose Return waits for the open tool calls to end (Go `holdReturn`).
    private(set) var heldReturn: SessionDeliverLine?
    /// The host says that it holds a Return (`return_held`); false: one before that.
    var tellsHeldReturn = true

    /// A new process run: an empty prompt.
    func newRun() {
        run += 1
        leftTyped = false
        heldReturn = nil
        draft = DraftModel()
    }

    /// The owner's keys, as the host reads them (`prompt.go`): a submitting
    /// Return empties the prompt (and, in a pause, sent the line); keys
    /// into a dialog (`dialog`) change nothing. Other keys feed the draft
    /// model only with `tracksDrafts`: a test's fake has no PromptHint, so
    /// without it a key into a permission prompt would read as a draft.
    func ownerInput(_ bytes: [UInt8]) {
        guard !bytes.isEmpty, !dialog() else { return }
        let key: DraftModel.Key = if tracksDrafts {
            draft.feed(bytes, profile: profile, dialog: false)
        } else {
            TerminalCenter.isSubmit(bytes, backslashBefore: false, profile: profile) ? .submit : .ignored
        }
        switch key {
        case .submit:
            leftTyped = false
            draft = DraftModel()
            if pausing > 0 { ownerReturnedInPause = true }
        case .edit:
            if pausing > 0 {
                textDuringPause = true
                // The key reached the line in its pause, unless the owner's Return sent it.
                if !ownerReturnedInPause { draft.markInexact() }
            }
        case .ignored, .neutral:
            break
        }
    }

    /// Whether the owner's non-submitting keys feed the draft model.
    var tracksDrafts = false

    /// Runs as each request reaches the host, before anything is typed (an
    /// owner's key landing meanwhile).
    var onRequest: (() -> Void)?

    func deliver(_ line: SessionDeliverLine, check: @escaping @MainActor () async -> DeliverCheckReply) async -> DeliverOutcome {
        lines.append(line)
        onRequest?()
        if let forced { return forced }
        if nativeLine, line.allowNative, !nativeFallsBack { return await nativeSend(line) }
        guard bracketedPaste() else { return .noPasteMode }
        // A line in its pause holds the prompt too (the host's pending Return).
        let besideText = leftTyped || draft.holdsText || pausing > 0
        if line.holdIfPromptText, besideText { return .held("prompt_has_text") }
        let started = run
        var endsInBackslash = false
        if case let .paste(bytes) = WorkbenchCommentPrompt.terminalPayload(
            line.text, bracketedPaste: true, keepingLineBreaks: line.keepLineBreaks,
            keepingFormatCharacters: line.keepFormat
        ) {
            write(bytes)
            endsInBackslash = DraftModel.pasteEndsInBackslash(bytes)
            draft.appPasted(endingInBackslash: endsInBackslash)
        }
        send(.pasted)
        // A Return after a `\` would be a line break: such a line stays typed.
        guard line.submitIf, !besideText, !endsInBackslash else {
            if pausing > 0 { textDuringPause = true }
            return leaveTyped(line, besideText: besideText, endsInBackslash: endsInBackslash)
        }
        pausing += 1
        textDuringPause = false
        ownerReturnedInPause = false
        await pause(line.settle)
        let reply = await check()
        pausing -= 1
        replies.append(reply)
        guard run == started else { return .noSession }
        if ownerReturnedInPause {
            // The owner's Return sent it, unless the re-check cannot vouch.
            guard reply.fresh, !reply.answersDialog, !reply.toolOpen else { return leaveTyped(line, besideText: false) }
            send(.submitted)
            return .submitted
        }
        if reply.fresh, reply.toolOpen, !reply.answersDialog, !textDuringPause { heldReturn = line }
        guard reply.fresh, reply.canSubmit, !reply.answersDialog, !textDuringPause else {
            return leaveTyped(line, besideText: textDuringPause)
        }
        write([0x0D])
        draft = DraftModel()
        send(.submitted)
        return .submitted
    }

    /// The last open tool call ended: the held Return goes, its event naming
    /// the line. The host's own gates (the owner typed meanwhile) are its Go
    /// tests' (`toolgate_test.go`).
    func releaseHeldReturn() {
        guard let line = heldReturn else { return }
        heldReturn = nil
        leftTyped = false
        draft = DraftModel()
        write([0x0D])
        event(SessionHostDeliveryEvent(row: 0, run: "", kind: .submitted, id: line.id))
    }

    /// The host gives the held Return up (Go `heldVerdict`: the owner typed,
    /// a dialog is up): the line stays typed, told by its id once more.
    func giveUpHeldReturn(besideText: Bool = false) {
        guard let line = heldReturn else { return }
        heldReturn = nil
        event(SessionHostDeliveryEvent(
            row: 0, run: "", kind: .leftTyped, besideText: besideText, id: line.id, endsInBackslash: false
        ))
    }

    /// A fake process's `onOwnerInput`: the center's callback, with the
    /// owner's keys reaching this host first, as they reach the real one.
    /// nil while the center set none (a closed process reports no input).
    func ownerInputRelay(to center: (([UInt8]) -> Void)?) -> (([UInt8]) -> Void)? {
        center.map { forward in
            { [weak self] bytes in
                self?.ownerInput(bytes)
                forward(bytes)
            }
        }
    }

    /// Sends the `left_typed` events held back (`defersLeftTyped`), in order.
    func sendDeferredEvents() {
        let held = deferredEvents
        deferredEvents = []
        held.forEach(event)
    }

    /// Sends the first held-back event of `kind`.
    func sendDeferredEvent(_ kind: SessionHostDeliveryEvent.Kind) {
        guard let index = deferredEvents.firstIndex(where: { $0.kind == kind }) else { return }
        event(deferredEvents.remove(at: index))
    }

    /// Leaves `line` typed: its `left_typed` names the request and says
    /// whether the line ends in `\` (a line with a pause never does).
    private func leaveTyped(_ line: SessionDeliverLine, besideText: Bool, endsInBackslash: Bool = false) -> DeliverOutcome {
        leftTyped = true
        draft.markInexact()
        let held = tellsHeldReturn && heldReturn?.id == line.id
        let typedEvent = SessionHostDeliveryEvent(
            row: 0, run: "", kind: .leftTyped, besideText: besideText, id: line.id, endsInBackslash: endsInBackslash,
            returnHeld: held
        )
        if defersLeftTyped { deferredEvents.append(typedEvent) } else { event(typedEvent) }
        beforeTypedReply?()
        return held ? .returnHeld : .typed
    }

    private func send(_ kind: SessionHostDeliveryEvent.Kind) {
        let sent = SessionHostDeliveryEvent(row: 0, run: "", kind: kind)
        if kind == .pasted, defersPasted { deferredEvents.append(sent) } else { event(sent) }
    }
}
