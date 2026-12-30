import ChatUI
import ChatWire
import Foundation
import Observation
import os
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync

/// One conversation's unsent message (iPhone chat spec §6.2): the typed text, the quote batch, the files, the
/// message being edited, the last refusal's reason, and, for a new chat, the model and project picked.
struct ChatDraft: Equatable {
    var text = ""
    var quotes: [ChatQuoteDraft] = []
    var attachments: [ComposerAttachment] = []
    /// The owner message an Edit replaces (`chat_turn mode edit`).
    var editing: Int64?
    /// The Watchman chat's unsent follow-up an edit set aside (`text` then holds the edit): Cancel Edit brings it back,
    /// and so does the edit's start. Kept apart, never merged into the edit (#3014).
    var beforeEdit: ChatDraftAside?
    /// The open Watchman session whose field took this kept edit (`InboxTuneSession.id`). That session never takes it
    /// again once it let it go (an edit of another message, then Cancel Edit or its start); a new kept edit (a refusal,
    /// a relaunch's restore) has none, so an open field takes it.
    var editOwner: UUID?
    /// The messages whose kept edit ended by its own target (applied, or Cancel Edit: `settleEdit`). A field that took
    /// one of them leaves Edit mode; a kept edit merely replaced by another message's (`makeRoomForEdit`) is not
    /// settled, and the field that holds it stays on it (#3014). A new kept edit of a message takes it out again.
    var settledEdits: Set<Int64> = []
    /// Why the last send came back (shown over the composer until the next send).
    var notice: String?
    /// A new chat's model; nil is Auto.
    var routing: ChatRouting?
    /// A new chat's project; nil is none.
    var projectID: Int64?
    /// The `client_key` of a send the engine may have taken, while the text and quotes are exactly that message (a
    /// queued send that came back unanswered after the screen went): the next composer sends it under that key.
    var clientKey: String?
    /// The plain follow-up's `ChatDraftAside.carried` (the Watchman chat): a message on its way that it holds beside
    /// words merged with it.
    var carried: ChatDraftAside.Carried?

    /// The Watchman chat's follow-up: the plain draft, or, while the draft keeps an edit, the text that edit set aside.
    /// Every writer of the follow-up goes through here, so a kept edit's words are never written over by it.
    /// Its key (`clientKey`, a queued message that came back unanswered) goes with it, and so does what it carries.
    /// Files: the plain follow-up's are the draft's own tray (`attachments`), so it reads none; the follow-up an edit
    /// set aside keeps its own (a refused follow-up's, a late return's) apart from the edit's tray, and a write of the
    /// plain follow-up puts them back ahead of the tray's.
    var followUp: ChatDraftAside {
        get {
            guard editing == nil else { return beforeEdit ?? ChatDraftAside() }
            return ChatDraftAside(text: text, quotes: quotes, clientKey: clientKey, carried: carried)
        }
        set {
            if editing == nil {
                text = newValue.text
                quotes = newValue.quotes
                clientKey = newValue.clientKey
                carried = newValue.carried
                // A pill is the follow-up's own by its id, or by its plaintext when a relaunch gave it a fresh id.
                attachments = newValue.attachments + attachments.filter { pill in
                    !newValue.attachments.contains { $0.id == pill.id || $0.file == pill.file }
                }
            } else {
                beforeEdit = newValue.isEmpty ? nil : newValue
            }
        }
    }

    /// Sets aside the follow-up a kept edit leaves (`beforeEdit`) just before `text` takes the edit. Two writers keep an
    /// edit here, `ChatDraftStore.restore(_:conversation:editApart:)` (a relaunch's refusal) and
    /// `InboxTuneSession.keepEdit` (a refusal after the sheet closed, or an edit closed with the sheet); both call this.
    /// The follow-up is the one the store holds now: an open field keeps it here while it edits, and a sheet opened
    /// meanwhile may have typed a newer one.
    mutating func setEditAside() {
        let current = followUp
        beforeEdit = current.isEmpty ? nil : current
    }

    /// The kept edit of `message` ends (applied, or cancelled): the draft holds its follow-up again. A kept edit of
    /// another message, or none, is left alone: an edit is settled by its target, never by its text.
    mutating func settleEdit(_ message: Int64) {
        guard editing == message else { return }
        let aside = followUp
        editing = nil
        beforeEdit = nil
        editOwner = nil
        notice = nil
        followUp = aside
        settledEdits.insert(message)
    }

    /// An edit of `message` is about to be kept. The draft keeps one edit: a kept edit of another message gives way,
    /// and its words and quotes go ahead of the follow-up, so nothing typed is dropped (CHAT-01). It is replaced, not
    /// settled: a field that holds it stays on it. Both writers of a kept edit call this (`setEditAside`'s two).
    mutating func makeRoomForEdit(_ message: Int64) {
        settledEdits.remove(message)
        guard let kept = editing, kept != message else { return }
        let words = ChatDraftAside(text: text, quotes: quotes)
        let aside = followUp
        editing = nil
        beforeEdit = nil
        editOwner = nil
        followUp = aside.after(words)
    }

    /// A plain Watchman send applied after its sheet closed: it leaves the follow-up (the plain draft, or the text a
    /// kept edit set aside), found by its key only (#3014): the follow-up that is exactly it goes whole; one that
    /// carries it beside words merged since (a replaced edit's, a late return's: `ChatDraftAside.carried`) loses that
    /// message's text only at its verified place (`ChatDraftAside.removing`), and its quotes. With neither (the owner
    /// typed after Send, or rewrote the carried message) nothing is cut: the sent text stays in the field, never a
    /// guessed match of the owner's words (CHAT-01). Quotes leave by their ids. A kept edit's words are never cut.
    mutating func settleFollowUp(quoteIDs: [UUID], clientKey: String) {
        var aside = followUp
        if aside.clientKey == clientKey {
            aside.text = ""
            aside.clientKey = nil
        } else if let carried = aside.carried, carried.key == clientKey {
            aside.text = ChatDraftAside.removing(carried, from: aside.text)
            aside.quotes.removeAll { carried.quoteIDs.contains($0.id) }
            aside.carried = nil
        }
        aside.quotes.removeAll { quoteIDs.contains($0.id) }
        followUp = aside
    }

    /// Puts `added` (text and quotes typed in a field that is gone from Edit mode) ahead of the follow-up, as the Mac's
    /// `endEdit` puts what was typed meanwhile ahead of the text set aside.
    mutating func putAhead(_ added: ChatDraftAside) {
        guard !added.isEmpty else { return }
        followUp = followUp.after(added)
    }
}

/// The text, quotes and files an edit set aside (`ChatDraft.beforeEdit`), with the key of a message the engine may
/// have taken while they are exactly that message (`ChatDraft.clientKey`).
struct ChatDraftAside: Equatable {
    var text = ""
    var quotes: [ChatQuoteDraft] = []
    /// The follow-up's own files while an edit is kept (`ChatDraft.followUp`): never the edit's tray.
    var attachments: [ComposerAttachment] = []
    var clientKey: String?
    /// A keyed message this aside still holds whole after a merge put other words beside it (`after`): its applied
    /// echo takes exactly it out (`ChatDraft.settleFollowUp`). Send never repeats its key: the aside is no longer
    /// that one message.
    var carried: Carried?

    struct Carried: Equatable {
        let key: String
        let text: String
        let quoteIDs: [UUID]
        /// Where it sits: the characters after it in the text that holds it. Every merge that puts words behind it
        /// moves it (`behind`), so its echo takes out exactly this segment, never an equal text elsewhere. Nil once
        /// the owner changed that text (`kept(from:as:)`): the place is unknown then, and its echo cuts nothing.
        var endOffset: Int? = 0

