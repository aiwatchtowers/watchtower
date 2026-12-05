import Foundation
import GRDB
import WatchtowerCore

// MARK: - AskExplainSurface

/// The "Not clear?" chat about an owner ask (spec 2026-11-24 "The
/// assistant"), on the shared embedded chat component.
///
/// - A tool-mode chat on the `main` surface (chat workbench parity, spec
///   2026-12-03 §1, D2): the main chat's tool set with the ask item as its
///   context, every write a proposal the owner approves. A turn that reads
///   the folder on a provider without the chat gate (codex) sends no tool
///   mode (`ChatSurfaceSpec.turnToolMode`).
/// - One conversation per ask item (spec 2026-11-27 D3),
///   `context_type = 'owner_ask_explain'` and
///   `context_id = '<workbench>:<ask>:<item>'` (`AskExplainKey`), found or
///   created with Go's `chat.new` (`reuse: true`), so two windows opening
///   the same item get one conversation. A 0.29.5 whole-ask chat
///   (`'<workbench>:<ask>'`) is the chat of a single-item ask's item (D4,
///   `legacyConversationID`); nothing makes one any more.
/// - The config's provider at its strong tier, `--purpose ask.explain` for
///   the usage ledger. It reads the ask's folder (`readFolder`; `ai
///   query --read-folder`, read only) only when its capability row reads folders,
///   as `CodeQuestionSurface` does: `ai query` refuses the flag for a
///   provider without file tools (ollama), which then answers from the ask
///   alone (the prompt says so: "If you cannot…").
/// - The system prompt carries the ask as fenced data (`AskExplainPrompt`).
@MainActor
enum AskExplainSurface {
    /// The item's conversation, created on first use.
    nonisolated static func conversationID(
        ask: OwnerAsk, item: AskExplainItem, dbPool: DatabasePool, writes: ChatWrites
    ) async throws -> Int64 {
        try await DatabaseEmbeddedChatStore.conversationID(
            dbPool: dbPool, writes: writes, contextType: AskExplainKey.contextType,
            contextID: AskExplainKey.contextID(workbenchID: ask.projectID, askID: ask.id, item: item),
            title: AskExplainKey.title(askID: ask.id, item: item))
    }

    /// The ask's whole-ask chat from 0.29.5 (`'<workbench>:<ask>'`, spec D4),
    /// the newest if several: a read, nil when there is none.
    nonisolated static func legacyConversationID(_ db: Database, ask: OwnerAsk) throws -> Int64? {
        try ChatConversationQueries.fetchByContext(
            db, type: AskExplainKey.contextType,
            id: AskExplainKey.legacyContextID(workbenchID: ask.projectID, askID: ask.id))?.id
    }

    /// The folder the assistant reads for `ask` (multi-folder workbench):
    /// the folder its filing session was started in, else its document's
    /// folder (`doc_folder_id`), else the home folder. Only a live folder of
    /// the ask's own workbench counts — a removed folder, or one that moved to
    /// another bench, falls back to the home folder. A session being deleted
    /// (PROJ-17) counts as gone: one marked for its cleanup, and one still
    /// in its delete's Undo window (`hiddenSessions`, not written yet). Undo
    /// brings it back: the next open reads its folder again. Read at each open.
    nonisolated static func readFolder(
        _ db: Database, ask: OwnerAsk, homeFolder: String, hiddenSessions: Set<Int64> = []
    ) throws -> String {
        let liveSession = ask.sessionID.flatMap { hiddenSessions.contains($0) ? nil : $0 }
        let sessionFolderID = try liveSession.flatMap {
            try Int64.fetchOne(db, sql: """
                SELECT workbench_folder_id FROM terminal_sessions
                WHERE id = ? AND delete_requested_at IS NULL
                """, arguments: [$0])
        }
        let live = try WorkbenchFolderQueries.folders(db, workbenchID: ask.projectID, withRemoved: false)
        for id in [sessionFolderID, ask.docFolderID].compactMap({ $0 }) {
            if let folder = live.first(where: { $0.id == id }) { return folder.folderPath }
        }
        return homeFolder
    }

    /// `contextID`: the conversation's own context id — the item's, or
    /// `'<workbench>:<ask>'` for a reused legacy chat (its drafts keep their key).
    static func spec(
        ask: OwnerAsk,
        item: AskExplainItem,
        contextID: String,
        conversationID: Int64,
        folder: String,
        target: (title: String, intent: String)?,
        configProvider: @escaping @MainActor () -> String? = { ConfigService().aiProvider },
        catalog: AIModelCatalog = .shared
    ) -> ChatSurfaceSpec {
        // Read when each turn starts: the provider the turn runs on decides.
        let runOptions = { @MainActor () -> ChatRunOptions in
            let provider = AIProvider.fromConfig(configProvider())
            let reads = !folder.isEmpty && catalog.capabilities(for: provider.rawValue).readsFolder
            return ChatRunOptions(readFolder: reads ? folder : nil, purpose: AskExplainKey.purpose)
        }
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: AskExplainKey.contextType, contextID: contextID,
                                 conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: .actions(surface: "main"),
            ownerInstructions: true,
            systemPrompt: { AskExplainPrompt.system(ask: ask, item: item, target: target) },
            systemPromptWithTools: { AskExplainPrompt.system(ask: ask, item: item, target: target, hasToolMode: true) },
            // The chat gate is read from the catalog the folder access is.
            catalog: catalog,
            // The chat draws its approval cards under each reply (#2595: a built-in call it holds).
            feedDrawsActionCards: true,
            emptyHint: AskExplainCopy.emptyHint,
            runOptions: runOptions
        )
    }
}
