import ChatWire
import Foundation
import Observation

/// The files of a draft: attached over `chat.sock` (`attach`, `attach_discard`), shown as chips, sent by id with the
/// next message. The main chat's composer (`ChatComposerModel`) and the Mac's embedded Watchman chat share it, so both
/// attach, remove and refuse a file the same way.
@MainActor
@Observable
public final class ChatAttachmentTray {
    /// A file whose `attach` got no answer (the chat could not be reached); the message itself may still go.
    public static let attachUnreachableLine = "Couldn't reach Watchtower to attach it."
    /// The turn was refused because a file of the draft is no longer attached (swept or discarded elsewhere).
    public static let expiredLine = "Attached files expired — attach them again"

    public internal(set) var attachments: [ChatComposerAttachment] = []
    /// The last attach line: a refused file named with its reason, nil once a file attached.
    public private(set) var notice: String?
    /// Files being attached (their names) and attachments being removed: the chips show it.
    public private(set) var importing: [String] = []
    public private(set) var removing: Set<Int64> = []
    /// A send waits for the files attached just before it.
    public private(set) var isWaitingForAttachments = false

    /// Files a message waiting for its turn took out of the draft (`setAside`), still attached.
    @ObservationIgnored private var aside: [ChatComposerAttachment] = []
    @ObservationIgnored private let client: any ChatClient
    @ObservationIgnored private var importWaiters: [CheckedContinuation<Void, Never>] = []
    /// The last import refused while a send waited for its files.
    @ObservationIgnored private var lastImportRefusal: String?
    /// The chat the files belong to, when there is one.
    @ObservationIgnored var currentConversation: @MainActor () -> Int64?
    /// The chat to attach into, made now when there is none yet; nil when it could not be made.
    @ObservationIgnored var ensureConversation: @MainActor () async -> Int64?
    /// Why the chat could not be made: an attach that awaited it names its file with this reason.
    @ObservationIgnored var creationFailure: @MainActor () -> String?
    /// Each change of `notice`, for an owner with a line of its own (the main chat's composer).
    @ObservationIgnored var onNotice: (@MainActor (String?) -> Void)?

    /// A tray of one existing chat (the embedded Watchman chat).
    public convenience init(client: any ChatClient, conversationID: Int64) {
        self.init(client: client, currentConversation: { conversationID }, ensureConversation: { conversationID },
                  creationFailure: { nil })
    }

    init(
        client: any ChatClient,
        currentConversation: @escaping @MainActor () -> Int64?,
        ensureConversation: @escaping @MainActor () async -> Int64?,
        creationFailure: @escaping @MainActor () -> String?
    ) {
        self.client = client
        self.currentConversation = currentConversation
        self.ensureConversation = ensureConversation
        self.creationFailure = creationFailure
    }

    /// The files that go with a message: not the ones being removed (the engine discards them).
    public var sendable: [ChatComposerAttachment] {
        attachments.filter { !removing.contains($0.id) }
    }

    /// A file is attaching or being removed: a send now would miss it or carry a discarded one.
    public var isBusy: Bool { !importing.isEmpty || !removing.isEmpty }

    /// Attaches a file: the Mac passes a path, the phone a sealed upload.
    public func attach(_ source: ChatAttachSource) async {
        _ = await upload(source)
    }

    /// Whether the engine took this file: the draft's own list may change while it uploads.
    private func upload(_ source: ChatAttachSource) async -> Bool {
        let name: String = switch source {
        case .path(let path): URL(fileURLWithPath: path).lastPathComponent
        case .sealedUpload(let upload): upload.name
        }
        importing.append(name)
        defer { importDone(name) }
        guard let conversationID = await ensureConversation() else {
            // No chat to attach to: the creation's own reason (a refused chat_new or first turn), naming the file.
            refuseImport(name, creationFailure() ?? ChatConversationModel.couldNotSend)
            return false
        }
        let (mime, size) = Self.facts(of: source)
        do {
            switch try await client.send(.attach(conversationID: conversationID, source: source)) {
            case .applied(.attachment(let id)):
                attachments.append(ChatComposerAttachment(id: id, name: name, mime: mime, size: size))
                setNotice(nil)
                return true
            case .applied:
                break
            case let .refused(code, message):
                refuseImport(name, ChatConversationModel.refusalLine(code: code, message: message))
            }
        } catch {
            // The host went away before it answered: the file is not attached; nothing else failed.
            refuseImport(name, Self.attachUnreachableLine)
        }
        return false
    }

    /// Drops an attachment from the draft (the engine deletes the stored file).
    public func removeAttachment(_ id: Int64) async {
        guard let conversationID = currentConversation() else {
            attachments.removeAll { $0.id == id }
            return
        }
        removing.insert(id)
        defer { removing.remove(id) }
        _ = try? await client.send(.attachDiscard(conversationID: conversationID, attachmentID: id))
        attachments.removeAll { $0.id == id }
    }

