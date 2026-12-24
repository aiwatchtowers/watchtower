import Foundation
import GRDB
import WatchtowerCore

/// Assistant chat about ONE meeting recording
/// (`chat_conversations.context_type = "meeting"`), on the shared embedded
/// chat component. The context is the transcript + recap; the full
/// transcript text is reachable via the get_transcript MCP tool instead of
/// being inlined wholesale (hour-long transcripts would blow the interactive
/// CLI's ARG_MAX). A tool-mode chat on the `main` surface (chat workbench
/// parity, spec 2026-12-03 §1, D2): the main chat's tool set with the
/// meeting as its context, every write a proposal the owner approves.
enum MeetingChatSurface {
    static let contextType = "meeting"

    /// Characters of transcript inlined into the system prompt; the rest is
    /// fetched by the model on demand via get_transcript.
    static let transcriptExcerptLimit = 12_000

    static let starterPrompts = [
        ChatStarterPrompt(title: "What was decided?", text: "What was decided in this meeting?", sendsImmediately: true),
        ChatStarterPrompt(title: "List the action items", text: "List the action items with their owners.",
                          sendsImmediately: true),
        ChatStarterPrompt(title: "Draft a follow-up…", text: "Draft a follow-up message to ", sendsImmediately: false)
    ]

    /// The recording's conversation when it already has one (a read, at once).
    static func existingConversationID(transcriptID: Int64, dbPool: DatabasePool) throws -> Int64? {
        try DatabaseEmbeddedChatStore.existingConversationID(dbPool: dbPool, contextType: contextType,
                                                             contextID: String(transcriptID))
    }

    /// The recording's conversation, created on first use.
    static func conversationID(transcriptID: Int64, title: String, dbPool: DatabasePool, writes: ChatWrites) async throws -> Int64 {
        try await DatabaseEmbeddedChatStore.conversationID(
            dbPool: dbPool, writes: writes, contextType: contextType, contextID: String(transcriptID),
            title: "Meeting: \(String(title.prefix(60)))")
    }

    /// MEETPRIV-01: the recording turned private (the header toggle, or a
    /// reload that finds it private): its chat engines stop, so nothing more
    /// reaches the provider. The row on screen turns private FIRST: dropping
    /// an engine re-renders the Chat tab, which must not build a new engine
    /// from a non-private row (`spec` is nil only for a private one).
    @MainActor
    static func recordingTurnedPrivate(
        _ transcriptID: Int64,
        shownRow: inout MeetingTranscript?,
        chats: EmbeddedChatCenter
    ) {
        if shownRow?.id == transcriptID { shownRow?.isPrivate = true }
        chats.dropContext(type: contextType, id: String(transcriptID))
    }

