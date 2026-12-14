import Foundation
import GRDB
import WatchtowerCore

// MARK: - SessionDecisionDiscussSurface

/// The Discuss chat on one session decision (board #2640), on the shared
/// embedded chat component, modelled on the ask "Not clear?" chat
/// (`AskExplainSurface`).
///
/// - Draft-only (review-rules "The assistant & chat contracts", AGENT-04):
///   no tool mode; the assistant explains and never changes anything.
/// - One conversation per decision, `context_type = 'session_decision_discuss'`
///   and `context_id = '<workbench>:<decision>'` (`SessionDecisionDiscussKey`),
///   found or created with Go's `chat.new` (`reuse: true`), which refuses
///   it for a workbench that is gone.
/// - The config's provider at its strong tier, `--purpose decision.discuss`
///   for the usage ledger. It reads the decision's folder (`readFolder`,
///   read only) only when the provider's capability row reads folders.
/// - The system prompt carries the decision, its ask and its target as
///   fenced data (`SessionDecisionDiscussPrompt`).
@MainActor
enum SessionDecisionDiscussSurface {
    /// The decision's conversation, created on first use.
    nonisolated static func conversationID(
        decision: SessionDecision, dbPool: DatabasePool, writes: ChatWrites
    ) async throws -> Int64 {
        try await DatabaseEmbeddedChatStore.conversationID(
            dbPool: dbPool, writes: writes, contextType: SessionDecisionDiscussKey.contextType,
            contextID: SessionDecisionDiscussKey.contextID(workbenchID: decision.workbenchID, decisionID: decision.id),
            title: SessionDecisionDiscussCopy.label(decisionID: decision.id))
    }

    /// The folder the assistant reads for `decision`: the folder its session
    /// was started in, else the workbench's first live folder; nil when the
    /// workbench has none (a legacy bench whose only folder row 00209 marked
    /// removed, its path owned by another bench): the assistant then answers
    /// from the decision alone, never from a path another workbench owns.
    /// Only a live folder of the decision's own workbench counts. A session
    /// being deleted (PROJ-17) counts as gone: one marked for its cleanup,
    /// and one in its delete's Undo window (`hiddenSessions`). Read at each open.
    nonisolated static func readFolder(
        _ db: Database, decision: SessionDecision, hiddenSessions: Set<Int64> = []
    ) throws -> String? {
        let liveSession = decision.sessionID.flatMap { hiddenSessions.contains($0) ? nil : $0 }
        let sessionFolderID = try liveSession.flatMap {
            try Int64.fetchOne(db, sql: """
                SELECT workbench_folder_id FROM terminal_sessions
                WHERE id = ? AND delete_requested_at IS NULL
                """, arguments: [$0])
        }
        let live = try WorkbenchFolderQueries.folders(db, workbenchID: decision.workbenchID, withRemoved: false)
        if let sessionFolderID, let folder = live.first(where: { $0.id == sessionFolderID }) {
            return folder.folderPath
        }
        return live.first?.folderPath
    }

    static func spec(
        decision: SessionDecision,
        ask: OwnerAsk?,
        target: (title: String, intent: String)?,
        conversationID: Int64,
        folder: String?,
        configProvider: @escaping @MainActor () -> String? = { ConfigService().aiProvider },
        catalog: AIModelCatalog = .shared
    ) -> ChatSurfaceSpec {
        // Read when each turn starts: the provider the turn runs on decides.
        let runOptions = { @MainActor () -> ChatRunOptions in
            let provider = AIProvider.fromConfig(configProvider())
            let reads = folder?.isEmpty == false && catalog.capabilities(for: provider.rawValue).readsFolder
            return ChatRunOptions(readFolder: reads ? folder : nil, purpose: SessionDecisionDiscussKey.purpose)
        }
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(
                contextType: SessionDecisionDiscussKey.contextType,
                contextID: SessionDecisionDiscussKey.contextID(workbenchID: decision.workbenchID, decisionID: decision.id),
                conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: .draftOnly,
            ownerInstructions: true,
            systemPrompt: { SessionDecisionDiscussPrompt.system(decision: decision, ask: ask, target: target) },
            emptyHint: SessionDecisionDiscussCopy.emptyHint,
            runOptions: runOptions
        )
    }
}
