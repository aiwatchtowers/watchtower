import Foundation
import WatchtowerCore

/// App-wide FIFO queue for a target's brainstorm chat run (spec §9.6; quiet
/// start, part 3). Brainstorm — in the New Target sheet (`TargetCreationModel`,
/// after the row is created) or on a target's page (`TargetPageBrainstorm`) —
/// hands the text here. The center asks for the target's brainstorm chat when
/// the job starts, not on the press, sends the text through the
/// VM's normal send path (so persistence, streaming, and execute-mode
/// auto-apply all ride), and holds the VM while the run streams, so the run
/// survives the composer sheet being dismissed and any navigation away (the
/// "started → navigated away → came back" contract shared with
/// `TargetExtractCenter`).
/// Two VMs never race one conversation because the VM this center holds is the
/// same one the detail view gets: both go through `TargetAssistantCenter`'s
/// per-target container (wired in `AppState.makeChatVM`), so a brief started
/// from the composer keeps streaming into the very chat the owner opens.
///
/// Briefs run one at a time, oldest first (`MeetingRecorderCenter`'s
/// `jobs`/`activeJobID` precedent, owner decision 16): a second Brainstorm
/// **queues behind** the first instead of superseding it, so an owner
/// instruction is never silently truncated mid-stream. A failed brief stays in
/// the queue, visible on its own target's banner until that target's failure
/// is dismissed, and never blocks the jobs behind it. The queue is uncapped —
/// each entry costs one owner keystroke to create, the same reasoning the
/// recorder queue uses. Known edge: `TargetAssistantCenter` keeps only a few
/// containers (LRU), so with more queued briefs than that, a queued target's
/// idle container can be evicted before its turn and the brief then streams
/// into a freshly built VM rather than the one a still-open chat is showing.
/// Queued brief text lives in memory only; quitting or crashing the app drops
/// queued briefs — accepted by the owner (2026-09-24).
@MainActor
@Observable
final class TargetBriefCenter {
    enum Phase: Equatable {
        case idle
        case queued(targetID: Int)
        case briefing(targetID: Int)
        case failed(targetID: Int, message: String)
    }

    /// One brief: waiting for the queue, streaming, or failed.
    struct BriefJob: Identifiable {
        enum Phase: Equatable {
            case queued
            case briefing
            case failed(String)

            var isFailed: Bool {
                if case .failed = self { return true }
                return false
            }
        }

        /// What the drain sends when this job reaches the front.
        struct Request {
            let target: Target
            let text: String
            /// Opens the chat's brainstorm before the text goes out.
            let brainstorm: Bool
        }

        let id = UUID()
        /// Carried by the job (not the center) so every phase, banner and VM
        /// hold stays attached to the target the brief was started for, even
        /// when a later brief is already streaming.
        let targetID: Int
        let request: Request
        /// The VM driving this job — built when the job STARTS, not when it is
        /// enqueued (so a DB that opens in between still works), and held until
        /// the run finishes so the stream survives view teardown.
        var vm: TargetChatViewModel?
        var phase: Phase = .queued
    }

    /// The queue, oldest first. Read-only for the UI.
    private(set) var briefs: [BriefJob] = []
    /// The job the drain is currently streaming; nil when the queue is parked.
    private(set) var activeBriefID: BriefJob.ID?

    /// The running job, from its VM's resolution to its completion. Internal
    /// (not private) so tests can await it (the `TargetExtractCenter.task`
    /// precedent).
    var task: Task<Void, Never>?

    /// The watcher's pause between two looks at the brief's turn. A seam: tests
    /// pass a turn (`Task.yield`) so nothing in them waits on a clock.
    @ObservationIgnored var watchPause: () async -> Void = { try? await Task.sleep(nanoseconds: 50_000_000) }

