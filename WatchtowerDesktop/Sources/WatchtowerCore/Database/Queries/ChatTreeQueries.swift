import Foundation
import GRDB

/// The main chat's branch-aware message access (spec §2.3). Discuss chats
/// keep using `ChatMessageQueries` (linear, no leaf) — a conversation whose
/// leaf is NULL reads in id order here too, the same fallback Go's
/// `ActiveChatPath` applies.
package enum ChatTreeQueries {

    package static func thread(_ db: Database, conversationID: Int64) throws -> [ChatThreadItem] {
        let all = try allMessages(db, conversationID: conversationID)
        let resolved = try resolvePath(db, conversationID: conversationID, all: all)
        let steps = try ChatStepQueries.fetch(db, messageIDs: resolved.path.map(\.id))
        let attachments = try ChatAttachmentQueries.fetchByMessages(db, messageIDs: resolved.path.map(\.id))
        return resolved.path.map { message in
            // Without a leaf there are no branches (legacy / never-branched chat).
            let sibs = resolved.tree.map { $0.siblings(of: message.id) } ?? [message.id]
            return ChatThreadItem(
                message: message,
                steps: steps[message.id] ?? [],
                siblingIndex: (sibs.firstIndex(of: message.id) ?? 0) + 1,
                siblingCount: max(sibs.count, 1),
                attachments: attachments[message.id] ?? []
            )
        }
    }

    /// A Watchman goal chat's thread (#3014 D6b): Go's effective path (`db.ChatPathTx`), the rows its replays read.
    /// The base is the leaf when it names a row of the chat, else the newest linked row (a clear, the retention
    /// sweep); rows with no parent newer than the base, every linked row and `tail_floor` are an older binary's
    /// unlinked tail and read as chained under the base in id order. Each row on the base's chain carries its
    /// siblings (ids too, for ‹ and ›); a tail row has none.
    package static func branchThread(_ db: Database, conversationID: Int64) throws -> [ChatThreadItem] {
        try branchRead(db, conversationID: conversationID).thread
    }

    /// `branchThread` plus every reply of the chat, on any branch, from the same read: the CLI's Retry rule
    /// (`--expect-reply`) compares against the newest reply of the whole chat, not of the path shown.
    package static func branchRead(_ db: Database, conversationID: Int64) throws -> ChatBranchRead {
        let all = try allMessages(db, conversationID: conversationID)
        let row = try Row.fetchOne(
            db, sql: "SELECT active_leaf_message_id, tail_floor FROM chat_conversations WHERE id = ?",
            arguments: [conversationID])
        let leaf: Int64? = row?["active_leaf_message_id"]
        let floor: Int64 = row?["tail_floor"] ?? 0
        let known = Set(all.map(\.id))
        let linked = all.filter { $0.parentID != nil }.map(\.id).max() ?? 0
        let base = leaf.flatMap { known.contains($0) ? $0 : nil } ?? linked
        let tailAbove = max(base, linked, floor)
        let isTail = { (m: ChatMessageRecord) in m.parentID == nil && m.id > tailAbove }
        let tree = ChatTree(nodes: all.filter { !isTail($0) }.map(node))
        let byID = Dictionary(uniqueKeysWithValues: all.map { ($0.id, $0) })
        let chain = base == 0 ? [] : tree.path(toLeaf: base).compactMap { byID[$0] }
        let tail = all.filter(isTail)
        let path = chain + tail
        let steps = try ChatStepQueries.fetch(db, messageIDs: path.map(\.id))
        let attachments = try ChatAttachmentQueries.fetchByMessages(db, messageIDs: path.map(\.id))
        let onChain = Set(chain.map(\.id))
        let thread = path.map { message in
            let sibs = onChain.contains(message.id) ? tree.siblings(of: message.id) : [message.id]
            return ChatThreadItem(
                message: message,
                steps: steps[message.id] ?? [],
                siblingIndex: (sibs.firstIndex(of: message.id) ?? 0) + 1,
                siblingCount: max(sibs.count, 1),
                attachments: attachments[message.id] ?? [],
                siblingIDs: sibs.count > 1 ? sibs : []
            )
        }
        return ChatBranchRead(thread: thread, replies: all.filter(\.isAssistant))
    }

    // MARK: - Private

    package static func allMessages(_ db: Database, conversationID: Int64) throws -> [ChatMessageRecord] {
        try ChatMessageRecord.fetchAll(
            db, sql: "SELECT * FROM chat_messages WHERE conversation_id = ? ORDER BY id", arguments: [conversationID]
        )
    }

    package static func node(_ m: ChatMessageRecord) -> ChatTree.Node {
        ChatTree.Node(id: m.id, parentID: m.parentID)
    }

    package static func resolvePath(
        _ db: Database, conversationID: Int64, all: [ChatMessageRecord]
    ) throws -> (path: [ChatMessageRecord], tree: ChatTree?) {
        let leaf = try Int64.fetchOne(
            db, sql: "SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?", arguments: [conversationID]
        )
        guard let leaf else { return (all, nil) }
        let tree = ChatTree(nodes: all.map(node))
        let ids = tree.path(toLeaf: leaf)
        guard !ids.isEmpty else { return (all, nil) }
        let byID = Dictionary(uniqueKeysWithValues: all.map { ($0.id, $0) })
        return (ids.compactMap { byID[$0] }, tree)
    }
}

/// A branching chat's read: the active path (`thread`) and every reply of the chat on any branch (`replies`).
package struct ChatBranchRead: Sendable {
    package let thread: [ChatThreadItem]
    package let replies: [ChatMessageRecord]
}
