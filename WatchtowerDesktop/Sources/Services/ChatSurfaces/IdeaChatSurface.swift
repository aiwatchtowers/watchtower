import Foundation
import GRDB
import WatchtowerCore

// MARK: - IdeaChatSurface

/// The "Discuss with assistant" chat of one idea, decision or note
/// (`chat_conversations.context_type = "idea"`), on the shared embedded chat
/// component. A tool-mode chat on the `main` surface (chat workbench parity,
/// spec 2026-12-03 §1, D2): the main chat's tool set with the idea as its
/// context, every write a proposal the owner approves. Kept lean — no MEMORY block: the idea's own
/// context (kind/status/title/essence/mentions) plus the owner's assistant
/// brief and style are enough for a discussion about one registry entry.
enum IdeaChatSurface {
    static let contextType = "idea"

    static let starterPrompts = [
        ChatStarterPrompt(title: "What are the risks?", text: "What are the risks of this?", sendsImmediately: true),
        ChatStarterPrompt(title: "Who else talked about it?", text: "Who else has talked about this, and what did they say?",
                          sendsImmediately: true),
        ChatStarterPrompt(title: "Make the case for it", text: "Make the strongest case for this.", sendsImmediately: true)
    ]

    /// The idea's conversation when it already has one (a read, at once).
    static func existingConversationID(for idea: Idea, dbPool: DatabasePool) throws -> Int64? {
        try DatabaseEmbeddedChatStore.existingConversationID(dbPool: dbPool, contextType: contextType,
                                                             contextID: String(idea.id))
    }

    /// The idea's conversation, created on first use (the title the old view
    /// model gave it, so existing history keeps opening).
    static func conversationID(for idea: Idea, dbPool: DatabasePool, writes: ChatWrites) async throws -> Int64 {
        try await DatabaseEmbeddedChatStore.conversationID(
            dbPool: dbPool, writes: writes, contextType: contextType, contextID: String(idea.id),
            title: "Idea: \(String(idea.title.prefix(60)))")
    }

