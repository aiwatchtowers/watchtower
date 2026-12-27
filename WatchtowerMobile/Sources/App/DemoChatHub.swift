import ChatWire
import Foundation
import os
import WatchtowerKit
import WatchtowerSync

/// The demo Mac's chat engine (#3353): with no Mac at all (App Review's "Try the Demo"), the phone answers its own chat
/// actions, so a chat opens, a question gets an answer and Stop settles a waiting turn. It writes what a Mac would — the
/// `chat_list`, `chat_feed-<id>` and `chat_search-<hash>` records, sealed by the demo hub over the in-memory transport —
/// hydrates them into the replica, then echoes the action `applied` with the result a Mac sends.
///
/// Writers of these records: the launch seed (`DemoSeed.load`, the list only) and this hub. Both seal through the
/// session's one demo-hub transport, so its seq allocator orders them; the seed runs at boot, before the Chats tab can
/// send anything, and every answer here is chained behind the one before it, so a later state always carries the
/// later seq. The hub's own state lives in memory: a relaunch starts it from the seed again, while the replica on disk
/// may still hold the last launch's feeds and searches until a chat opens (its feed is rewritten) or the query is asked
/// again. New chat ids start from the launch time, so they never meet an id from an earlier launch.
/// A save that fails echoes the action as failed and puts the state back (the screen shows its usual "Couldn't send");
/// so does an action naming a chat the demo does not have, or params it cannot read, and a chat kind
/// it cannot answer (the Inbox Tune chat). Any other action kind gets no echo. Approvals stay unanswered: the demo grant keeps the approve
/// buttons off (`permissionsAllowed` false), as on a phone the Mac has not given that right.
/// Attachments are taken at once (`uploads`): the demo keeps no file, it answers the upload so the send goes on.
@MainActor
final class DemoChatHub {
    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "DemoChatHub")

    /// What the demo answers to any question: it holds no work data.
    static let demoAnswer = """
        This is the demo, so there is no work data to look at. With your Mac linked, Watchtower answers here from \
        your Slack, Jira, calendar and documents.
        """

    /// What the demo says when a waiting turn is stopped: nothing was sent.
    static let stoppedAnswer = "Stopped. This is the demo, so nothing was posted or moved."

    struct Message {
        let id: Int64
        let role: String
        var text: String
        var status = "complete"
        let createdAt: Date
        /// The files sent with a question (the pills the transcript shows).
        var attachments: [ChatFeed.Attachment] = []
        var errorCode: String?
        var errorMessage: String?
        /// Typed parts; nil: the phone builds them from the flat fields.
        var parts: [[String: Any]]?
        var editedArtifacts: [[String: Any]] = []
        /// The reply's other versions, not on screen (‹ › swaps one in).
        var otherVersions: [Self] = []
    }

    struct Action {
        let id: Int64
        let tool: String
        let title: String
        let argsDisplay: String
        var status = "pending"
    }

    struct Conversation {
        let id: Int64
        var title: String
        var messages: [Message] = []
        var actions: [Action] = []
        var artifacts: [[String: Any]] = []
        /// The running turn's id: the chat waits on its approvals until it is stopped.
        var turnID: String?
        /// The pick of the last turn that carried one, and who answered it.
        var routing = ChatRouting(mode: "auto")
        var actualProvider = DemoSeed.Chat.Feeds.provider
        var actualModel = ""
        var project: ChatList.Project?
        /// A new chat takes its first question as the title, until the owner names it.
        var untitled = false

        /// A turn or a new chat that names a routing sets it; one without keeps what there is.
        mutating func take(_ pick: ChatRouting?) {
            guard let pick else { return }
            let pinned = pick.mode == "pinned"
            routing = pick
            actualProvider = (pinned ? pick.provider : nil) ?? DemoSeed.Chat.Feeds.provider
            actualModel = (pinned ? pick.model : nil) ?? ""
        }
    }

    private let transport: any CloudSyncTransport
    /// Hydrates the replica from what the answers wrote (the session's post-echo hydrate).
    private let hydrate: @Sendable () async -> Void
    private let now: () -> Date
    private(set) var conversations: [Int64: Conversation]
    private var listPayload: [String: Any]
    private var nextID: Int64
    /// The files taken by `uploads`, by attachment id, for the question that sends them.
    private var files: [Int64: ChatFeed.Attachment] = [:]
    /// The answer before this one: answers run one at a time, in the order the phone sent them.
    private var tail: Task<Void, Never>?
    /// The chats the upload echoes go to; set once the session has built them.
    weak var center: ChatsCenter?

    /// `transport` seals as the demo hub (`DemoSeed.hubTransport`) over the session's in-memory transport.
    init(transport: any CloudSyncTransport, hydrate: @escaping @Sendable () async -> Void = {}, now: @escaping () -> Date = Date.init) {
        self.transport = transport
        self.hydrate = hydrate
        self.now = now
        let start = now()
        listPayload = DemoSeed.Chat.listPayload(now: start)
        conversations = Self.seedConversations(now: start)
        nextID = max(10_000, Int64(start.timeIntervalSince1970))
    }

    /// The chats' uploads in the demo: each file is taken as uploaded at once (the demo keeps no file), echoed through
    /// the chats' early-echo path, so the turn that carries it goes on.
    var uploads: ChatUploads {
        ChatUploads { [weak self] payload, _ in
            guard let self else { throw ChatUploadUnavailable() }
            var echo = payload
            echo.status = .applied
            let id = take()
            echo.attachmentID = id
            files[id] = ChatFeed.Attachment(id: id, name: payload.name, mime: payload.mime, size: payload.size)
            center?.sending.receiveUpload(echo)
        }
    }

    /// The chats' sender in the demo: the action is queued as on a linked phone, then this hub answers it.
    func sender(outbox: ActionOutbox) -> ChatSender {
        ChatSender { [weak self] kind, entity, params in
            let id = try await outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
            self?.enqueueAnswer(id: id, kind: kind, params: params, outbox: outbox)
            return id
        }
    }

    private func enqueueAnswer(
        id: String, kind: ActionKind, params: [String: JSONValue], outbox: ActionOutbox
    ) {
        let previous = tail
        tail = Task { [weak self, hydrate] in
            await previous?.value
            await self?.answer(id: id, kind: kind, params: params, outbox: outbox, hydrate: hydrate)
        }
    }

    /// One action's answer: the records, then the echo.
    func answer(
        id: String, kind: ActionKind, params: [String: JSONValue], outbox: ActionOutbox, hydrate: @Sendable () async -> Void
    ) async {
        let before = (conversations, listPayload)
        guard let reply = respond(kind: kind, params: params) else { return }
        var echo = ActionRequestPayload(id: id, kind: kind, entityID: nil, params: params, createdAt: now())
        do {
            if reply.refused { throw Refused() }
            if !reply.records.isEmpty {
                // The delete goes first: a failure between the two leaves the chat listed, and its next open rebuilds the feed.
                if !reply.deleted.isEmpty { try await transport.delete(recordNames: reply.deleted, in: .data) }
                try await transport.save(reply.records)
                await hydrate()
            }
            echo.status = .applied
            echo.result = reply.result
        } catch {
            Self.logger.error("demo chat answer not saved: \(String(describing: type(of: error)), privacy: .public)")
            (conversations, listPayload) = before
            echo.status = .failed
            echo.reason = reply.reason
            echo.errorMessage = ChatSendCoordinator.couldNotSend
        }
        do {
            try await outbox.applyEcho(echo)
        } catch {
            Self.logger.error("demo chat echo not applied: \(String(describing: type(of: error)), privacy: .public)")
        }
    }

    struct Reply {
        var records: [CloudRecord] = []
        /// Record names that go: a deleted chat's feed, so a chat opened from a stale search hit ends as gone.
        var deleted: [String] = []
        var result: [String: JSONValue]?
        /// The action names a chat the demo does not have, or its params do not read: it echoes failed.
        var refused = false

        var reason: ActionReason?
        /// Params the demo cannot read or act on.
        static let refusal = Self(refused: true, reason: .invalidParams)
        /// A chat or a message the demo does not have: for a chat, the screen says it is gone at once (`RelayChatClient`'s not_found).
        static let gone = Self(refused: true, reason: .notFound)
    }

    private struct Refused: Error {}

    /// The records and the result for one action, the state already changed; nil for a kind the demo does not answer.
    func respond(kind: ActionKind, params: [String: JSONValue]) -> Reply? {
        do {
            switch kind {
            case .chatFeedRequest:
                let request = try ChatFeedRequestParams(wireParams: params)
                // Id 0 asks for the list again (the error state's Retry).
                guard request.conversationID != 0 else { return Reply(records: [try listRecord()]) }
                guard conversations[request.conversationID] != nil else { return .gone }
                return Reply(records: try feedRecords(request.conversationID))
            case .chatNew:
                return try newChat(try ChatNewParams(wireParams: params))
            case .chatTurn:
                return try turn(try ChatTurnParams(wireParams: params))
            case .chatCancel:
                return try stop(try ChatCancelParams(wireParams: params).conversationID)
            case .chatRead:
                let read = try ChatReadParams(wireParams: params)
                updateListEntry(read.conversationID) { entry in
                    entry["state"] = "read"
                    entry["lease_owner"] = nil
                }
                return Reply(records: [try listRecord()])
            case .chatManage:
                return try manage(try ChatManageParams(wireParams: params))
            case .chatSearch:
                return Reply(records: [try searchRecord(try ChatSearchParams(wireParams: params).query)])
            case .chatEntitySearch:
                return Reply(result: ["hits": .array([])])
            case .chatSkillsList:
                return Reply(result: ["skills": .array([])])
            case .chatBranchSelect:
                return try selectVersion(try ChatBranchSelectParams(wireParams: params).messageID)
            case .chatPage:
                return Reply()
            default:
                // A chat kind the demo has no answer for (the Tune kinds): refused, so its send ends instead of waiting.
                return ChatsCenter.chatKinds.contains(kind) ? .refusal : nil
            }
        } catch {
            Self.logger.error("demo chat action not read: \(String(describing: type(of: error)), privacy: .public)")
            return .refusal
        }
    }

    // MARK: - Operations

    private func newChat(_ params: ChatNewParams) throws -> Reply {
        let id = take()
        // The demo has one project.
        let project = params.projectID == DemoSeed.Chat.projectID ? Self.seedProject : nil
        var conversation = Conversation(id: id, title: "New chat", project: project, untitled: true)
        conversation.take(params.routing)
        conversations[id] = conversation
        upsertListEntry(id) { entry in
            entry["title"] = "New chat"
            entry["project"] = project.map(Self.projectPayload)
            entry["state"] = "read"
        }
        return Reply(records: try feedRecords(id) + [try listRecord()], result: ["conversation_id": .integer(id)])
    }

    private func turn(_ params: ChatTurnParams) throws -> Reply {
        guard var conversation = conversations[params.conversationID] else { return .gone }
        // The message named went meanwhile (an earlier regenerate dropped it): refused, no other message is touched.
        if params.mode != .send, let target = params.messageID, !conversation.messages.contains(where: { $0.id == target }) {
            return .gone
        }
        let stamp = now()
        let userID: Int64
        switch params.mode {
        case .regenerate, .retry, .continue:
            // The answer asked for (the last one when none is named) and everything after it go.
            if let asked = params.messageID, let index = conversation.messages.firstIndex(where: { $0.id == asked }) {
                conversation.messages.removeSubrange(index...)
            } else if conversation.messages.last?.role == "assistant" {
                conversation.messages.removeLast()
            }
            userID = conversation.messages.last { $0.role == "user" }?.id ?? take()
        case .edit, .send:
            if params.mode == .edit, let edited = params.messageID,
               let index = conversation.messages.firstIndex(where: { $0.id == edited }) {
                conversation.messages.removeSubrange(index...)
            }
            userID = take()
            conversation.messages.append(Message(
                id: userID, role: "user", text: params.text, createdAt: stamp, attachments: params.attachmentIDs.compactMap { files[$0] }
            ))
            if conversation.untitled { conversation.title = String(params.text.prefix(40)) }
            conversation.untitled = false
        }
        conversation.take(params.routing)
        let assistantID = take()
        conversation.messages.append(Message(id: assistantID, role: "assistant", text: Self.demoAnswer, createdAt: stamp))
        conversation.turnID = nil
        conversations[params.conversationID] = conversation
        let title = conversation.title
        upsertListEntry(params.conversationID) { entry in
            entry["title"] = title
            entry["state"] = "read"
            entry["updated_at"] = Self.seconds(stamp)
            entry["last_line"] = Self.lastLine(Self.demoAnswer)
            entry["lease_owner"] = nil
        }
        let turnID = "demo-turn-\(assistantID)"
        return Reply(
            records: try feedRecords(params.conversationID) + [try listRecord()],
            result: ["user_message_id": .integer(userID), "assistant_message_id": .integer(assistantID), "turn_id": .string(turnID)]
        )
    }

    /// Stop: a waiting turn ends, its approvals unanswered (nothing was done), its answer says so.
    private func stop(_ id: Int64) throws -> Reply {
        guard var conversation = conversations[id] else { return .gone }
        guard conversation.turnID != nil else { return Reply(records: try feedRecords(id)) }
        for index in conversation.actions.indices where conversation.actions[index].status == "pending" {
            conversation.actions[index].status = "rejected"
        }
        if let last = conversation.messages.indices.last, conversation.messages[last].role == "assistant" {
            conversation.messages[last].text = Self.stoppedAnswer
            conversation.messages[last].status = "complete"
        }
        conversation.turnID = nil
        conversations[id] = conversation
        upsertListEntry(id) { entry in
            entry["state"] = "read"
            entry["last_line"] = Self.lastLine(Self.stoppedAnswer)
            entry["lease_owner"] = nil
        }
        return Reply(records: try feedRecords(id) + [try listRecord()])
    }

    private func manage(_ params: ChatManageParams) throws -> Reply {
        let id = params.conversationID
        switch params.op {
        case .pin: updateListEntry(id) { $0["pinned"] = true }
        case .unpin: updateListEntry(id) { $0["pinned"] = false }
        case .rename:
            guard let title = params.title else { return .refusal }
            conversations[id]?.title = title
            conversations[id]?.untitled = false
            updateListEntry(id) { $0["title"] = title }
            return Reply(records: try feedRecords(id) + [try listRecord()])
        case .delete:
            conversations[id] = nil
            var entries = listEntries
            entries.removeAll { Self.entryID($0) == id }
            listPayload["conversations"] = entries
            return Reply(records: [try listRecord()], deleted: [ChatFeed.recordName(conversationID: id)])
        default:
            // A move between projects and the rest change nothing the demo shows.
            return Reply()
        }
        return Reply(records: [try listRecord()])
    }

    /// Puts another version of a reply on screen. What follows it stays: the demo keeps one branch.
    private func selectVersion(_ messageID: Int64) throws -> Reply {
        for (id, var conversation) in conversations {
            for index in conversation.messages.indices {
                var shown = conversation.messages[index]
                if shown.id == messageID { return Reply(records: try feedRecords(id)) }
                var others = shown.otherVersions
                guard let other = others.firstIndex(where: { $0.id == messageID }) else { continue }
                var chosen = others.remove(at: other)
                shown.otherVersions = []
                chosen.otherVersions = others + [shown]
                conversation.messages[index] = chosen
                conversations[id] = conversation
                return Reply(records: try feedRecords(id))
            }
        }
        // As the Mac: a message that went is not_found; an id that names none is bad params.
        return messageID > 0 ? .gone : .refusal
    }

    // MARK: - Records

    /// The conversation's feed record.
    private func feedRecords(_ id: Int64) throws -> [CloudRecord] {
        guard let conversation = conversations[id] else { return [] }
        let payload = try JSONSerialization.data(withJSONObject: Self.feedPayload(conversation), options: [.sortedKeys])
        return [CloudRecordFactory.record(for: SliceRecord(kind: .chatFeed, id: "\(id)", modifiedAt: now(), payload: payload))]
    }

    private func listRecord() throws -> CloudRecord {
        let payload = try JSONSerialization.data(withJSONObject: listPayload, options: [.sortedKeys])
        return CloudRecordFactory.record(for: SliceRecord(kind: .chatList, id: ChatList.recordID, modifiedAt: now(), payload: payload))
    }

    /// The chats whose title or messages hold `query`, case aside.
    private func searchRecord(_ query: String) throws -> CloudRecord {
        let needle = query.lowercased()
        let hits: [[String: Any]] = conversations.values
            .filter { conversation in
                !needle.isEmpty && (conversation.title.lowercased().contains(needle)
                    || conversation.messages.contains { $0.text.lowercased().contains(needle) })
            }
            .sorted { $0.id < $1.id }
            .map { conversation in
                let message = conversation.messages.first { $0.text.lowercased().contains(needle) }
                return [
                    "conversation_id": conversation.id, "title": conversation.title,
                    "snippet": message.map { String($0.text.prefix(120)) } ?? conversation.title,
                    "date": Self.seconds(message?.createdAt ?? now())
                ].merging(message.map { ["message_id": $0.id] } ?? [:]) { first, _ in first }
            }
        let payload = try JSONSerialization.data(withJSONObject: ["query": query, "hits": hits], options: [.sortedKeys])
        let name = ChatSearch.recordName(query: query)
        let id = String(name.dropFirst(SliceKind.chatSearch.rawValue.count + 1))
        return CloudRecordFactory.record(for: SliceRecord(kind: .chatSearch, id: id, modifiedAt: now(), payload: payload))
    }

    static func feedPayload(_ conversation: Conversation) -> [String: Any] {
        var routing: [String: Any] = ["mode": conversation.routing.mode]
        routing["provider"] = conversation.routing.provider
        routing["model"] = conversation.routing.model
        var head: [String: Any] = [
            "id": conversation.id, "title": conversation.title, "routing": routing,
            "actual_provider": conversation.actualProvider, "actual_model": conversation.actualModel
        ]
        if let project = conversation.project { head["project"] = projectPayload(project) }
        if let turnID = conversation.turnID { head["lease"] = ["owner": "hub", "turn_id": turnID] }
        return [
            "conversation": head,
            "messages": conversation.messages.map(messagePayload),
            "actions": conversation.actions.map { action in
                [
                    "id": action.id, "tool": action.tool, "title": action.title, "args_display": action.argsDisplay,
                    "args_sha256": "demo-\(action.id)", "status": action.status, "external": true,
                    "turn_id": conversation.turnID ?? "demo", "args_complete": true
                ] as [String: Any]
            },
            "artifacts": conversation.artifacts
        ]
    }

    private static func messagePayload(_ message: Message) -> [String: Any] {
        var payload: [String: Any] = [
            "id": message.id, "role": message.role, "text": message.text, "status": message.status,
            "created_at": seconds(message.createdAt),
            "attachments": message.attachments.map { ["id": $0.id, "name": $0.name, "mime": $0.mime, "size": $0.size] },
            "edited_artifacts": message.editedArtifacts
        ]
        payload["error_code"] = message.errorCode
        payload["error_message"] = message.errorMessage
        payload["parts"] = message.parts
        if !message.otherVersions.isEmpty {
            let ids = ([message.id] + message.otherVersions.map(\.id)).sorted()
            let index = (ids.firstIndex(of: message.id) ?? 0) + 1
            payload["siblings"] = ["index": index, "count": ids.count, "ids": ids] as [String: Any]
        }
        return payload
    }

    private static let seedProject = ChatList.Project(id: DemoSeed.Chat.projectID, name: DemoSeed.Chat.projectName)

    private static func projectPayload(_ project: ChatList.Project) -> [String: Any] {
        ["id": project.id, "name": project.name]
    }

    // MARK: - The list

    private var listEntries: [[String: Any]] { listPayload["conversations"] as? [[String: Any]] ?? [] }

    private static func entryID(_ entry: [String: Any]) -> Int64? {
        (entry["id"] as? Int).map(Int64.init) ?? entry["id"] as? Int64
    }

    private func updateListEntry(_ id: Int64, _ change: (inout [String: Any]) -> Void) {
        var entries = listEntries
        guard let index = entries.firstIndex(where: { Self.entryID($0) == id }) else { return }
        change(&entries[index])
        listPayload["conversations"] = entries
    }

    /// Changes the chat's entry, or adds it at the top for a new chat.
    private func upsertListEntry(_ id: Int64, _ change: (inout [String: Any]) -> Void) {
        var entries = listEntries
        if let index = entries.firstIndex(where: { Self.entryID($0) == id }) {
            change(&entries[index])
        } else {
            var entry: [String: Any] = ["id": id, "updated_at": Self.seconds(now()), "state": "read"]
            change(&entry)
            entries.insert(entry, at: 0)
        }
        listPayload["conversations"] = entries
    }

    private func take() -> Int64 {
        nextID += 1
        return nextID
    }

    /// The list's line for an answer, as the hub takes it (`chatengine.chatPreview` and its 120-character cut): the first
    /// line with text, without a heading's marks. The first lines of the demo's answers hold no other Markdown.
    nonisolated static func lastLine(_ answer: String) -> String {
        let line = answer.components(separatedBy: "\n").lazy
            .map { $0.trimmingCharacters(in: .whitespaces).replacingOccurrences(of: "^#{1,6} +", with: "", options: .regularExpression) }
            .first { !$0.isEmpty } ?? ""
        return line.count <= 120 ? line : line.prefix(119) + "…"
    }

    private static func seconds(_ date: Date) -> Int { Int(date.timeIntervalSince1970) }
}