    /// Built per render from the latest transcript and recap, so an edited
    /// transcript reaches the next first-turn prompt without a new engine.
    /// nil for a private recording (MEETPRIV-01): no chat is ever built that
    /// would send it to the provider.
    static func spec(
        transcript: MeetingTranscript,
        transcriptID: Int64,
        recapContent: MeetingRecap.Content?,
        conversationID: Int64,
        dbPool: DatabasePool
    ) -> ChatSurfaceSpec? {
        guard !transcript.isPrivate else { return nil }
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: contextType, contextID: String(transcriptID), conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: .actions(surface: "main"),
            ownerInstructions: true,
            systemPrompt: { buildSystemPrompt(transcript: transcript, recapContent: recapContent, dbPool: dbPool) },
            systemPromptWithTools: {
                buildSystemPrompt(transcript: transcript, recapContent: recapContent, dbPool: dbPool, hasToolMode: true)
            },
            // Every turn carries the system prompt (no session is resumed,
            // #604 G11), so the meeting context is there.
            // The chat draws its approval cards under each reply (#2595: a built-in call it holds).
            feedDrawsActionCards: true,
            turnPrompt: { $0.text },
            emptyHint: "Ask about this meeting — what was decided, who said what, or draft a follow-up.",
            starterPrompts: starterPrompts
        )
    }

    /// The recap the chat's prompt carries: the recording's recap row
    /// without one a private recording owns (MEETPRIV-02 — a public
    /// recording on the same event as a private one must not send the
    /// private one's recap), else the transcript's own `summary_json`. The
    /// Recap tab shows the unfiltered row; this is the provider's view.
    static func recapContent(
        _ db: Database,
        transcript: MeetingTranscript,
        transcriptID: Int64
    ) throws -> MeetingRecap.Content? {
        let recap = try MeetingRecapQueries.fetchForRecordingForAI(
            db, transcriptID: transcriptID, eventID: transcript.eventID)
        return recap?.recap.parsed ?? transcript.parsedSummary
    }

    // MARK: - System prompt

    /// The `=== MEETING RECORDING ===` block: transcript metadata + recap.
    /// Also carried with the message on resumed sessions. With Meetings kept on
    /// this Mac it says so in place of the hint to read the transcript.
    static func meetingContextBlock(
        _ transcript: MeetingTranscript, recapContent: MeetingRecap.Content?, localOnly: LocalOnlySettings = .current()
    ) -> String {
        let kept = localOnly.covers(.meetings)
        let readHint = kept ? "" : " (fetch the FULL text with the get_transcript tool)"
        var b = """
        === MEETING RECORDING ===
        Title: \(transcript.title)
        Recorded: \(transcript.createdAt)  Duration: \(transcript.durationSec)s
        Transcript id: \(transcript.id.map(String.init) ?? "?")\(readHint)
        """
        if let recap = recapContent {
            if !recap.summary.isEmpty { b += "\nRecap summary: \(recap.summary)" }
            if !recap.keyDecisions.isEmpty { b += "\nDecisions:\n- " + recap.keyDecisions.joined(separator: "\n- ") }
            if !recap.actionItems.isEmpty { b += "\nAction items:\n- " + recap.actionItems.joined(separator: "\n- ") }
            if !recap.openQuestions.isEmpty { b += "\nOpen questions:\n- " + recap.openQuestions.joined(separator: "\n- ") }
        }
        if kept { b += "\n" + LocalOnlySettings.notice([.meetings]) }
        return b
    }

    /// This meeting's subjects for the MEMORY block: the linked calendar
    /// event's attendees (Slack user id where already resolved via
    /// calendar_attendee_map, plus email always). An ad-hoc recording with no
    /// linked event (eventID == nil) or a since-deleted event yields an empty,
    /// clean subject list — not an error.
    static func meetingMemorySubjects(transcript: MeetingTranscript, dbPool: DatabasePool) -> [String] {
        guard let eventID = transcript.eventID else { return [] }
        let event = try? dbPool.read { db in
            try CalendarEvent.fetchOne(db, sql: "SELECT * FROM calendar_events WHERE id = ?", arguments: [eventID])
        }
        guard let event = event else { return [] }
        var subjects = Set<String>()
        for attendee in event.parsedAttendees {
            if !attendee.slackUserID.isEmpty { subjects.insert(attendee.slackUserID) }
            if !attendee.email.isEmpty { subjects.insert(attendee.email) }
        }
        return Array(subjects)
    }

    static func buildSystemPrompt(
        transcript: MeetingTranscript,
        recapContent: MeetingRecap.Content?,
        dbPool: DatabasePool,
        memoryChatEnabled: Bool = Constants.memorySurfacesChatEnabled(),
        memoryVaultDir: String? = Constants.memoryVaultDir(),
        skillsDir: String? = SkillsCatalog.defaultDir(),
        hasToolMode: Bool = false,
        localOnly: LocalOnlySettings = .current()
    ) -> String {
        // Meetings kept on this Mac: the recap speaks for the meeting, and no
        // line sends the assistant to the transcript.
        let readsTranscript = !localOnly.covers(.meetings)
        let excerptBlock = readsTranscript ? transcriptExcerpt(transcript) + "\n\n" : ""
        let transcriptTools = readsTranscript
            ? "\n- get_transcript / list_transcripts — the full transcript text of this and other recordings." : ""
        let quoteRule = readsTranscript
            ? "\n- Quote the transcript verbatim when the user asks \"what exactly was said\"." : ""
        let messagesTool = localOnly.covers(.slack) ? "" : "list_messages, "

        // memoryChatEnabled/memoryVaultDir default to the config-derived values
        // in production; tests inject them explicitly — same pattern as
        // TrackChatSurface/TargetChatViewModel.
        let memoryBlock = memoryChatEnabled
            ? renderMemorySection(
                hotMap: hotMap(vaultDir: memoryVaultDir),
                context: relevantMemoryContext(subjects: meetingMemorySubjects(transcript: transcript, dbPool: dbPool), dbPool: dbPool)
              ) + "\n\n"
            : ""

        // Assistant skills: whether this surface lists them comes from its
        // context_type via SkillsCatalog.chatContextTypes, and the block is
        // nil when no enabled skill matches, so a workspace with no skills
        // keeps a byte-identical prompt.
        let skillsSuffix = SkillsCatalog.promptBlock(contextType: contextType, dir: skillsDir)
            .map { "\n\n" + $0 } ?? ""

        return """
        You are the user's AI assistant, discussing ONE recorded meeting. \
        Help them recall what was said, clarify decisions, and draft follow-ups when asked.

        \(meetingContextBlock(transcript, recapContent: recapContent, localOnly: localOnly))

        \(memoryBlock)\(excerptBlock)=== TOOLS (local Watchtower data — already connected; use them, never ask the user) ===
        - search_knowledge / get_knowledge_document — relevance search across Slack, mail, Jira, Confluence, calendar, \
        transcripts, recaps, digests, decisions and ideas; open a hit in full by its ref. Pass 2-5 queries: \
        key terms, synonyms, Russian and English variants, stems ending in * for Russian word forms.\(transcriptTools)
        - \(messagesTool)get_person / list_people, get_target / list_tracks — surrounding work context.
        Never ask for a database path; the data is already local and the tools are already connected.
        \(ChatPromptRules.sourcesRule(hasToolMode: hasToolMode))

        === RESPONSE STYLE ===
        - Match the user's language in conversation.
        - Be concise; this is a working discussion, not a report.\(quoteRule)
        """ + skillsSuffix + "\n\n" + ChatQuestionsContract.promptBlock
    }

    /// The `=== TRANSCRIPT EXCERPT ===` block.
    private static func transcriptExcerpt(_ transcript: MeetingTranscript) -> String {
        let truncated = transcript.transcriptText.count > transcriptExcerptLimit
        return """
        === TRANSCRIPT EXCERPT (may mix ru/uk/en; a "[label]" line prefix identifies the speaker — \
        "[Я]" is the recording owner, "[Speaker N]" an unidentified voice, anything else a real name; \
        a line with no prefix carries no attribution) ===
        \(transcript.transcriptText.prefix(transcriptExcerptLimit))
        \(truncated ? "(…truncated — use get_transcript with the transcript id above for the full text)" : "(full transcript shown)")
        """
    }
}