    /// An owner turn started: the files it took belong to its owner message now, so their chips go without a discard
    /// (a file attached after the send stays for the next message), and the last line (a refusal, expired files) goes
    /// even when the turn carried none.
    public func turnStarted(_ sent: [Int64]) {
        attachments.removeAll { sent.contains($0.id) }
        aside.removeAll { sent.contains($0.id) }
        setNotice(nil)
    }

    /// A message waiting for its turn took these files: their chips go, the files stay attached.
    public func setAside(_ ids: [Int64]) {
        aside += attachments.filter { ids.contains($0.id) }
        attachments.removeAll { ids.contains($0.id) }
    }

    /// Files set aside come back to the draft in this order, behind `sent` (the files of a turn that has not started)
    /// and ahead of the draft's own.
    public func takeBack(_ ids: [Int64], behind sent: [Int64]) {
        let returned = ids.compactMap { id in aside.first { $0.id == id } }
        aside.removeAll { ids.contains($0.id) }
        attachments = attachments.filter { sent.contains($0.id) } + returned + attachments.filter { !sent.contains($0.id) }
    }

    /// The owner dropped the waiting message that held these files: the engine deletes them (best-effort).
    public func discardAside(_ ids: [Int64]) {
        let dropped = aside.filter { ids.contains($0.id) }
        aside.removeAll { ids.contains($0.id) }
        discardStored(dropped)
    }

    /// The turn was refused because a file it carried is gone: the refusal names no id, so every file of that turn
    /// goes (discarded best-effort) and the line asks to attach them again. A file attached while the send was on its
    /// way was not in it and stays.
    public func filesExpired(_ sent: [Int64]) {
        let dropped = attachments.filter { sent.contains($0.id) }
        attachments.removeAll { sent.contains($0.id) }
        discardStored(dropped)
        setNotice(Self.expiredLine)
    }

    private func discardStored(_ files: [ChatComposerAttachment]) {
        guard let conversationID = currentConversation() else { return }
        let client = client
        for file in files {
            Task { _ = try? await client.send(.attachDiscard(conversationID: conversationID, attachmentID: file.id)) }
        }
    }

    /// A paste (or an Inbox card) as a file: written to a private temp folder (`attach` takes a path, spec §5.2),
    /// attached, then removed (the engine keeps its own copy). Whether the engine took it; throws when the temp file
    /// could not be written (the caller's line says so). The main chat and the Mac's Watchman chat share it.
    public func attachPasted(_ data: Data, name: String) async throws -> Bool {
        let fileManager = FileManager.default
        let dir = fileManager.temporaryDirectory.appendingPathComponent("wt-chat-paste-\(UUID().uuidString)")
        let file = dir.appendingPathComponent(name.isEmpty ? "pasted.txt" : name)
        defer { try? fileManager.removeItem(at: dir) }
        try fileManager.createDirectory(at: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        try data.write(to: file, options: .atomic)
        try fileManager.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
        return await upload(.path(file.path))
    }

    /// The line of a paste whose temp file could not be written.
    public static func pasteFailedLine(_ error: any Error) -> String {
        "Couldn't attach the pasted text: \(error.localizedDescription)"
    }

    /// Waits for the files dropped or pasted just before Send: they go with it. A refused one leaves its reason,
    /// which stays after the message went.
    public func waitForImports() async -> String? {
        guard !importing.isEmpty else { return nil }
        lastImportRefusal = nil
        isWaitingForAttachments = true
        await withCheckedContinuation { importWaiters.append($0) }
        isWaitingForAttachments = false
        return lastImportRefusal
    }

    /// A file that was not attached: the line names it and says why.
    private func refuseImport(_ name: String, _ reason: String) {
        let line = "\(name): " + reason
        setNotice(line)
        lastImportRefusal = line
    }

    private func setNotice(_ line: String?) {
        notice = line
        onNotice?(line)
    }

    private func importDone(_ name: String) {
        if let index = importing.firstIndex(of: name) { importing.remove(at: index) }
        guard importing.isEmpty else { return }
        let waiters = importWaiters
        importWaiters = []
        waiters.forEach { $0.resume() }
    }

    /// The type and size of an attachment's file, as far as the client can tell before the engine's answer.
    static func facts(of source: ChatAttachSource) -> (mime: String, size: Int64) {
        switch source {
        case .sealedUpload(let upload):
            return (upload.mime, upload.size)
        case .path(let path):
            let url = URL(fileURLWithPath: path)
            let size = ((try? FileManager.default.attributesOfItem(atPath: path))?[.size] as? NSNumber)?.int64Value ?? 0
            let head = (try? FileHandle(forReadingFrom: url)).flatMap { handle -> Data? in
                defer { try? handle.close() }
                return try? handle.read(upToCount: 64)
            } ?? Data()
            let kind = ChatAttachmentLimits.classify(head: head, fileName: url.lastPathComponent)?.0
            return (kind?.mime ?? "", size)
        }
    }
}
