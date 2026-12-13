import Foundation
import GRDB
import Observation
import WatchtowerKit
import WatchtowerSync

/// One open ask screen: which ask and question page it shows, and the
/// owner's edits, written straight into the ask's draft in `AskDraftStore`
/// (so they survive leaving the screen). Sends through `AskAnswerer`.
///
/// Superseded (spec §9, Review Focus 3): when the answer fails
/// `ask_not_open` and a newer round of the ask is open (`previous_ask_id`
/// chain), `followSuccessor` moves the screen to it and keeps the old
/// draft's free text in the new draft's note; labels and anchors do not
/// carry over.
@MainActor
@Observable
final class AskViewModel {
    private(set) var askID: Int64
    private(set) var page = 0
    /// Why the last Send could not be queued at all (not linked, a save
    /// error); cleared by the next Send.
    private(set) var sendError: String?
    /// Set once an answer went into the outbox: the screen closes back to
    /// where it was opened. A later refusal shows on the ask's card and on
    /// the form opened again.
    private(set) var answerQueued = false
    /// Set once the screen moved to a newer round.
    private(set) var carriedNotice: String?
    /// The ask's session chat when the phone already has its record (#1786):
    /// observed only, never requested from the Mac (FEED-05), so it is
    /// there only while a Workchat watch keeps it published.
    private(set) var chat: SessionChat?
    /// When the hub wrote that record (its own stamp): whether the chat
    /// covers the ask.
    private(set) var chatAsOf: Date?
    /// The session whose Workchat pushed this screen; its Open session link
    /// is hidden (Back goes there).
    let openedFromSessionID: Int64?

    @ObservationIgnored private let drafts: AskDraftStore
    @ObservationIgnored private let answerer: AskAnswerer
    @ObservationIgnored private let render: (String) -> PlainTextDocument
    /// The last rendered snapshot: typing rebuilds the form on every
    /// keystroke, and a 256 KB snapshot takes a tenth of a second to render.
    @ObservationIgnored private var rendered: (askID: Int64, markdown: String, document: PlainTextDocument)?
    @ObservationIgnored private var chatObservation: ResilientObservation?
    @ObservationIgnored private var chatSessionID: Int64?
    /// The rendered snapshot's lines (#1787), split once per rendered
    /// document (text and headings: a heading level change keeps the text).
    @ObservationIgnored private var split: (document: PlainTextDocument, paragraphs: [ReviewParagraph])?

    init(
        askID: Int64,
        drafts: AskDraftStore,
        answerer: AskAnswerer,
        openedFromSessionID: Int64? = nil,
        render: @escaping (String) -> PlainTextDocument = PlainTextRendering.render
    ) {
        self.askID = askID
        self.openedFromSessionID = openedFromSessionID
        self.drafts = drafts
        self.answerer = answerer
        self.render = render
    }

    var draft: AskDraft { drafts.draft(for: askID) }

    func form(snapshot: WorkbenchReplicaSnapshot, now: Date) -> AskFormModel? {
        AskFormModel(
            askID: askID,
            snapshot: snapshot,
            draft: draft,
            page: page,
            now: now,
            applied: answerer.applied[askID],
            isSending: answerer.isSending(askID),
            chat: chat,
            chatAsOf: chatAsOf,
            openedFromSessionID: openedFromSessionID,
            render: document,
            paragraphs: paragraphs
        )
    }

    /// The rendered snapshot's lines, split once per rendered document.
    private func paragraphs(_ document: PlainTextDocument) -> [ReviewParagraph] {
        if let split, split.document == document { return split.paragraphs }
        let paragraphs = ReviewParagraph.split(document)
        split = (document, paragraphs)
        return paragraphs
    }

    // MARK: - The agent's message before the ask

