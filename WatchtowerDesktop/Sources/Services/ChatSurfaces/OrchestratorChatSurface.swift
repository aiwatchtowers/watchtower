import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

/// The project console's chat (spec 2026-12-09 §4.2, §6.1): one
/// conversation per workbench (`context_type` `orchestrator`, `context_id`
/// the workbench id). Go composes every turn (`ai query --compose
/// orchestrator`): the brief, the replay and the system prompt; the Mac
/// sends the owner's text and the draft's file ids (`--attachment`, a message
/// of files only included, #3014), with `--turn-origin mac` (every write tool;
/// absence never means the Mac). The feed draws the action lines and Confirm
/// cards itself, so the engine draws none.
enum OrchestratorChatSurface {
    static let contextType = OrchestratorFeedQueries.contextType
    static let surface = AgentSurface.orchestrator.rawValue
    static let purpose = "orchestrator.chat"
    static let turnOriginArgs = ["--turn-origin", "mac"]

    static func key(workbenchID: Int64, conversationID: Int64) -> EmbeddedChatKey {
        EmbeddedChatKey(contextType: contextType, contextID: String(workbenchID), conversationID: conversationID)
    }

    @MainActor static func spec(workbenchID: Int64, conversationID: Int64) -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: key(workbenchID: workbenchID, conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: .actions(surface: surface),
            ownerInstructions: true,
            systemPrompt: { "" },
            historyInPrompt: false,
            compose: contextType,
            composeArgs: turnOriginArgs,
            emptyHint: OrchestratorFeedViewModel.composerPlaceholder,
            starterPrompts: [],
            runOptions: runOptions,
            attachments: true,
            filesNeedText: false,
            quotes: true
        )
    }

    @MainActor static func runOptions() -> ChatRunOptions {
        ChatRunOptions(purpose: purpose)
    }
}

extension OrchestratorChatSurface {
    /// The workbench's console conversation: the stored one, else a new row
    /// through the tower (`chat.new`, context `orchestrator`/<workbench id>).
    static func conversation(pool: DatabasePool, writes: ChatWrites, workbenchID: Int64) async throws -> Int64 {
        if let id = try await pool.read({ try OrchestratorFeedQueries.conversationID($0, workbenchID: workbenchID) }) {
            return id
        }
        let created: ChatNewResponse = try await writes.perform(.chatNew) {
            ChatNewRequest(requestID: $0, context: ChatContext(type: contextType, id: String(workbenchID)))
        }
        return created.conversationID
    }
}