        /// It, with `tail` joined behind the text holding it by `separator` (none when either side is empty).
        func behind(_ tail: String, of holder: String, separator: String) -> Self {
            guard !holder.isEmpty, !tail.isEmpty, let offset = endOffset else { return self }
            var moved = self
            moved.endOffset = offset + separator.count + tail.count
            return moved
        }

        /// It, while the text holding it went from `old` to `new` (the owner's field kept over it): the same place
        /// for the same text, no place once the owner changed it, so its echo cuts nothing.
        func kept(from old: String, as new: String) -> Self {
            guard old != new else { return self }
            var unplaced = self
            unplaced.endOffset = nil
            return unplaced
        }
    }

    var isEmpty: Bool { text.isEmpty && quotes.isEmpty && attachments.isEmpty }

    /// The message this aside is, or carries, by its key: what it carries once merged with other words.
    var held: Carried? {
        clientKey.map { Carried(key: $0, text: text, quoteIDs: quotes.map(\.id)) } ?? carried
    }

    /// `added` ahead of this: its text on the line before, its quotes and files first (one of both only once). The
    /// result is no longer one message: it has no key, and carries the keyed message either held (this one's first).
    /// An empty `added` leaves this as it is.
    func after(_ added: Self) -> Self {
        guard !added.isEmpty else { return self }
        guard !isEmpty else { return added }
        return Self(
            text: [added.text, text].filter { !$0.isEmpty }.joined(separator: "\n"),
            quotes: added.quotes + quotes.filter { quote in !added.quotes.contains { $0.id == quote.id } },
            attachments: added.attachments + attachments.filter { file in
                !added.attachments.contains { $0.id == file.id || $0.file == file.file }
            },
            carried: held ?? added.held?.behind(text, of: added.text, separator: "\n")
        )
    }

    /// `text` without `carried`, a whole message merged into it, cut only at its verified place: the segment where
    /// the merges put it (`Carried.endOffset`), equal to its text and whole lines of its own, with the line breaks that
    /// joined it. With no such place (unknown, moved, or rewritten) the text is left as it is: the owner sees the sent
    /// words again rather than lose any (CHAT-01). Never a match found elsewhere.
    static func removing(_ carried: Carried, from text: String) -> String {
        guard !carried.text.isEmpty, let range = segment(carried, in: text) else { return text }
        let before = text[..<range.lowerBound].trimmingCharacters(in: .whitespacesAndNewlines)
        let after = text[range.upperBound...].trimmingCharacters(in: .whitespacesAndNewlines)
        return [before, after].filter { !$0.isEmpty }.joined(separator: "\n")
    }

    /// The recorded place, while it still holds the message as whole lines of its own (owner words beside it on a
    /// line mean the place is stale).
    private static func segment(_ carried: Carried, in text: String) -> Range<String.Index>? {
        guard let offset = carried.endOffset, offset >= 0, text.count >= carried.text.count + offset else { return nil }
        let end = text.index(text.endIndex, offsetBy: -offset)
        let start = text.index(end, offsetBy: -carried.text.count)
        guard text[start..<end] == carried.text, isWholeLines(start..<end, in: text) else { return nil }
        return start..<end
    }

    private static func isWholeLines(_ range: Range<String.Index>, in text: String) -> Bool {
        // Any line break, "\r\n" included: Swift reads it as one Character, never equal to "\n".
        let opens = range.lowerBound == text.startIndex || text[text.index(before: range.lowerBound)].isNewline
        let closes = range.upperBound == text.endIndex || text[range.upperBound].isNewline
        return opens && closes
    }
}

/// The drafts of one hub's chats, kept in memory per conversation (0 is a new chat), so leaving a chat and coming
/// back finds the text where it was.
@MainActor
@Observable
final class ChatDraftStore {
    private(set) var drafts: [Int64: ChatDraft] = [:]
    /// Hears every conversation whose draft changed (the Tune sheet follows a draft a relaunch restores or an applied
    /// send settles while it is open).
    @ObservationIgnored var onChange: ((Int64) -> Void)?
    /// Hears every conversation whose files changed, with its files now: the center keeps them in the hub's copy, so a
    /// relaunch finds the pills (#3015).
    @ObservationIgnored var onFilesChange: ((Int64, [ComposerAttachment]) -> Void)?
    /// The staged files of messages queued behind a running answer, by key (`freezeStagedFiles`).
    private(set) var frozen: [String: FrozenFiles] = [:]
    /// The files each frozen set put back (`restoreFrozenFiles`), by its key, until a late return takes them
    /// (`takeReturnedFiles`); a conversation's next freeze drops what nothing took.
    @ObservationIgnored private var returnedFiles: [String: (conversation: Int64, ids: [String])] = [:]

    struct FrozenFiles: Equatable {
        let conversation: Int64
        var files: [ComposerAttachment]
    }

    func draft(_ conversation: Int64) -> ChatDraft { drafts[conversation] ?? ChatDraft() }

    func update(_ conversation: Int64, _ change: (inout ChatDraft) -> Void) {
        var draft = draft(conversation)
        change(&draft)
        let before = drafts[conversation] ?? ChatDraft()
        guard draft != before else { return }
        drafts[conversation] = draft
        if draft.attachments != before.attachments { onFilesChange?(conversation, draft.attachments) }
        onChange?(conversation)
    }

    /// The files a relaunch found kept, ahead of any the draft holds already (none at launch).
    func load(_ files: [Int64: [ComposerAttachment]]) {
        for (conversation, kept) in files where !kept.isEmpty {
            update(conversation) { $0.attachments = kept + $0.attachments }
        }
    }

    /// An applied send's text and its quotes (by their ids) leave the kept draft; what was typed after it stays, and
    /// so does another quote of the same passage. A screen opened after this does not offer them again; a main-chat
    /// screen reopened while the send was on its way keeps the text it loaded (it does not follow the kept draft —
    /// the Tune sheet does).
    func settle(sent: String, quoteIDs: [UUID], conversation: Int64) {
        update(conversation) { draft in
            if draft.text == sent {
                draft.text = ""
            } else if !sent.isEmpty, draft.text.hasPrefix(sent) {
                draft.text = String(draft.text.dropFirst(sent.count)).trimmingCharacters(in: .whitespacesAndNewlines)
            }
            draft.quotes.removeAll { quoteIDs.contains($0.id) }
        }
    }