    /// `mentions` are read when the closures run, so a later call with the
    /// loaded list refreshes the center's engine (`EmbeddedChatCenter.engine(for:)`).
    static func spec(idea: Idea, mentions: [IdeaMention], conversationID: Int64, dbPool: DatabasePool) -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: contextType, contextID: String(idea.id), conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: .actions(surface: "main"),
            ownerInstructions: true,
            systemPrompt: { buildSystemPrompt(idea: idea, mentions: mentions, dbPool: dbPool) },
            systemPromptWithTools: { buildSystemPrompt(idea: idea, mentions: mentions, dbPool: dbPool, hasToolMode: true) },
            // Every turn carries the system prompt (no session is resumed,
            // #604 G11), so the idea context is there.
            // The chat draws its approval cards under each reply (#2595: a built-in call it holds).
            feedDrawsActionCards: true,
            turnPrompt: { $0.text },
            emptyHint: "Ask me about this idea — I can pull related messages, people, and other ideas.",
            starterPrompts: starterPrompts
        )
    }

    /// Message count of the persisted conversation for an idea — cheap badge
    /// read for the collapsed Discuss header; 0 when no conversation.
    static func persistedMessageCount(_ db: Database, ideaID: Int) throws -> Int {
        guard let conv = try ChatConversationQueries.fetchByContext(
            db, type: contextType, id: String(ideaID)
        ) else { return 0 }
        return try Int.fetchOne(
            db,
            sql: "SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?",
            arguments: [conv.id]
        ) ?? 0
    }

    // MARK: - System prompt

    /// The `=== IDEA ===` block: kind/status/title/essence, plus a
    /// `=== MENTIONS ===` chronology (assistant chat mentions left out,
    /// `IdeaMention.isAgentVisible`). Also carried with the message on
    /// resumed sessions. A quote of a source kept on this Mac is left out:
    /// who said it, when and the ref stay.
    static func ideaContextBlock(_ idea: Idea, mentions: [IdeaMention], localOnly: LocalOnlySettings = .current()) -> String {
        var b = """
        === IDEA ===
        Kind: \(idea.kindRaw)  Status: \(idea.statusRaw)
        Title: \(idea.title)
        """
        if !idea.essence.isEmpty { b += "\nEssence: \(idea.essence)" }
        b += "\n\n=== MENTIONS ==="
        let mentions = mentions.filter(\.isAgentVisible)
        if mentions.isEmpty {
            b += "\n(none recorded)"
        }
        var hidden: [LocalOnlySettings.Source] = []
        for mention in mentions {
            let author = mention.author.isEmpty ? mention.sourceKind.rawValue : mention.author
            b += "\n- [\(author) at \(mention.saidAt)]"
            let hiding = localOnly.hiding(mention.rawOrigin)
            if hiding.isEmpty { b += " \(mention.quote)" }
            hidden += hiding
            b += " (ref: \(mention.ref))"
        }
        if !hidden.isEmpty { b += "\n" + LocalOnlySettings.notice(hidden) }
        return b
    }

    static func buildSystemPrompt(
        idea: Idea,
        mentions: [IdeaMention],
        dbPool: DatabasePool,
        skillsDir: String? = SkillsCatalog.defaultDir(),
        hasToolMode: Bool = false,
        localOnly: LocalOnlySettings = .current()
    ) -> String {
        let messagesTool = localOnly.covers(.slack)
            ? "" : "\n- list_messages — search/list the user's Slack messages by person, channel, and/or keyword."
        let brief = (try? dbPool.read { db in try SecretaryProfileQueries.fetch(db) }) ?? ""
        let style = (try? dbPool.read { db in try SecretaryProfileQueries.fetchStyle(db).text }) ?? ""
        let styleBlock = style.isEmpty ? "" : "\n\n=== OWNER'S COMMUNICATION STYLE ===\n\(style)"

        // Assistant skills: whether this surface lists them comes from its
        // context_type via SkillsCatalog.chatContextTypes, and the block is
        // nil when no enabled skill matches, so a workspace with no skills
        // keeps a byte-identical prompt.
        let skillsSuffix = SkillsCatalog.promptBlock(contextType: contextType, dir: skillsDir)
            .map { "\n\n" + $0 } ?? ""

        return """
        You are Watchtower, an AI assistant discussing ONE entry from the user's Ideas & Decisions registry \
        (an idea, decision, or note). Help them think it through — clarify the reasoning, surface risks, \
        or expand on it as asked.

        \(ideaContextBlock(idea, mentions: mentions, localOnly: localOnly))

        === WHO THE OWNER IS ===
        \(brief.isEmpty ? "(no brief provided)" : brief)\(styleBlock)

        === TOOLS (local Watchtower data — already connected; use them, never ask the user) ===
        You have read-only tools over the user's OWN local Watchtower database. \
        Use them to look things up instead of asking the user:
        - list_ideas / get_idea — the ideas/decisions/notes registry, including every mention across sources.
        - search_knowledge / get_knowledge_document — relevance search across Slack, mail, Jira, Confluence, calendar, \
        transcripts, recaps, digests, decisions and ideas; open a hit in full by its ref. Pass 2-5 queries: \
        key terms, synonyms, Russian and English variants, stems ending in * for Russian word forms.\(messagesTool)
        - get_person / list_people — people cards; get_target / list_tracks / list_digests / list_jira_issues — work context.
        Never ask for a database path, never ask the user to authorize Slack, and never use claude.ai connectors \
        (the Slack connector or any other) — the data is already local and these tools are already connected. \
        If a lookup returns nothing, say so plainly rather than blaming access.
        \(ChatPromptRules.sourcesRule(hasToolMode: hasToolMode))

        === RESPONSE STYLE ===
        - Match the user's language in conversation.
        - Be concise; this is a working discussion, not a report.
        """ + skillsSuffix + "\n\n" + ChatQuestionsContract.promptBlock
    }
}