    /// Factory for the target chat VM — wired by AppState once the DB pool
    /// opens (centers are constructed before the DB). nil (no DB yet) fails
    /// the brief cleanly; the target row itself already exists (mechanical
    /// create, TGT-BRIEF-02). Async: the brainstorm's chat tab may have to be
    /// written first, awaiting the writer (board #670). A nil result fails
    /// the brief the same way; a thrown error fails it with its own reason
    /// (the tab could not be created).
    var makeChatVM: ((Target) async throws -> TargetChatViewModel?)?

    /// D14: the chat in which this same brainstorm text got no word of a
    /// reply, when the target's active chat is that one; nil otherwise.
    /// Asked first when a job starts: Brainstorm pressed again retries
    /// there, with no new tab and no second copy of the message. Not wired
    /// (tests of the queue alone): every brief is sent through `makeChatVM`.
    var retryChat: ((Target, String) async -> TargetChatViewModel?)?

    /// Gives a chat whose brainstorm mark was just written its name (C13),
    /// queued at once: the send follows in the same step, so nothing the
    /// owner does falls between. The task ends when the name is written.
    var nameChat: ((Target, TargetChatViewModel) -> Task<Void, Never>?)?

    /// Wires the chat choice to the target's chat container (`AppState`
    /// hands it out through `TargetAssistantCenter`, so the page later
    /// resolves the SAME container and tab VM — never two VMs on one
    /// conversation). `container` answers nil while there is no database.
    func wire(container: @escaping @MainActor (Target) -> TargetAssistantViewModel?) {
        makeChatVM = { target in
            guard let container = container(target) else { return nil }
            // The brainstorm's chat, chosen now that the job starts (D12):
            // the empty active chat, or a new tab beside a conversation.
            guard let chat = await container.brainstormChat() else {
                throw TargetBrainstormChatError(reason: container.errorMessage)
            }
            return chat
        }
        nameChat = { target, chat in container(target)?.nameBrainstorm(chat) }
        retryChat = { target, text in
            await container(target)?.brainstormRetryChat(for: text)
        }
    }

    /// A brief that went back into a chat's box (`returnBrief`): the copy is
    /// taken out again when the target's next brief is due, so the text goes
    /// out once and never also waits in a box. The record lasts only while
    /// the box holds the copy as a block of its own: once the owner sends or
    /// changes it, the words are theirs and no later draft is cut for them.
    private struct ReturnedCopy {
        let id = UUID()
        weak var chat: TargetChatViewModel?
        let text: String
    }

    /// By target: at most one copy waits per target, since the next brief
    /// takes the earlier one out before anything else.
    @ObservationIgnored private var returnedCopies: [Int: ReturnedCopy] = [:]

    /// Whether the target row still exists — wired by AppState next to
    /// `makeChatVM`. Asked when a queued brief falls due, so a target deleted
    /// while its brief waited never gets a conversation or a model call. nil
    /// (not wired) counts as "exists".
    var targetExists: ((Int) -> Bool)?

    /// Legacy single-slot projection: the running job, else the newest
    /// failure, else the head of the queue (the `MeetingRecorderCenter.phase`
    /// precedent). Every view site asks `phase(for:)` instead, since with a
    /// queue this scalar may well be describing a different target's job; it
    /// stays as the center's at-a-glance state and is what the suite asserts
    /// the whole queue's shape on.
    var phase: Phase {
        if let running = briefs.first(where: { $0.id == activeBriefID }) {
            return projected(running)
        }
        if let failed = briefs.last(where: { $0.phase.isFailed }) {
            return projected(failed)
        }
        if let head = briefs.first {
            return .queued(targetID: head.targetID)
        }
        return .idle
    }

    /// What this center is doing for ONE target: streaming beats a failure
    /// beats merely waiting. `.idle` means this target has nothing in the
    /// queue — another target's brief may well be streaming.
    func phase(for targetID: Int) -> Phase {
        let mine = briefs.filter { $0.targetID == targetID }
        if let running = mine.first(where: { $0.phase == .briefing }) {
            return projected(running)
        }
        if let failed = mine.last(where: { $0.phase.isFailed }) {
            return projected(failed)
        }
        if mine.contains(where: { $0.phase == .queued }) {
            return .queued(targetID: targetID)
        }
        return .idle
    }