    /// A refused send's text and files back, kept beside anything typed since. With `editApart` (the Watchman chat)
    /// a refused edit takes the text and quotes alone, and what was there is set aside (`beforeEdit`) for Cancel Edit,
    /// never merged into the edit.
    func restore(_ sent: ChatDraft, conversation: Int64, editApart: Bool = false) {
        update(conversation) { draft in
            if editApart, let message = sent.editing {
                draft.makeRoomForEdit(message)
                draft.setEditAside()
                draft.text = sent.text
                draft.quotes = sent.quotes
                draft.clientKey = nil
                draft.carried = nil
                draft.editOwner = nil
                draft.editing = message
            } else if editApart, draft.editing != nil {
                // A plain send back while the chat keeps an edit is the follow-up's, ahead of it as below; the kept
                // edit's words and target stay.
                // Its files go with its text, apart from the kept edit's tray, and come back with it (#3014).
                let aside = draft.followUp
                let typed = aside.text.trimmingCharacters(in: .whitespacesAndNewlines)
                draft.followUp = ChatDraftAside(
                    text: typed.isEmpty ? sent.text : sent.text + "\n\n" + aside.text,
                    quotes: sent.quotes + aside.quotes.filter { quote in !sent.quotes.contains { $0.id == quote.id } },
                    attachments: sent.attachments + aside.attachments.filter { pill in
                        !sent.attachments.contains { $0.id == pill.id || $0.file == pill.file }
                    },
                    carried: aside.held
                )
                // A relaunch loaded the tray before this recovery: the follow-up's files are in it under fresh ids
                // and leave it by id or plaintext, so the edit never sends them and Cancel shows each once.
                draft.attachments.removeAll { pill in
                    sent.attachments.contains { $0.id == pill.id || $0.file == pill.file }
                }
                draft.notice = sent.notice
                return
            } else {
                let typed = draft.text.trimmingCharacters(in: .whitespacesAndNewlines)
                draft.text = typed.isEmpty ? sent.text : sent.text + "\n\n" + draft.text
                draft.quotes = sent.quotes + draft.quotes.filter { quote in !sent.quotes.contains { $0.id == quote.id } }
                draft.editing = sent.editing
            }
            // The sent files first, then the pills added since (a pill is the sent one by its id, or by its plaintext
            // when a relaunch gave it a fresh upload id).
            draft.attachments = sent.attachments + draft.attachments.filter { pill in
                !sent.attachments.contains { $0.id == pill.id || $0.file == pill.file }
            }
            draft.notice = sent.notice
        }
    }

    func setNotice(_ notice: String?, conversation: Int64) {
        update(conversation) { $0.notice = notice }
    }

    func setAttachmentState(_ id: String, _ state: ComposerAttachment.State, conversation: Int64) {
        update(conversation) { draft in
            if let index = draft.attachments.firstIndex(where: { $0.id == id }) { draft.attachments[index].state = state }
        }
        // A queued message's file uploads from its frozen set: its state is kept there for a refused send's return.
        for (key, entry) in frozen {
            if let index = entry.files.firstIndex(where: { $0.id == id }) { frozen[key]?.files[index].state = state }
        }
    }

    // MARK: - Files of queued messages

    /// A message queued behind a running answer takes the staged files with it: they leave the draft (its pills) and
    /// wait under a key until its turn uploads them (`RelayChatClient`), or come back, or are dropped.
    func freezeStagedFiles(conversation: Int64) -> ChatShellFiles? {
        returnedFiles = returnedFiles.filter { $0.value.conversation != conversation }
        let files = draft(conversation).attachments
        guard !files.isEmpty else { return nil }
        let key = UUID().uuidString
        frozen[key] = FrozenFiles(conversation: conversation, files: files)
        clearAttachments(conversation: conversation)
        return ChatShellFiles(key: key, names: files.map(\.name))
    }

    /// A queued message's files, for its turn.
    func frozenFiles(_ key: String) -> [ComposerAttachment] {
        frozen[key]?.files ?? []
    }

    /// The queued message came back to the field: its files go back ahead of the ones staged since.
    func restoreFrozenFiles(_ key: String) {
        guard let entry = frozen.removeValue(forKey: key) else { return }
        returnedFiles[key] = (entry.conversation, entry.files.map(\.id))
        update(entry.conversation) { $0.attachments = entry.files + $0.attachments }
    }

    /// The ids of the files the frozen sets `keys` put back (none for a set already gone), once.
    func takeReturnedFiles(_ keys: [String]) -> Set<String> {
        Set(keys.flatMap { returnedFiles.removeValue(forKey: $0)?.ids ?? [] })
    }

    /// The queued message was removed: its files go.
    func discardFrozenFiles(_ key: String) {
        guard let entry = frozen.removeValue(forKey: key) else { return }
        entry.files.forEach { ChatAttachmentPrep.discard($0.file) }
    }

    /// The queued message's turn was applied: the hub holds its files.
    func forgetFrozenFiles(_ key: String) {
        frozen[key] = nil
    }

    func clearAttachments(conversation: Int64) {
        update(conversation) { $0.attachments = [] }
    }

    /// An applied send's files leave the draft; a pill added while it was on its way stays (#3015).
    func removeSent(_ sent: [ComposerAttachment], conversation: Int64) {
        let ids = Set(sent.map(\.id))
        update(conversation) { $0.attachments.removeAll { ids.contains($0.id) } }
    }

    /// `attachment_missing`: a file of the turn is gone on the tower (swept or discarded elsewhere). The refusal names
    /// no ids, so every file the turn carried goes and the text stays: a queued message's frozen files (the field
    /// holds the next message's draft, whose pills stay), else the field's pills that went with the send (one added
    /// while it was on its way stays), in whichever chat holds them now (a new chat's draft moved to its id).
    func dropSent(_ sent: [ComposerAttachment], frozenKey: String?) {
        if let frozenKey {
            discardFrozenFiles(frozenKey)
            return
        }
        let ids = Set(sent.map(\.id))
        for conversation in drafts.keys where drafts[conversation]?.attachments.contains(where: { ids.contains($0.id) }) == true {
            draft(conversation).attachments.filter { ids.contains($0.id) }.forEach { ChatAttachmentPrep.discard($0.file) }
            removeSent(sent, conversation: conversation)
        }
    }

    /// A kept send from a previous run turned out applied: its files leave the draft the relaunch brought back (a pill
    /// is one of them by its id, or by its plaintext when it came back under a fresh upload id); newer pills stay.
    func removeDelivered(_ files: [ChatOutgoingSend.File], conversation: Int64) {
        let ids = Set(files.map(\.id)), paths = Set(files.map(\.path))
        let delivered = { (pill: ComposerAttachment) in ids.contains(pill.id) || paths.contains(pill.file.path) }
        draft(conversation).attachments.filter(delivered).forEach { ChatAttachmentPrep.discard($0.file) }
        update(conversation) { $0.attachments.removeAll(where: delivered) }
    }

    /// A new chat's draft becomes its conversation's.
    func move(from old: Int64, to new: Int64) {
        guard let draft = drafts.removeValue(forKey: old) else { return }
        drafts[new] = draft
        if !draft.attachments.isEmpty {
            onFilesChange?(old, [])
            onFilesChange?(new, draft.attachments)
        }
        onChange?(old)
        onChange?(new)
    }
}

/// Takes one queued chat action back from the outbox (`ActionOutbox.withdraw(actionID:)`).
typealias ChatWithdraw = @MainActor (String) async -> OutboxWithdrawal

/// A chat action still waiting in the outbox, as recovery matches it.
struct QueuedChatAction: Equatable, Sendable {
    let kind: ActionKind
    let params: [String: JSONValue]
    /// The tower's word on the queued row (`received`: the hub has it, `ChatsCenter.stage(clientKey:)`).
    var echoStatus: ActionStatus?
}

/// How one attachment reaches the hub: sealed once and sent, the same record again on a retry of a lost send. The
/// app's is `ChatUploadLedger`; `none` refuses (no hub to upload to).
struct ChatUploads {
    let send: @MainActor (ChatAttachmentUploadPayload, URL) async throws -> Void

    static let none = Self { _, _ in throw ChatUploadUnavailable() }
}

struct ChatUploadUnavailable: Error {}
/// No linked phone, or a frozen hub: the ledger sends nothing, as the outbox does.
struct ChatUploadNotLinked: Error {}