    /// Observes `sessionID`'s main chat record, read-only. A screen coming
    /// back keeps the last chat until the new read lands (no flicker); a
    /// different session drops it.
    func observeChat(sessionID: Int64?, store: ReplicaStore) {
        chatObservation?.cancel()
        chatObservation = nil
        if sessionID != chatSessionID {
            chat = nil
            chatAsOf = nil
            chatSessionID = sessionID
        }
        guard let sessionID else { return }
        let recordName = SessionChat.recordName(sessionID: sessionID, agentID: nil)
        let cache = ReplicaDecodeCache()
        chatObservation = ResilientObservation(
            name: "ask chat context",
            reader: store.reader,
            observation: {
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion]) { db in
                    ChatRead(
                        chat: try SessionChatViewModel.read(recordName: recordName, from: db, store: store, cache: cache),
                        asOf: try store.modifiedAt(forRecordName: recordName, from: db)
                    )
                }
                .removeDuplicates()
            },
            onChange: { [weak self] value in
                guard self?.chatSessionID == sessionID else { return }
                self?.chat = value.chat
                self?.chatAsOf = value.chat == nil ? nil : value.asOf
            }
        )
    }

    /// One read of the chat record and its stamp.
    private struct ChatRead: Equatable, Sendable {
        let chat: SessionChat?
        let asOf: Date?
    }

    func stopObservingChat() {
        chatObservation?.cancel()
        chatObservation = nil
    }

    /// The snapshot as plain text, rendered once per ask and snapshot.
    private func document(_ markdown: String) -> PlainTextDocument {
        if let rendered, rendered.askID == askID, rendered.markdown == markdown { return rendered.document }
        let document = render(markdown)
        rendered = (askID, markdown, document)
        return document
    }

    // MARK: - Questions

    /// A tap on an option: a single-select question takes it (or drops it
    /// when picked), a multi-select one toggles it.
    func pick(_ label: String, in question: AskFormModel.QuestionPage) {
        drafts.update(askID) { draft in
            var pick = draft.picks[question.questionID] ?? AskQuestionPick()
            if pick.labels.contains(label) {
                pick.labels.removeAll { $0 == label }
            } else {
                pick.labels = question.multi ? pick.labels + [label] : [label]
            }
            draft.picks[question.questionID] = pick
        }
    }

    func setOther(_ text: String, for questionID: String) {
        drafts.update(askID) { $0.picks[questionID, default: AskQuestionPick()].other = text }
    }

    func next(of count: Int) {
        page = min(page + 1, max(count - 1, 0))
    }

    func previous() {
        page = max(page - 1, 0)
    }

    // MARK: - Checks, review, note

    func setCheck(_ state: OwnerAskAnswer.CheckState?, for itemID: String) {
        drafts.update(askID) { $0.checks[itemID] = state }
    }

    /// One tap marks a step; tapping its marked state again clears it, as
    /// on the Mac (design pass A5).
    func toggleCheck(_ state: OwnerAskAnswer.CheckState, for itemID: String) {
        drafts.update(askID) { $0.checks[itemID] = $0.checks[itemID] == state ? nil : state }
    }

    func setCheckNote(_ note: String, for itemID: String) {
        drafts.update(askID) { $0.checkNotes[itemID] = note }
    }

    func setNote(_ note: String) {
        drafts.update(askID) { $0.note = note }
    }

    /// A comment on `selection` of the shown snapshot (UTF-16 units); nil
    /// for an empty selection.
    @discardableResult
    func addComment(on selection: NSRange, in document: PlainTextDocument, body: String) -> UUID? {
        guard let anchor = CommentAnchorBuilder.anchor(selection: selection, in: document) else { return nil }
        let comment = AskCommentDraft(anchor: anchor, body: body, location: selection.location)
        drafts.update(askID) { $0.comments.append(comment) }
        return comment.id
    }

    func setCommentBody(_ body: String, for id: UUID) {
        drafts.update(askID) { draft in
            guard let index = draft.comments.firstIndex(where: { $0.id == id }) else { return }
            draft.comments[index].body = body
        }
    }

    func removeComment(_ id: UUID) {
        drafts.update(askID) { $0.comments.removeAll { $0.id == id } }
    }

    // MARK: - Sending

    /// Sends the draft's answer.
    func send(_ ask: OwnerAsk) async {
        sendError = nil
        do {
            if try await answerer.send(ask) { answerQueued = true }
        } catch {
            sendError = BoardWriteText.sendError(error)
        }
    }

    /// Approve, Request changes or Send answer: writes the verdict into the
    /// draft (nil for Send answer on a verdict-optional review, clearing an
    /// earlier one) and sends.
    func review(_ verdict: OwnerAskAnswer.Verdict?, _ ask: OwnerAsk) async {
        drafts.update(askID) { $0.verdict = verdict }
        await send(ask)
    }

    /// Dismiss on a refused answer: the draft stays.
    func dismiss(rowID: String, snapshot: WorkbenchReplicaSnapshot) {
        guard let row = snapshot.pending.first(where: { $0.id == rowID }) else { return }
        do {
            try answerer.dismiss(row)
        } catch {
            sendError = error.localizedDescription
        }
    }

    /// After `ask_not_open`, moves to the newer open round when there is one
    /// and keeps the old draft's free text in its note. Returns whether it
    /// moved.
    @discardableResult
    func followSuccessor(snapshot: WorkbenchReplicaSnapshot, now: Date) -> Bool {
        guard let form = form(snapshot: snapshot, now: now),
              case let .notOpen(_, rowID, successor?) = form.status,
              let old = snapshot.asks.first(where: { $0.id == askID }) else { return false }
        carriedNotice = nil
        carry(from: old, rowID: rowID, to: successor, snapshot: snapshot)
        askID = successor
        page = 0
        return true
    }

    /// The form closes once its answer is queued, so an `ask_not_open`
    /// refusal of an older round lands with no form to follow it: opening
    /// the newer round takes the older rounds' refused drafts in, as
    /// `followSuccessor` would have. Not while this round's own answer is
    /// on its way.
    func adoptRefusedRounds(snapshot: WorkbenchReplicaSnapshot) {
        // An answer to this round already on its way was built without the text: keep the old draft and its row.
        guard !answerQueued, !answerer.isSending(askID) else { return }
        // A live overlay with no row: the echo removed the row, the answer is landing.
        switch snapshot.answerRow(askID)?.state {
        case .pending: return
        case nil where snapshot.answerOverlay(askID) != nil: return
        default: break
        }
        var seen: Set<Int64> = [askID]
        var previous = snapshot.asks.first { $0.id == askID }?.previousAskID
        while let id = previous, seen.insert(id).inserted, let old = snapshot.asks.first(where: { $0.id == id }) {
            if let row = snapshot.answerRow(id), row.state == .failed, row.reason == .askNotOpen,
               AskFormModel.successor(of: id, in: snapshot)?.id == askID {
                carry(from: old, rowID: row.id, to: askID, snapshot: snapshot)
            }
            previous = old.previousAskID
        }
    }

    /// Moves `old`'s free text into `successor`'s note, drops `old`'s draft
    /// and its refused row.
    private func carry(from old: OwnerAsk, rowID: String, to successor: Int64, snapshot: WorkbenchReplicaSnapshot) {
        let carried = drafts.draft(for: old.id).freeText(for: old)
        if !carried.isEmpty {
            drafts.update(successor) { draft in
                draft.note = draft.note.isEmpty ? carried : draft.note + "\n\n" + carried
            }
            carriedNotice = AskText.carriedNotice
        }
        drafts.discard(old.id)
        dismiss(rowID: rowID, snapshot: snapshot)
    }
}