    /// True while a brief for this target is queued or streaming — what the
    /// Assistant tab's working indicator shows, since from the owner's side a
    /// brief waiting its turn is still "being worked on".
    func isWorking(_ targetID: Int) -> Bool {
        switch phase(for: targetID) {
        case .queued, .briefing: return true
        case .idle, .failed: return false
        }
    }

    private func projected(_ job: BriefJob) -> Phase {
        switch job.phase {
        case .queued: return .queued(targetID: job.targetID)
        case .briefing: return .briefing(targetID: job.targetID)
        case let .failed(message): return .failed(targetID: job.targetID, message: message)
        }
    }

    /// Enqueue a brief run. A brief already streaming — for this target or any
    /// other — keeps streaming: nothing is cancelled here, and this job starts
    /// when the queue reaches it. Another target's `.failed` banner is left
    /// standing too; this target's own goes, since this is the owner asking
    /// again. `brainstorm`: the text goes out only into a chat whose
    /// brainstorm mark was written first.
    func startBrief(target: Target, text: String, brainstorm: Bool = false) {
        // Asking again answers this target's own earlier failure.
        dismissFailure(targetID: target.id)
        briefs.append(BriefJob(targetID: target.id,
                               request: BriefJob.Request(target: target, text: text, brainstorm: brainstorm)))
        drain()
    }

    /// Start the next queued brief, if the slot is free. The job turns
    /// `.briefing` at once, so a caller that enqueues into an idle queue
    /// observes it on the very next line; its VM is adoptable once
    /// `makeChatVM` returned it (a first chat tab may still be being written).
    private func drain() {
        guard activeBriefID == nil, let next = nextQueuedBrief() else { return }
        guard targetExists?(next.request.target.id) ?? true else {
            // Deleted while it waited: there is no screen left to show a
            // banner on, so the job just goes.
            briefs.removeAll { $0.id == next.id }
            drain()
            return
        }
        setPhase(.briefing, for: next.id)
        activeBriefID = next.id
        guard let makeChatVM else {
            failToStart(next.id, message: "Database not available")
            return
        }
        let retryChat = retryChat
        task = Task { [weak self] in
            do {
                if let unanswered = await retryChat?(next.request.target, next.request.text) {
                    await self?.rerun(next, on: unanswered)
                    return
                }
                let chatVM = next.request.brainstorm
                    ? try await Self.openedChat(for: next.request.target, makeChatVM)
                    : try await makeChatVM(next.request.target)
                await self?.run(next, chatVM: chatVM)
            } catch {
                self?.failToStart(next.id, message: error.localizedDescription)
            }
        }
    }

    /// The brainstorm's chat with its mark written. A chat the owner used
    /// meanwhile is left as it is and the choice is made once more. Until the
    /// mark is there nothing is sent and no box is touched, so a brainstorm's
    /// text never lies in the box of an ordinary chat.
    private static func openedChat(
        for target: Target, _ makeChatVM: (Target) async throws -> TargetChatViewModel?
    ) async throws -> TargetChatViewModel? {
        for _ in 0..<2 {
            guard let chat = try await makeChatVM(target) else { return nil }
            switch await chat.openBrainstorm() {
            case .opened: return chat
            case .taken: continue
            case .failed(let reason): throw TargetBrainstormChatError(reason: reason.hasSuffix(".") ? reason : reason + ".")
            }
        }
        throw TargetBrainstormChatError(reason: "The chat was busy when this brief was due.")
    }