/// The phone's uploads in flight (iPhone chat spec §4.5): the Kit's uploader keeps no ledger, so this keeps each
/// upload's `Sealed` result until its echo arrives, and a retry of a lost send sends the same record again. The
/// echo (`applied` or `failed`) drops the sealed file and goes on to the chats.
actor ChatUploadLedger: ChatAttachmentAcking {
    private let transport: SecureTransport
    private let directory: URL
    private var sealed: [String: ChatAttachmentUploader.Sealed] = [:]
    private var onEcho: (@Sendable (ChatAttachmentUploadPayload) async -> Void)?
    /// The linked phone's id, stamped on every upload: the hub fails an upload without it as `device_not_linked`.
    /// It moves with the outbox's (`HubSession.setLinkedDevice`): nil (unlinked, or a frozen hub) sends nothing.
    private var deviceID: String?
    /// Our relay's transport only queues a save; this pushes the queue (nil over iCloud, which sends a save itself).
    private let sendNow: (@Sendable () async -> Void)?
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "ChatUploadLedger")

    /// Where a hub's sealed uploads wait for their echo.
    static func directory(hubID: String) -> URL {
        FileManager.default.temporaryDirectory.appendingPathComponent("chat-uploads", isDirectory: true)
            .appendingPathComponent(hubID, isDirectory: true)
    }

    init(transport: SecureTransport, directory: URL, deviceID: String?, sendNow: (@Sendable () async -> Void)? = nil) {
        self.transport = transport
        self.directory = directory
        self.deviceID = deviceID
        self.sendNow = sendNow
    }

    func setEchoHandler(_ handler: @escaping @Sendable (ChatAttachmentUploadPayload) async -> Void) {
        onEcho = handler
    }

    func setDeviceID(_ id: String?) {
        deviceID = id
    }

    /// Seals `file` the first time an upload id is seen, then sends the sealed record.
    func upload(_ payload: ChatAttachmentUploadPayload, file: URL) async throws {
        guard let deviceID else { throw ChatUploadNotLinked() }
        let record: ChatAttachmentUploader.Sealed
        if let held = sealed[payload.uploadID] {
            record = held
        } else {
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
            let target = directory.appendingPathComponent(payload.uploadID + ".sealed")
            let stamped = ChatAttachmentUploadPayload(
                uploadID: payload.uploadID, conversationID: payload.conversationID, name: payload.name, mime: payload.mime,
                size: payload.size, deviceID: deviceID, hubID: payload.hubID
            )
            record = try await ChatAttachmentUploader.seal(stamped, file: file, sealedFile: target, transport: transport)
            sealed[payload.uploadID] = record
        }
        // The seal awaited: a freeze meanwhile sends nothing either.
        guard self.deviceID != nil else { throw ChatUploadNotLinked() }
        try await ChatAttachmentUploader.send(record, transport: transport)
        // Not awaited, as the workbench ledger's: the send waits for the echo, not for the push.
        if let sendNow { Task { await sendNow() } }
    }

    /// Whether an upload still waits for its echo (tests).
    func holds(_ uploadID: String) -> Bool { sealed[uploadID] != nil }

    func applyEcho(_ upload: ChatAttachmentUploadPayload) async throws {
        guard upload.status != .pending else { return }
        if let held = sealed.removeValue(forKey: upload.uploadID) {
            try? FileManager.default.removeItem(at: held.sealedFile)
        }
        await onEcho?(upload)
    }
}

/// The phone's sends (iPhone chat spec §6.3): a new chat first sends `chat_new`, then the attachments upload, then
/// `chat_turn`. The owner bubble stays pending until the `chat_turn` echo is `applied`; a refused echo puts the
/// text back into the composer with the reason (CHAT-01 on the phone: the owner's text is never lost). Regenerate,
/// Retry and Edit go the same way. Each send is kept in the hub's copy until its turn is applied, so a kill or a
/// relaunch mid-send brings the text back (`recover`); an echo that never comes gives the text back after
/// `echoPatience` with "Couldn't send that".
@MainActor
@Observable
final class ChatSendCoordinator {
    /// A send on its way: it holds Send (`ChatsCenter.hold`) and gives the provisional bubble its stage
    /// (`ChatsCenter.stage(clientKey:)`).
    struct PendingTurn: Equatable {
        let conversationID: Int64
        let mode: ChatTurnMode
        /// The owner's text as sent (empty for a regenerate).
        let text: String
        let attachments: [String]
        /// The composer's client key of the send (the provisional bubble's, `ChatsCenter.stage(clientKey:)`).
        var clientKey: String?
        /// Set once the `chat_turn` echo is applied: the send is in, and its bubble (still dimmed) reads "Received"
        /// until the feed has the message.
        var userMessageID: Int64?
        /// The patience ran out but the action could not be taken back (the hub may have it): the bubble says it
        /// waits for the hub, and the echo settles it whenever it comes.
        var isStalled = false
        /// Kept by a previous run of the app and still queued: no screen sent it, its echo settles it.
        var isRecovered = false
        /// A Watchman send whose try was lost: its composer sends it again, or says it will not
        /// (`resendEnded(clientKey:)`). It is one wait: the chat stays held and the message stays out of the field.
        var awaitsResend = false
        /// The files the message carries: the Watchman composer hides them with its text (`InboxTuneSession.shownFiles`).
        var files: [ChatOutgoingSend.File] = []
        /// The newest owner message when it went: a composer that did not send it draws its bubble past that one.
        var ownerMessageFloor: Int64?

        var isApplied: Bool { userMessageID != nil }
    }

    /// What one send asks for.
    struct Request: Equatable {
        var conversationID: Int64
        var mode: ChatTurnMode = .send
        var messageID: Int64?
        var text: String
        var attachments: [ComposerAttachment] = []
        /// For a new chat (`chat_new`).
        var projectID: Int64?
        var routing: ChatRouting?
        /// What goes back into the composer on a refusal: the typed text and the quotes (the sent text is composed).
        var draft: ChatDraft?
        /// Files the hub already holds (`chat_attachment` applied), sent with the turn before `attachments`.
        var attachmentIDs: [Int64] = []
        /// The composer's skill and mentions, carried on `chat_turn` as the Mac sends them on chat.sock.
        var compose: ChatCompose?
        /// A refusal puts the text back into `ChatDraftStore`. Off for a send from a `ChatUI` composer, which keeps its
        /// own draft until the echo is applied; the kept send (`chat_outgoing`) still guards a kill either way.
        var restoresDraft = true
        /// An Inbox Tune send: the turn goes as `tune_turn` (its conversation exists already), kept like any send.
        var tune = false
        /// A Watchman goal chat's send (a `tune` one): once its sheet closed, its applied echo leaves the kept follow-up
        /// only by its key, at a verified place (`ChatDraft.settleFollowUp`), never by a match of its text. The Inbox
        /// Tune sheet's settles as the main chat's does (`ChatDraftStore.settle`).
        var watchman = false
        /// The newest owner message of the chat when a Tune send goes (`PendingTurn.ownerMessageFloor`).
        var ownerMessageFloor: Int64?
        /// A message queued behind a running answer: its files were frozen out of the draft and its text left the
        /// field when it was queued, so an applied turn neither clears the staged files (the pills now are newer ones)
        /// nor settles the kept draft (what it holds now was typed or returned since).
        var queued = false
    }

    /// How one send ended.
    enum Outcome: Equatable {
        /// The turn's echo is applied: the conversation it went to and the echo's result.
        case applied(conversationID: Int64, result: [String: JSONValue]?)
        /// Refused by the hub (its reason and message), or never sent (no reason, `couldNotSend`).
        case refused(ActionReason?, String)
        /// No echo within the patience and the outbox took the action back: the hub never had it, so the same send
        /// may go again under its client key.
        case lost
    }