// MARK: - The seed

extension DemoChatHub {
    /// The demo list's chats as their feeds open: the same conversations the list names, neutral samples only.
    static func seedConversations(now: Date) -> [Int64: Conversation] {
        typealias Feeds = DemoSeed.Chat.Feeds
        let at = { (offset: TimeInterval) in now.addingTimeInterval(-offset) }
        var all: [Int64: Conversation] = [:]
        all[Feeds.release] = Conversation(
            id: Feeds.release, title: "Release checklist",
            messages: [
                Message(id: 101, role: "user", text: "Post the checklist to #release and move PROJ-12 to Done", createdAt: at(180)),
                Message(id: 102, role: "assistant", text: "Ready to post the checklist.", status: "partial", createdAt: at(120))
            ],
            actions: [
                Action(id: 31, tool: "send_slack_message", title: "Send Slack message",
                       argsDisplay: ##"{"channel": "#release", "text": "Release 1.4 checklist: notes, tag, store review"}"##),
                Action(id: 32, tool: "transition_jira_issue", title: "Move PROJ-12 to Done",
                       argsDisplay: #"{"key": "PROJ-12", "status": "Done"}"#)
            ],
            turnID: "demo-turn-release"
        )
        all[Feeds.roadmap] = Conversation(id: Feeds.roadmap, title: "Q3 roadmap summary", messages: [
            Message(id: 201, role: "user", text: "Summarise the Q3 roadmap threads and what is still open", createdAt: at(60)),
            Message(id: 202, role: "assistant", text: Feeds.roadmapAnswer, createdAt: at(10))
        ])
        all[Feeds.billing] = Conversation(id: Feeds.billing, title: "Who owns the billing API?", messages: [
            Message(id: 301, role: "user", text: "Who owns the billing API?", createdAt: at(15 * 60)),
            Message(id: 302, role: "assistant", text: Feeds.billingAnswer, createdAt: at(14 * 60))
        ], project: seedProject)
        all[Feeds.vendor] = Conversation(
            id: Feeds.vendor, title: "Draft reply to the vendor",
            messages: [
                Message(id: 401, role: "user", text: "Draft a polite reply declining the renewal", createdAt: at(3_700)),
                Message(id: 402, role: "assistant", text: Feeds.vendorReply, createdAt: at(3_600))
            ],
            artifacts: [[
                "key": "reply-to-vendor", "kind": "email", "title": "Reply to vendor", "version": 1,
                "content": "Hello, thank you for the offer. We have decided not to renew this year, and we will reach out if that changes."
            ]]
        )
        all[Feeds.meeting] = Conversation(id: Feeds.meeting, title: "Meeting prep for Thursday", messages: [
            Message(id: 501, role: "user", text: "What should I prepare for Thursday's planning meeting?", createdAt: at(4 * 86_400 + 120)),
            Message(id: 502, role: "assistant", text: "Bring the Q3 roadmap status and the hiring plan; the agenda has both.",
                    createdAt: at(4 * 86_400 + 60)),
            Message(id: 503, role: "user", text: "and the open risks?", createdAt: at(4 * 86_400 + 30)),
            Message(id: 504, role: "assistant", text: Feeds.risksAnswer, createdAt: at(4 * 86_400))
        ])
        all[Feeds.notes] = releaseNotes(now: now)
        for (offset, title) in DemoSeed.Chat.olderTitles.enumerated() {
            let id = Int64(100 + offset)
            let day = at(Double(9 + offset * 3) * 86_400)
            all[id] = Conversation(id: id, title: title, messages: [
                Message(id: id * 10 + 1, role: "user", text: title, createdAt: day),
                Message(id: id * 10 + 2, role: "assistant", text: "Done", createdAt: day)
            ])
        }
        return all
    }

    /// "Release notes": every piece of the chat screen in one place, neutral samples only.
    static func releaseNotes(now: Date) -> Conversation {
        let at = { (offset: TimeInterval) in now.addingTimeInterval(-offset) }
        let ask = { (id: Int64, text: String, offset: TimeInterval) in
            Message(id: id, role: "user", text: text, createdAt: at(offset))
        }
        let reply = { (id: Int64, text: String, offset: TimeInterval) in
            Message(id: id, role: "assistant", text: text, createdAt: at(offset))
        }
        var draft = reply(603, DemoSeed.Chat.ReleaseNotes.draft, 780)
        draft.otherVersions = [reply(602, DemoSeed.Chat.ReleaseNotes.longDraft, 790)]
        var edit = reply(605, "Added the sign-in fix under Fixes, as on [the release page](https://example.com/releases).", 710)
        edit.editedArtifacts = [["key": "release-notes", "kind": "document", "title": "Release 1.4 notes", "version": 2, "passages": 1]]
        var failed = reply(611, "", 470)
        failed.status = "error"
        failed.errorCode = "provider_unavailable"
        failed.errorMessage = "The demo pretends the provider stopped here."
        var denied = reply(613, DemoSeed.Chat.ReleaseNotes.notPosted, 410)
        denied.parts = DemoSeed.Chat.ReleaseNotes.failedPostParts
        return Conversation(
            id: DemoSeed.Chat.Feeds.notes, title: "Release notes",
            messages: [
                ask(601, "Draft the release notes for version 1.4", 800), draft,
                ask(604, "Add the sign-in fix to the notes", 720), edit,
                ask(606, "Compare the last three releases", 660), reply(607, DemoSeed.Chat.ReleaseNotes.comparison, 650),
                ask(608, "Walk me through the whole release", 560), reply(609, DemoSeed.Chat.ReleaseNotes.walkthrough, 540),
                ask(610, "Post the summary to #release", 480), failed,
                ask(612, "Try again", 420), denied,
                ask(614, "Who still has to sign off?", 310), reply(615, DemoSeed.Chat.ReleaseNotes.signOff, 300)
            ],
            artifacts: [[
                "key": "release-notes", "kind": "document", "title": "Release 1.4 notes", "version": 2,
                "content": DemoSeed.Chat.ReleaseNotes.notes
            ]]
        )
    }
}