    /// The started job once its VM is known: sent, watched to its end, then
    /// the queue drains on.
    private func run(_ next: BriefJob, chatVM: TargetChatViewModel?) async {
        guard let chatVM else {
            failToStart(next.id, message: "Database not available")
            return
        }
        // A queued target's chat is live on screen (the views land the owner
        // there), so by the time the brief is due the owner may have started
        // their own turn in it. A brief never queues behind a turn, so a busy
        // chat fails it visibly.
        takeOutReturnedCopy(of: next.request.target.id)
        guard !chatVM.isStreaming else {
            failUnsent(next, on: chatVM, message: "The chat was busy when this brief was due")
            return
        }
        setVM(chatVM, for: next.id)
        let naming = next.request.brainstorm ? nameChat?(next.request.target, chatVM) : nil
        guard let turn = send(next.request.text, on: chatVM) else {
            await naming?.value
            failUnsent(next, on: chatVM, message: chatVM.errorMessage)
            return
        }
        // The turn's rows are written off the main thread (board #670).
        await chatVM.engine.started()
        if case .notStarted(let message) = turn.end {
            // Before the name's write: meanwhile the field is the owner's again.
            takeBack(next, from: chatVM)
            await naming?.value
            failUnsent(next, on: chatVM, message: message)
            return
        }
        await naming?.value
        await watch(next, turn: turn, chatVM: chatVM)
    }

    /// D14: the job's text is already the one message of `chatVM` and got no
    /// reply. Its Retry runs instead of a send, and the run is followed like
    /// a sent one. A retry that does not start fails visibly; nothing goes
    /// into the box, since the message is in the chat.
    private func rerun(_ next: BriefJob, on chatVM: TargetChatViewModel) async {
        takeOutReturnedCopy(of: next.request.target.id)
        setVM(chatVM, for: next.id)
        guard let turn = await chatVM.retryBrainstorm() else {
            failToStart(next.id, message: Self.notRetried)
            return
        }
        await watch(next, turn: turn, chatVM: chatVM, isRetry: true)
    }

    private static let notRetried = "The brainstorm could not be retried. Press Brainstorm again."

    /// Send the brief through the VM's input field and return its turn, nil
    /// when the send was refused (which must not pass for a finished brief).
    private func send(_ text: String, on chatVM: TargetChatViewModel) -> TargetChatViewModel.BriefTurn? {
        // The live VM may carry an error from an earlier OWNER turn; the brief's
        // own end is read with `errorMessage`, so start it clean.
        chatVM.errorMessage = nil
        // An unsent owner draft sitting in the input is set aside and put
        // back once the send has consumed the brief.
        let draft = chatVM.inputText
        chatVM.inputText = text
        let sent = chatVM.sendBrief()
        chatVM.inputText = draft
        return sent
    }

    /// `field` without the brief the engine put back at its start (a failed
    /// send's text goes back ahead of the field's text, `"<brief>\n<rest>"`).
    static func withoutReturnedBrief(_ field: String, brief: String) -> String {
        let sent = brief.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !sent.isEmpty else { return field }
        if field == sent { return "" }
        guard field.hasPrefix(sent + "\n") else { return field }
        return String(field.dropFirst(sent.count + 1))
    }

    private static let backInTheBox = " — the brief is back in the message box; send it from there."