    enum Echo: Equatable {
        case applied([String: JSONValue]?)
        case failed(ChatActionFailure)
        /// No echo within the patience, and the outbox took the action back: the hub never had it.
        case lost
    }

    static let couldNotSend = ChatConversationModel.couldNotSend
    /// How long a send waits for one echo before it gives the text back. Sending is only possible while the hub
    /// answers, so a missing echo is a lost one.
    static let echoPatience: Duration = .seconds(120)

    /// By conversation, one entry a chat. Writers: `sendTurn` (starts it, moves a new chat's from 0; applied, it names
    /// the message or goes), `refuse` and `lose` (it goes, or awaits the resend), `resendEnded` (no resend: it goes),
    /// `giveUp` and `waitRecovered` (stalled; the latter also ends a recovered one), `recover` and `receiveApplied` (a
    /// previous run's send) and `settle` (the feed has the message). The winner: a later `sendTurn` replaces the entry,
    /// and `recover` adds none over one that is there. The ends (a refusal, a loss, an applied answer, the end of a
    /// recovered send) clear the chat's entry whichever send it shows; only `resendEnded` and `lose`'s wait for a
    /// resend check the client key.
    private(set) var pending: [Int64: PendingTurn] = [:]
    /// The sends applied since the last report, by client key, with the owner message each became (0: not named, as
    /// only a Tune echo names it). An end that is not here gave its text back.
    @ObservationIgnored private(set) var appliedKeys: [String: Int64] = [:]
    /// The newest owner message an applied Tune send became, by conversation: the feed may not have its row yet.
    @ObservationIgnored private(set) var lastOwnerMessages: [Int64: Int64] = [:]
    /// A new chat's conversation once `chat_new` was applied (the screen follows it).
    private(set) var created: [String: Int64] = [:]
    @ObservationIgnored private let sender: ChatSender
    @ObservationIgnored private let uploads: ChatUploads
    @ObservationIgnored private let drafts: ChatDraftStore
    @ObservationIgnored private let copy: ChatOfflineCopy
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    @ObservationIgnored private let withdraw: ChatWithdraw
    /// Whether the composer that made the send (by its client key) is still on screen: it settles its own field (and
    /// the view keeps it); once it is gone (the screen closed mid-send) an applied send settles the kept draft here.
    @ObservationIgnored var ownsDraft: (_ conversation: Int64, _ clientKey: String) -> Bool = { _, _ in false }
    /// Hears a send ending or a recovered one settling: what holds Send may have moved.
    @ObservationIgnored var onPendingChange: (() -> Void)?
    /// Hears every applied send before its kept copy is forgotten, with the hub's answer (nil: applied while the app
    /// was away): a message the Mac only took is kept on (`ChatTakenMessages.applied`), so no kill between loses it.
    @ObservationIgnored var onTuneApplied: ((ChatOutgoingSend, [String: JSONValue]?) -> Void)?
    /// The returned messages the chat's field holds, by turn id: a send of the field carries them.
    @ObservationIgnored var returnsInDraft: ((Int64) -> [String])?
    /// Hears a previous run's send given back into its composer.
    @ObservationIgnored var onRestored: ((ChatOutgoingSend) -> Void)?
    /// Hears a new chat saved by its first send: the screens and the navigation follow it from here, not from a view
    /// that a fold may have rebuilt (iPhone Duo review round 2).
    @ObservationIgnored var onNewChatCreated: ((_ conversation: Int64) -> Void)?
    /// A new chat's first send waits for `chat_new`: New chat shows that chat until it is saved or refused (one New
    /// chat at a time, iPhone Duo review round 3). Nothing persists it.
    private(set) var isCreatingNewChat = false
    @ObservationIgnored private var waiters: [String: CheckedContinuation<Echo, Never>] = [:]
    /// Echoes that came before their waiter. Only a send in flight can still claim one: a send's own are dropped
    /// when it ends, and every one once no send is in flight (an applied chat_new/chat_turn of no send here).
    @ObservationIgnored private var early: [String: Echo] = [:]
    @ObservationIgnored private var sendsInFlight = 0
    /// `request`s waiting for their echo: while any does, every applied chat echo is held for it.
    @ObservationIgnored private var requestsInFlight = 0
    @ObservationIgnored private var knownFailures: [String: ChatActionFailure] = [:]
    @ObservationIgnored private var uploadWaiters: [String: CheckedContinuation<ChatAttachmentUploadPayload?, Never>] = [:]
    @ObservationIgnored private var earlyUploads: [String: ChatAttachmentUploadPayload] = [:]
    /// Sends a previous run left on its way, not settled yet (`recover`).
    @ObservationIgnored private var recovered: [ChatOutgoingSend]
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "ChatSendCoordinator")

    init(
        sender: ChatSender,
        uploads: ChatUploads,
        drafts: ChatDraftStore,
        copy: ChatOfflineCopy,
        withdraw: @escaping ChatWithdraw = { _ in .withdrawn },
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        self.withdraw = withdraw
        self.sender = sender
        self.uploads = uploads
        self.drafts = drafts
        self.copy = copy
        self.sleep = sleep
        recovered = []
        do {
            let kept = try copy.outgoing()
            recovered = kept.sends
            for key in kept.undecodableKeys {
                do { try copy.deleteOutgoing(key) } catch {
                    Self.logger.error("unreadable kept send not deleted: \(String(describing: type(of: error)), privacy: .public)")
                }
            }
        } catch {
            // Nothing is recovered and nothing deleted: the rows stay for the next launch that can read them.
            Self.logger.error("kept sends unreadable: \(String(describing: type(of: error)), privacy: .public)")
        }
    }

    /// Not between a lost try and its resend: the resend itself must pass.
    func isSending(_ conversationID: Int64) -> Bool {
        pending[conversationID].map { !$0.isApplied && !$0.awaitsResend } ?? false
    }

    /// The send of `clientKey` will not go again after a lost try (the hub is away, its screen stopped, or the resend
    /// was answered): a wait still open for it ends, and its text is back in the field.
    func resendEnded(clientKey: String) {
        guard let id = pending.first(where: { $0.value.clientKey == clientKey && $0.value.awaitsResend })?.key else { return }
        pending[id] = nil
        reportPending()
    }

    /// Tells the open chats; an applied key is theirs to read only now.
    private func reportPending() {
        onPendingChange?()
        appliedKeys.removeAll()
    }

    private func noteApplied(_ clientKey: String, conversation: Int64, result: [String: JSONValue]?) {
        guard case let .integer(message)? = result?["owner_message_id"] else {
            appliedKeys[clientKey] = 0
            return
        }
        appliedKeys[clientKey] = message
        lastOwnerMessages[conversation] = max(message, lastOwnerMessages[conversation] ?? 0)
    }

    /// Runs one send to its end. `onCreated` hears a new chat's conversation id as soon as `chat_new` is applied.
    /// Returns the conversation the turn went to, nil when it was refused (the draft is back then).
    @discardableResult
    func send(_ request: Request, clientKey: String = UUID().uuidString, onCreated: ((Int64) -> Void)? = nil) async -> Int64? {
        guard case let .applied(conversation, _) = await sendTurn(request, clientKey: clientKey, onCreated: onCreated) else { return nil }
        return conversation
    }

    /// `send`, telling how it ended: the applied echo's result, or the refusal's reason and message.
    func sendTurn(_ request: Request, clientKey: String = UUID().uuidString, onCreated: ((Int64) -> Void)? = nil) async -> Outcome {
        sendsInFlight += 1
        // A resend of a new chat's first turn goes to the chat its first try created.
        var request = request
        if request.conversationID == 0, let made = created[clientKey] { request.conversationID = made }
        var record = record(request, clientKey: clientKey)
        defer { ended(record) }
        keep(record)
        var conversation = request.conversationID
        let names = request.attachments.map(\.name)
        pending[conversation] = PendingTurn(
            conversationID: conversation, mode: request.mode, text: request.text, attachments: names, clientKey: clientKey,
            files: record.files, ownerMessageFloor: request.ownerMessageFloor
        )
        if conversation == 0 {
            let created: Int64
            isCreatingNewChat = true
            let outcome = await create(request, record: &record)
            isCreatingNewChat = false
            switch outcome {
            case let .success(id): created = id
            case let .failure(refusal): return refusal.lost ? .lost : .refused(refusal.reason, refusal.message)
            }
            pending[0] = nil
            pending[created] = PendingTurn(
                conversationID: created, mode: request.mode, text: request.text, attachments: names, clientKey: clientKey
            )
            drafts.move(from: 0, to: created)
            self.created[clientKey] = created
            conversation = created
            record.conversationID = created
            keep(record)
            onCreated?(created)
            onNewChatCreated?(created)
        }
        let uploaded: [Int64]
        switch await upload(request, conversation: conversation, record: &record) {
        case let .success(ids): uploaded = ids
        case let .failure(refusal): return .refused(refusal.reason, refusal.message)
        }
        let echo: Echo
        if request.tune {
            // A Watchman goal chat's edit or regenerate keeps its mode and message on the kept params: an outbox resend
            // sends the same three (mode, message, key), so the hub answers it `already`, never as a plain send.
            let turn = TuneTurnParams(
                conversationID: conversation, text: request.text, clientKey: clientKey, attachmentIDs: request.attachmentIDs + uploaded,
                mode: request.mode, messageID: request.messageID, routing: request.routing
            )
            echo = await run(turn, record: &record, \.turnActionID)
        } else {
            let turn = ChatTurnParams(
                conversationID: conversation, mode: request.mode, messageID: request.messageID, text: request.text,
                attachmentIDs: request.attachmentIDs + uploaded, routing: request.routing, clientKey: clientKey, compose: request.compose
            )
            echo = await run(turn, record: &record, \.turnActionID)
        }
        switch echo {
        case let .applied(result):
            settleApplied(record, result: result)
            noteApplied(clientKey, conversation: conversation, result: result)
            // A turn that took no staged files (a question card's answer) leaves the composer's pills alone.
            // Only its own files go: a pill added while it was on its way stays (#3015).
            if !request.attachments.isEmpty, !request.queued { drafts.removeSent(request.attachments, conversation: conversation) }
            if case let .integer(id)? = result?["user_message_id"] {
                pending[conversation]?.userMessageID = id
            } else {
                pending[conversation] = nil
            }
            // A composer that keeps its own draft settles its field itself; once its screen closed, the kept copy of
            // what it sent (never a fixed answer's, which carries no draft) is settled here.
            if !request.restoresDraft, !request.queued, let sent = request.draft, !ownsDraft(conversation, clientKey) {
                if request.tune, request.mode == .edit, let message = request.messageID {
                    // A Watchman edit is settled by its target: only a kept edit of that message gives way, and a
                    // follow-up that happens to start with the edit's words stays whole (#3014).
                    drafts.update(conversation) { $0.settleEdit(message) }
                } else if request.watchman {
                    // A plain Watchman send is the follow-up's: while the chat keeps an edit it was set aside there,
                    // so it leaves from there, and the edit's words stay (#3014). With no verified place it stays.
                    drafts.update(conversation) {
                        $0.settleFollowUp(quoteIDs: sent.quotes.map(\.id), clientKey: clientKey)
                    }
                } else {
                    drafts.settle(sent: sent.text, quoteIDs: sent.quotes.map(\.id), conversation: conversation)
                }
            }
            return .applied(conversationID: conversation, result: result)
        case let .failed(failure):
            let message = refuse(request, conversation: conversation, message: failure.message, record: record)
            return .refused(failure.reason, message)
        case .lost:
            return lose(request, conversation: conversation, record: record)
        }
    }

    /// A send the outbox took back after the patience: one that keeps its own draft (`restoresDraft` off) hears `lost`
    /// and may go again under its client key; an older caller gets its text back with "Couldn't send that".
    private func lose(_ request: Request, conversation: Int64, record: ChatOutgoingSend) -> Outcome {
        guard request.restoresDraft else {
            forget(record)
            if request.watchman, pending[conversation]?.clientKey == record.clientKey {
                pending[conversation]?.awaitsResend = true
            } else {
                pending[conversation] = nil
            }
            return .lost
        }
        return .refused(nil, refuse(request, conversation: conversation, message: Self.couldNotSend, record: record))
    }

    /// One chat action that is not a turn (a new chat, Stop, a read mark, a row action, a picker): queued, then its
    /// echo awaited with the same patience as a turn. Nothing is kept across a kill: none of these carries the
    /// owner's text.
    func request<P: ActionParams>(_ params: P, entity: String? = nil) async -> Echo {
        requestsInFlight += 1
        var record = ChatOutgoingSend.untracked
        defer {
            requestsInFlight -= 1
            if let id = record.turnActionID { early[id] = nil }
            if sendsInFlight == 0, requestsInFlight == 0 { early.removeAll() }
        }
        return await run(params, entity: entity, record: &record, \.turnActionID, keeps: false)
    }

    /// One file to the hub (`chat_attachment`): sent, then its echo awaited. The plaintext goes once the hub holds
    /// it. Nil when the upload could not be sent or no echo came within the patience.
    func upload(_ payload: ChatAttachmentUploadPayload, file: URL) async -> ChatAttachmentUploadPayload? {
        do {
            try await uploads.send(payload, file)
        } catch {
            Self.logger.warning("chat upload not sent: \(String(describing: type(of: error)), privacy: .public)")
            return nil
        }
        let echo = await waitForUpload(payload.uploadID)
        if echo?.status == .applied { ChatAttachmentPrep.discard(file) }
        return echo
    }

    /// One sealed file from `ChatUI`'s composer (`.attach(.sealedUpload)`) as a chat answers it: the main chat's and
    /// the Watchman chat's client both send it here.
    func attach(_ upload: ChatSealedUpload, conversationID: Int64) async -> ChatEcho {
        let payload = ChatAttachmentUploadPayload(
            uploadID: upload.uploadID, conversationID: conversationID, name: upload.name, mime: upload.mime, size: upload.size
        )
        guard let echo = await self.upload(payload, file: upload.file) else {
            return .refused(code: "unreachable", message: Self.couldNotSend)
        }
        if echo.status == .applied, let id = echo.attachmentID { return .applied(.attachment(id: id)) }
        return .refused(code: "invalid", message: echo.errorMessage ?? Self.couldNotSend)
    }

    private func settleApplied(_ record: ChatOutgoingSend, result: [String: JSONValue]?) {
        onTuneApplied?(record, result)
        forget(record)
    }

    /// An applied echo of a chat action. Only the kinds a send waits for are kept for a waiter still on its way.
    func receiveApplied(_ action: ActionRequestPayload) {
        if let index = recovered.firstIndex(where: { $0.turnActionID == action.id }) {
            let record = recovered.remove(at: index)
            onTuneApplied?(record, action.result)
            noteApplied(record.clientKey, conversation: record.conversationID, result: action.result)
            drafts.removeDelivered(record.files, conversation: record.conversationID)
            forget(record)
            pending[record.conversationID] = nil
            reportPending()
        }
        if waiters[action.id] != nil || [.chatNew, .chatTurn, .tuneTurn].contains(action.kind) || requestsInFlight > 0 {
            resolve(action.id, .applied(action.result))
        }
    }

    /// The chat actions the hub refused (the snapshot's failed rows).
    func receive(failures: [String: ChatActionFailure]) {
        knownFailures = failures
        for (id, failure) in failures where waiters[id] != nil {
            resolve(id, .failed(failure))
        }
    }

    /// An upload's echo from the relay feed.
    func receiveUpload(_ upload: ChatAttachmentUploadPayload) {
        if let waiter = uploadWaiters.removeValue(forKey: upload.uploadID) {
            waiter.resume(returning: upload)
        } else {
            earlyUploads[upload.uploadID] = upload
        }
    }

    /// A pending bubble goes once the feed shows the message it became.
    func settle(feeds: [Int64: ChatFeedEntry]) {
        for (id, turn) in pending {
            guard let message = turn.userMessageID, let feed = feeds[id]?.feed else { continue }
            if feed.messages.contains(where: { $0.id >= message }) { pending[id] = nil }
        }
    }

    /// Settles the sends a previous run left on its way against the outbox as it stands now: a turn the hub
    /// refused or never got gives its text back with the reason; a turn still queued waits for its echo (with the
    /// usual patience); a turn gone from the outbox was applied.
    func recover(failures: [String: ChatActionFailure], queued: [String: QueuedChatAction]) {
        guard !recovered.isEmpty else { return }
        defer { reportPending() }
        for var record in recovered {
            if record.turnActionID == nil, let turn = Self.queuedTurn(of: record, in: queued) {
                // Killed after the outbox took the turn, before the kept send heard its id (M2): the outbox has it.
                record.turnActionID = turn
                if let index = recovered.firstIndex(where: { $0.clientKey == record.clientKey }) { recovered[index] = record }
                keep(record)
            }
            if let turn = record.turnActionID, queued[turn] != nil {
                guard pending[record.conversationID] == nil else { continue }
                pending[record.conversationID] = PendingTurn(
                    conversationID: record.conversationID, mode: ChatTurnMode(rawValue: record.mode) ?? .send, text: record.text,
                    attachments: record.files.map(\.name), clientKey: record.clientKey, isRecovered: true,
                    files: record.files, ownerMessageFloor: record.ownerMessageFloor
                )
                waitRecovered(turn, conversation: record.conversationID)
                continue
            }
            recovered.removeAll { $0.clientKey == record.clientKey }
            let isApplied = record.turnActionID.map { failures[$0] == nil } ?? false
            if isApplied { appliedKeys[record.clientKey] = 0 }
            pending[record.conversationID] = nil
            if isApplied {
                onTuneApplied?(record, nil)
                drafts.removeDelivered(record.files, conversation: record.conversationID)
                forget(record)
                continue
            }
            let failure = record.turnActionID.flatMap { failures[$0] }
            if failure?.reason == .attachmentMissing {
                // Its files are gone on the tower: the text comes back without them (they would be refused again).
                drafts.removeDelivered(record.files, conversation: record.conversationID)
                restore(record, message: TuneChatClient.filesExpiredLine, keepsFiles: false)
                continue
            }
            let message = failure.map(\.message).flatMap { $0.isEmpty ? nil : $0 } ?? Self.couldNotSend
            restore(record, message: message)
        }
    }

    // MARK: - Steps

    private func create(_ request: Request, record: inout ChatOutgoingSend) async -> Result<Int64, Refusal> {
        let params = ChatNewParams(clientKey: record.clientKey, projectID: request.projectID, routing: request.routing)
        switch await run(params, record: &record, \.newActionID) {
        case let .applied(result):
            if case let .integer(id)? = result?["conversation_id"] { return .success(id) }
            return .failure(Refusal(reason: nil, message: refuse(request, conversation: 0, message: Self.couldNotSend, record: record)))
        case let .failed(failure):
            return .failure(Refusal(reason: failure.reason, message: refuse(request, conversation: 0, message: failure.message, record: record)))
        case .lost:
            if case let .refused(reason, message) = lose(request, conversation: 0, record: record) {
                return .failure(Refusal(reason: reason, message: message))
            }
            return .failure(Refusal(reason: nil, message: Self.couldNotSend, lost: true))
        }
    }

    /// Why a step of a send did not go on: refused (or never queued), or lost (`Outcome.lost`).
    private struct Refusal: Error {
        let reason: ActionReason?
        let message: String
        var lost = false
    }

    /// Uploads every attachment not uploaded yet, one at a time; nil (the draft back, the pill failed) on the first
    /// one that does not make it. An uploaded file's plaintext copy goes at once.
    private func upload(_ request: Request, conversation: Int64, record: inout ChatOutgoingSend) async -> Result<[Int64], Refusal> {
        var ids: [Int64] = []
        for attachment in request.attachments {
            if case let .uploaded(id) = attachment.state {
                ids.append(id)
                continue
            }
            drafts.setAttachmentState(attachment.id, .uploading, conversation: conversation)
            let payload = ChatAttachmentUploadPayload(
                uploadID: attachment.id, conversationID: conversation, name: attachment.name, mime: attachment.mime, size: attachment.size
            )
            do {
                try await uploads.send(payload, attachment.file)
            } catch {
                Self.logger.warning("chat upload not sent: \(String(describing: type(of: error)), privacy: .public)")
                drafts.setAttachmentState(attachment.id, .failed(Self.couldNotSend), conversation: conversation)
                let message = refuse(request, conversation: conversation, message: Self.couldNotSend, record: record)
                return .failure(Refusal(reason: nil, message: message))
            }
            let echo = await waitForUpload(attachment.id)
            guard let echo, echo.status == .applied, let id = echo.attachmentID else {
                let message = echo?.errorMessage ?? Self.couldNotSend
                drafts.setAttachmentState(attachment.id, .failed(message), conversation: conversation)
                return .failure(Refusal(reason: nil, message: refuse(request, conversation: conversation, message: message, record: record)))
            }
            drafts.setAttachmentState(attachment.id, .uploaded(id), conversation: conversation)
            if let index = record.files.firstIndex(where: { $0.id == attachment.id }) { record.files[index].attachmentID = id }
            keep(record)
            ChatAttachmentPrep.discard(attachment.file)
            ids.append(id)
        }
        return .success(ids)
    }

    /// Queues `params`, notes its action id in the kept send, then waits for the echo.
    private func run<P: ActionParams>(
        _ params: P,
        entity: String? = nil,
        record: inout ChatOutgoingSend,
        _ slot: WritableKeyPath<ChatOutgoingSend, String?>,
        keeps: Bool = true
    ) async -> Echo {
        let id: String
        do {
            id = try await sender(params, entity: entity)
        } catch {
            Self.logger.warning("chat action not queued: \(String(describing: type(of: error)), privacy: .public)")
            return .failed(ChatActionFailure(reason: nil, message: Self.couldNotSend))
        }
        record[keyPath: slot] = id
        if keeps { keep(record) }
        if let echo = early.removeValue(forKey: id) { return echo }
        if let failure = knownFailures[id] { return .failed(failure) }
        let conversation = record.conversationID
        let timer = Task { [weak self, sleep] in
            do { try await sleep(Self.echoPatience) } catch { return }
            await self?.giveUp(id, conversation: conversation, waits: keeps)
        }
        let echo = await withCheckedContinuation { waiters[id] = $0 }
        timer.cancel()
        return echo
    }

    private func waitForUpload(_ uploadID: String) async -> ChatAttachmentUploadPayload? {
        if let echo = earlyUploads.removeValue(forKey: uploadID) { return echo }
        let timer = Task { [weak self, sleep] in
            do { try await sleep(Self.echoPatience) } catch { return }
            self?.uploadWaiters.removeValue(forKey: uploadID)?.resume(returning: nil)
        }
        let echo = await withCheckedContinuation { uploadWaiters[uploadID] = $0 }
        timer.cancel()
        return echo
    }

    /// The patience ran out: the action is taken back if the hub cannot have it, and only then the waiter hears
    /// "Couldn't send that". A send the hub may have stays (`waits`): the bubble waits for the hub and its echo
    /// settles it. A `request` hears it either way: it carries no text of the owner's.
    private func giveUp(_ id: String, conversation: Int64, waits: Bool) async {
        guard waiters[id] != nil else { return }
        if await withdraw(id) == .withdrawn {
            waiters.removeValue(forKey: id)?.resume(returning: .lost)
        } else if !waits {
            waiters.removeValue(forKey: id)?.resume(returning: .failed(ChatActionFailure(reason: nil, message: Self.couldNotSend)))
        } else {
            pending[conversation]?.isStalled = true
        }
    }

    /// A recovered turn still queued: its echo settles it (`receiveApplied`, `recover` on a refusal); after the
    /// patience it is taken back and its text given back, unless the hub may have it.
    private func waitRecovered(_ turn: String, conversation: Int64) {
        Task { [weak self, sleep] in
            do { try await sleep(Self.echoPatience) } catch { return }
            guard let self, self.recovered.contains(where: { $0.turnActionID == turn }) else { return }
            guard await self.withdraw(turn) == .withdrawn,
                  let index = self.recovered.firstIndex(where: { $0.turnActionID == turn }) else {
                self.pending[conversation]?.isStalled = true
                return
            }
            let record = self.recovered.remove(at: index)
            self.pending[record.conversationID] = nil
            self.restore(record, message: Self.couldNotSend)
        }
    }

    /// The queued `chat_turn` (or a Tune send's `tune_turn`) a kept send became, matched by its conversation and text.
    private static func queuedTurn(of record: ChatOutgoingSend, in queued: [String: QueuedChatAction]) -> String? {
        queued.first { _, action in
            if record.tune == true {
                // By the send's client key: two sends of the same text are two turns.
                guard action.kind == .tuneTurn, let params = try? TuneTurnParams(wireParams: action.params) else { return false }
                return params.clientKey == record.clientKey
            }
            guard action.kind == .chatTurn, let params = try? ChatTurnParams(wireParams: action.params) else { return false }
            return params.conversationID == record.conversationID && params.text == record.text && params.mode.rawValue == record.mode
        }?.key
    }

    private func resolve(_ id: String, _ echo: Echo) {
        if let waiter = waiters.removeValue(forKey: id) {
            waiter.resume(returning: echo)
        } else {
            early[id] = echo
        }
    }

    /// Puts the owner's text and files back (the attachments already uploaded keep their ids) with the reason, unless
    /// the composer keeps its own draft (`restoresDraft` off). Returns the reason as shown.
    @discardableResult
    private func refuse(_ request: Request, conversation: Int64, message: String, record: ChatOutgoingSend) -> String {
        forget(record)
        pending[conversation] = nil
        let message = message.isEmpty ? Self.couldNotSend : message
        guard request.restoresDraft else { return message }
        guard request.mode != .regenerate else {
            drafts.setNotice(message, conversation: conversation)
            return message
        }
        var draft = request.draft ?? ChatDraft(text: request.text)
        let current = drafts.draft(conversation).attachments
        draft.attachments = request.attachments.map { sent in current.first { $0.id == sent.id } ?? sent }
        draft.editing = request.mode == .edit ? request.messageID : nil
        draft.notice = message
        drafts.restore(draft, conversation: conversation)
        return message
    }

    /// A kept send from a previous run, back in its composer.
    private func restore(_ record: ChatOutgoingSend, message: String, keepsFiles: Bool = true) {
        forget(record)
        guard record.mode != ChatTurnMode.regenerate.rawValue else {
            drafts.setNotice(message, conversation: record.conversationID)
            return
        }
        let files = !keepsFiles ? [] : record.files.compactMap { file -> ComposerAttachment? in
            let url = URL(fileURLWithPath: file.path)
            if let id = file.attachmentID {
                return ComposerAttachment(id: file.id, name: file.name, mime: file.mime, size: file.size, file: url, state: .uploaded(id))
            }
            guard FileManager.default.fileExists(atPath: file.path) else { return nil }
            return ComposerAttachment(id: UUID().uuidString, name: file.name, mime: file.mime, size: file.size, file: url)
        }
        let draft = ChatDraft(
            text: record.draftText, quotes: record.quotes.map { ChatQuoteDraft(quote: $0, comment: "") }, attachments: files,
            editing: record.mode == ChatTurnMode.edit.rawValue ? record.messageID : nil, notice: message
        )
        drafts.restore(draft, conversation: record.conversationID, editApart: record.tune == true)
        onRestored?(record)
    }

    private func record(_ request: Request, clientKey: String) -> ChatOutgoingSend {
        // Only the field's own send takes its text: not a fixed answer, an edit, nor a message queued before.
        let isFields = request.tune && request.mode == .send && request.draft != nil && !request.queued
        return ChatOutgoingSend(
            clientKey: clientKey, conversationID: request.conversationID, mode: request.mode.rawValue, messageID: request.messageID,
            text: request.text, draftText: request.draft?.text ?? request.text, quotes: request.draft?.quotes.map(\.quote) ?? [],
            files: request.attachments.map { .init(id: $0.id, name: $0.name, mime: $0.mime, size: $0.size, path: $0.file.path) },
            createdAt: Date(), tune: request.tune ? true : nil, ownerMessageFloor: request.ownerMessageFloor,
            returned: isFields ? returnsInDraft?(request.conversationID) : nil
        )
    }

    /// A send ended (applied or given back): its early echoes go, and every one once no send is in flight.
    private func ended(_ record: ChatOutgoingSend) {
        sendsInFlight -= 1
        for id in [record.newActionID, record.turnActionID].compactMap({ $0 }) { early[id] = nil }
        if sendsInFlight == 0 { early.removeAll() }
        reportPending()
    }

    /// Echoes held for a waiter not there yet (tests).
    var earlyEchoCount: Int { early.count }

    private func keep(_ record: ChatOutgoingSend) {
        do {
            try copy.saveOutgoing(record)
        } catch {
            Self.logger.error("chat send not kept: \(String(describing: type(of: error)), privacy: .public)")
        }
    }

    private func forget(_ record: ChatOutgoingSend) {
        do {
            try copy.deleteOutgoing(record.clientKey)
        } catch {
            Self.logger.error("kept chat send not dropped: \(String(describing: type(of: error)), privacy: .public)")
        }
    }
}

extension ChatOutgoingSend {
    /// The slot a `request` notes its action id in; never kept.
    fileprivate static var untracked: Self {
        Self(clientKey: "", conversationID: 0, mode: "", messageID: nil, text: "", draftText: "", quotes: [], files: [], createdAt: Date())
    }
}