    /// A brief that never went out lands in the chat's composer, after any
    /// owner draft, so re-asking is one press instead of a retype. False for
    /// a blank brief (nothing to give back).
    private func returnBrief(_ job: BriefJob, to chatVM: TargetChatViewModel) -> Bool {
        let text = job.request.text
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return false }
        let draft = chatVM.inputText.trimmingCharacters(in: .whitespacesAndNewlines)
        chatVM.inputText = draft.isEmpty ? text : "\(chatVM.inputText)\n\n\(text)"
        let copy = ReturnedCopy(chat: chatVM, text: text)
        returnedCopies[job.request.target.id] = copy
        watchReturnedCopy(copy.id, of: job.request.target.id)
        return true
    }

    /// Follows the box that holds a returned copy: the record goes as soon
    /// as the copy no longer stands there as a block of its own.
    private func watchReturnedCopy(_ id: UUID, of targetID: Int) {
        guard let copy = returnedCopies[targetID], copy.id == id, let chat = copy.chat else { return }
        withObservationTracking {
            _ = chat.inputText
        } onChange: { [weak self] in
            // Called before the change lands: look once it has.
            Task { @MainActor in self?.recheckReturnedCopy(id, of: targetID) }
        }
    }

    private func recheckReturnedCopy(_ id: UUID, of targetID: Int) {
        guard let copy = returnedCopies[targetID], copy.id == id else { return }
        guard let chat = copy.chat, Self.blockRange(of: copy.text, in: chat.inputText) != nil else {
            returnedCopies[targetID] = nil
            return
        }
        watchReturnedCopy(id, of: targetID)
    }

    /// Before a brief of `targetID` goes on: the copy an earlier one left in
    /// a box of that target's chats goes, the owner's own words there stay.
    private func takeOutReturnedCopy(of targetID: Int) {
        guard let copy = returnedCopies.removeValue(forKey: targetID), let chat = copy.chat else { return }
        chat.inputText = Self.withoutCopy(of: copy.text, in: chat.inputText)
    }

    /// `field` without `copy` where it stands as a block of its own, the
    /// words around it joined by a blank line. The owner's own sentence that
    /// merely holds the same words is never cut, and a copy they changed is
    /// theirs: the field stays.
    static func withoutCopy(of copy: String, in field: String) -> String {
        guard let range = blockRange(of: copy, in: field) else { return field }
        let before = field[..<range.lowerBound].trimmingCharacters(in: .whitespacesAndNewlines)
        let after = field[range.upperBound...].trimmingCharacters(in: .whitespacesAndNewlines)
        return [before, after].filter { !$0.isEmpty }.joined(separator: "\n\n")
    }

    /// Where `copy` stands in `field` as a whole block: nothing but white
    /// space between it and the line breaks (or the field's ends) around it.
    /// The last such place, since a returned brief is put at the end.
    static func blockRange(of copy: String, in field: String) -> Range<String.Index>? {
        let block = copy.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !block.isEmpty else { return nil }
        var limit = field.endIndex
        while let found = field.range(of: block, options: .backwards, range: field.startIndex..<limit) {
            let lineBefore = field[..<found.lowerBound].reversed().prefix { !$0.isNewline }
            let lineAfter = field[found.upperBound...].prefix { !$0.isNewline }
            if lineBefore.allSatisfy(\.isWhitespace), lineAfter.allSatisfy(\.isWhitespace) { return found }
            limit = field.index(before: found.upperBound)
        }
        return nil
    }

    /// Poll until the brief's own turn ends, which observes the whole run
    /// (stream + execute-mode auto-apply), then settle the job and drain. The
    /// owner's message that waited behind it may already run.
    /// `isRetry`: the message is in the chat, so a turn that never started puts nothing into the box.
    private func watch(
        _ job: BriefJob,
        turn: TargetChatViewModel.BriefTurn,
        chatVM: TargetChatViewModel,
        isRetry: Bool = false
    ) async {
        while turn.end == nil, chatVM.isStreaming, !Task.isCancelled {
            await watchPause()
        }
        // A cancelled watcher still settles its job and drains, so it can
        // never strand the queue — but it stops its stream first, or the
        // next brief would start while this one still runs unobserved.
        if Task.isCancelled, turn.end == nil {
            // One ending already is past stopping: a Stop would only send the
            // owner's waiting messages back to the field.
            if !chatVM.engine.isFinishing { chatVM.cancelStream() }
            // Its end is written off the main thread (board #670): the next
            // brief starts once this one has ended.
            await chatVM.engine.finished()
        }
        switch turn.end {
        case .notStarted(let message) where isRetry:
            failToStart(job.id, message: message ?? Self.notRetried)
        case .notStarted(let message):
            takeBack(job, from: chatVM)
            failUnsent(job, on: chatVM, message: message)
        case .over(let error):
            finish(job.id, error: error)
            drain()
        case nil:
            finish(job.id, error: nil)
            drain()
        }
    }

    /// The engine gave the brief back ahead of whatever the field holds now
    /// (the owner's waiting messages, the draft): `failUnsent` puts it after that.
    private func takeBack(_ job: BriefJob, from chatVM: TargetChatViewModel) {
        chatVM.inputText = Self.withoutReturnedBrief(chatVM.inputText, brief: job.request.text)
    }

    /// A brief that never went out: back in the composer, and failed on its
    /// target's banner.
    private func failUnsent(
        _ job: BriefJob,
        on chatVM: TargetChatViewModel,
        message: String?
    ) {
        let returned = returnBrief(job, to: chatVM)
        failToStart(job.id, message: (message ?? "The brief could not be sent")
            + (returned ? Self.backInTheBox : " — re-ask here."))
    }

    /// A job that could not start fails on its own target's banner and frees
    /// the slot for the rest of the queue.
    private func failToStart(_ jobID: BriefJob.ID, message: String) {
        activeBriefID = nil
        setVM(nil, for: jobID)
        setPhase(.failed(message), for: jobID)
        drain()
    }

    /// The oldest brief waiting to run.
    private func nextQueuedBrief() -> BriefJob? {
        briefs.first { $0.phase == .queued }
    }

    private func finish(_ jobID: BriefJob.ID, error: String?) {
        activeBriefID = nil
        // Release the VM: an adopted one stays alive with its view; a detail
        // view opened later rebuilds from the persisted conversation, exactly
        // as it does today.
        setVM(nil, for: jobID)
        if let message = error {
            // Not auto-cleared: the failure stays visible on THIS target's
            // banner until it is dismissed — a later brief for another target
            // never clears it.
            setPhase(.failed(message), for: jobID)
        } else {
            briefs.removeAll { $0.id == jobID }
        }
    }

    /// Explicit dismissal of this target's failure banner (its close button).
    /// The owner recovers by re-asking in the target's chat (spec §7) — there
    /// is no Retry affordance.
    func dismissFailure(targetID: Int) {
        briefs.removeAll { $0.targetID == targetID && $0.phase.isFailed }
    }

    /// Forget every waiting or failed brief for a target that is being
    /// deleted. A brief already streaming is left to finish on its own.
    func drop(targetID: Int) {
        returnedCopies[targetID] = nil
        briefs.removeAll { $0.targetID == targetID && $0.id != activeBriefID }
    }

    /// The VM this center is holding for `targetID` — nil for any other target,
    /// for a brief still waiting its turn, or once the run has finished and the
    /// slot has been released. Views reach the same VM through
    /// `TargetAssistantCenter`; this accessor exists so the hold itself (the
    /// thing that makes the run survive navigation) is observable from outside,
    /// and it is what the center's tests assert on.
    func adoptVM(for targetID: Int) -> TargetChatViewModel? {
        briefs.first { $0.targetID == targetID && $0.vm != nil }?.vm
    }

    private func setPhase(_ phase: BriefJob.Phase, for jobID: BriefJob.ID) {
        guard let index = briefs.firstIndex(where: { $0.id == jobID }) else { return }
        briefs[index].phase = phase
    }

    private func setVM(_ vm: TargetChatViewModel?, for jobID: BriefJob.ID) {
        guard let index = briefs.firstIndex(where: { $0.id == jobID }) else { return }
        briefs[index].vm = vm
    }
}

/// The brainstorm's chat could not be handed out: the tab could not be
/// created, or the target's chats could not be read. Nothing was sent.
struct TargetBrainstormChatError: LocalizedError {
    /// The container's own reason, when it gave one.
    let reason: String?

    var errorDescription: String? {
        (reason ?? "The brainstorm's chat could not be opened.") + " Press Brainstorm again."
    }
}
