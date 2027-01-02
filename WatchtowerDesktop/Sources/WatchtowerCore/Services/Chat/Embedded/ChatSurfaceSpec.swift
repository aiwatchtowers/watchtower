import ChatWire
import Foundation

/// A starter prompt on a chat's empty state.
package struct ChatStarterPrompt: Identifiable, Equatable, Sendable {
    package let title: String
    package let text: String
    /// "Summarize PROJ-…" needs the owner's issue key: it fills the composer instead.
    package let sendsImmediately: Bool
    package var id: String { title }

    package init(title: String, text: String, sendsImmediately: Bool) {
        self.title = title
        self.text = text
        self.sendsImmediately = sendsImmediately
    }

    /// The main chat's four work prompts (spec §3.6 of the chat redesign).
    package static let all = [
        Self(title: "What mattered yesterday?", text: "What mattered yesterday?", sendsImmediately: true),
        Self(title: "Prep me for today's meetings", text: "Prep me for today's meetings", sendsImmediately: true),
        Self(title: "What's waiting on me?", text: "What's waiting on me?", sendsImmediately: true),
        Self(title: "Summarize PROJ-…", text: "Summarize ", sendsImmediately: false)
    ]
}

/// Which embedded chat an engine speaks for: the `chat_conversations`
/// context plus the conversation (nil for a memory-only chat).
package struct EmbeddedChatKey: Hashable, Sendable, CustomStringConvertible {
    package let contextType: String
    package let contextID: String
    package let conversationID: Int64?

    package init(contextType: String, contextID: String, conversationID: Int64?) {
        self.contextType = contextType
        self.contextID = contextID
        self.conversationID = conversationID
    }

    package var description: String {
        "\(contextType).\(contextID).\(conversationID.map(String.init) ?? "memory")"
    }
}

/// A change a surface's `postTurn` already wrote. `key` identifies the
/// change itself (not its wording), so a retried reply proposing it again
/// can be recognised; `summary` is what the owner reads.
package struct ChatAppliedChange: Equatable, Sendable {
    package let key: String
    package let summary: String

    package init(key: String, summary: String) {
        self.key = key
        self.summary = summary
    }
}

/// What a turn's prompt is built from.
package struct ChatTurnInput: Sendable {
    package let text: String
    /// The owner message before this turn's (nil on the first one and on
    /// follow-up turns) — the target chat's outcomes floor.
    package let previousOwnerMessageAt: Date?
    package let turnID: String
    /// Set on a Retry only: what the failed attempt had already applied
    /// before its reply could not be saved. Empty on every other turn.
    package let alreadyApplied: [ChatAppliedChange]
    /// The turn goes to a model elsewhere while a source is kept on this Mac:
    /// the prompt says no more than the status of earlier actions.
    package let leavesOutLocalText: Bool
    /// The number of the owner's message this turn sends, in the order they
    /// were sent, not started (`EmbeddedChatEngine.lastOwnerMessage`); nil for
    /// follow-ups on their own, a hidden prompt and a Retry.
    package let ownerMessage: Int?
    /// The follow-ups `text` begins with, one per line break, in order.
    package let followUps: [String]

    package init(
        text: String,
        previousOwnerMessageAt: Date?,
        turnID: String,
        alreadyApplied: [ChatAppliedChange] = [],
        leavesOutLocalText: Bool = false,
        ownerMessage: Int? = nil,
        followUps: [String] = []
    ) {
        self.text = text
        self.previousOwnerMessageAt = previousOwnerMessageAt
        self.turnID = turnID
        self.alreadyApplied = alreadyApplied
        self.leavesOutLocalText = leavesOutLocalText
        self.ownerMessage = ownerMessage
        self.followUps = followUps
    }
}

package struct ChatPostTurnInput: Sendable {
    /// The whole reply, with the text written before its tool calls.
    package let reply: String
    /// The reply's text after its last tool call started (the whole reply
    /// when it called no tool). A surface reads directives from here only: a block
    /// written before a tool call and revised after it is acted on once, in
    /// its final version (TGT-BRIEF-03).
    package let finalText: String
    package let turnID: String
    /// The assistant row the reply is stored in.
    package let messageID: Int64
    /// As `ChatTurnInput.alreadyApplied`: a surface must not apply these again.
    package let alreadyApplied: [ChatAppliedChange]

    package init(
        reply: String,
        finalText: String? = nil,
        turnID: String,
        messageID: Int64,
        alreadyApplied: [ChatAppliedChange] = []
    ) {
        self.reply = reply
        self.finalText = finalText ?? reply
        self.turnID = turnID
        self.messageID = messageID
        self.alreadyApplied = alreadyApplied
    }

    /// The part of `reply` after `prefix`, the text streamed up to the last
    /// tool step. A reply that no longer starts with it (a v1 stream replaced
    /// its text) has no earlier segment: the whole reply.
    package static func textAfter(_ prefix: String, in reply: String) -> String {
        // Scalars, not Characters: a chunk that starts with a combining mark
        // joins the prefix's last Character, the scalars stay put.
        let scalars = reply.unicodeScalars
        guard !prefix.isEmpty, scalars.starts(with: prefix.unicodeScalars) else { return reply }
        return String(String.UnicodeScalarView(scalars.dropFirst(prefix.unicodeScalars.count)))
    }
}

/// What a surface made of a completed reply.
package struct ChatPostTurnResult: Equatable, Sendable {
    /// The text stored and shown for the reply (directives stripped, or a
    /// placeholder for a reply that was only directives).
    package var displayText: String
    /// Shown as `system` rows after the reply, in order.
    package var notices: [String]
    /// The surface could not use the reply (e.g. an unreadable directive);
    /// shown under that message. Nothing is applied silently.
    package var failure: String?
    /// What the surface has written for this reply, including changes from
    /// `alreadyApplied` it recognised and skipped. If the reply then cannot
    /// be saved, the error names them and a Retry hands them back as
    /// `alreadyApplied`.
    package var applied: [ChatAppliedChange]

    package init(
        displayText: String,
        notices: [String] = [],
        failure: String? = nil,
        applied: [ChatAppliedChange] = []
    ) {
        self.displayText = displayText
        self.notices = notices
        self.failure = failure
        self.applied = applied
    }

    package static func identity(_ input: ChatPostTurnInput) -> Self {
        Self(displayText: input.reply)
    }
}

/// How one turn's `ai query` runs, beyond its prompts. The default — all
/// nil — is every surface's run before code questions: the provider and its
/// strong-tier model from config, no folder.
package struct ChatRunOptions: Equatable, Sendable {
    /// `--provider`; nil = config's.
    package var provider: String?
    /// `--model`; nil = the provider's resolved strong-tier model.
    package var model: String?
    /// `--read-folder`: the workbench folder of a code question (spec
    /// 2026-10-02 §9.1), checked by the CLI; claude and codex read
    /// files in it, ollama reads none (`internal/providers/caps/caps.go`).
    package var readFolder: String?
    /// `--purpose`: the LLM usage ledger's purpose for the turn's calls (a
    /// value `ai query` knows, such as `spec_review.discuss`); nil = none.
    package var purpose: String?
    /// `--read-folder-ask N`: the CLI reads the folder review ask N's
    /// reviewer read (a spec review's Discuss thread); never with
    /// `readFolder`.
    package var readFolderAskID: Int64?
    /// `--read-folder-round N`: the CLI reads the folder diff review round N
    /// was taken from (the branch-review reviewer, owner ask #611); never
    /// with `readFolder` or `readFolderAskID`.
    package var readFolderRoundID: Int64?
    /// Set: the turn is refused with this sentence before anything runs or
    /// is written (a code question pinned to a provider no LLM row has —
    /// never run on another one, spec P1).
    package var refusal: String?

    package init(
        provider: String? = nil,
        model: String? = nil,
        readFolder: String? = nil,
        purpose: String? = nil,
        readFolderAskID: Int64? = nil,
        readFolderRoundID: Int64? = nil,
        refusal: String? = nil
    ) {
        self.provider = provider
        self.model = model
        self.readFolder = readFolder
        self.purpose = purpose
        self.readFolderAskID = readFolderAskID
        self.readFolderRoundID = readFolderRoundID
        self.refusal = refusal
    }

    /// The turn reads a folder: `--read-folder`, `--read-folder-ask` or
    /// `--read-folder-round`.
    package var readsFolder: Bool { readFolder != nil || readFolderAskID != nil || readFolderRoundID != nil }
}

/// One embedded chat, as a value: how its prompts are built, what it may do
/// and what happens after a reply. No state — every closure runs per turn.
package struct ChatSurfaceSpec {
    package enum Persistence: Equatable, Sendable {
        /// `chat_messages` rows of an existing conversation.
        case database(conversationID: Int64)
        /// Rows live only as long as the engine (onboarding, setup assistants).
        case memory
    }

    /// The per-surface capability contract (review-rules "The assistant &
    /// chat contracts"): a draft-only surface never sends a tool mode
    /// (AGENT-04; since the chat workbench parity spec, 2026-12-03, only the
    /// Setup assistant is one). Chosen explicitly by every surface — there is
    /// no default.
    package enum ToolAccess: Equatable, Sendable {
        case draftOnly
        case actions(surface: String)
        /// `.actions(surface:)` only for a turn whose provider's capability
        /// row has the chat gate, decided per turn (the code question picks
        /// its provider per turn): a codex, ollama or unknown provider's turn
        /// sends no tool mode and runs as a plain read-folder run (spec
        /// 2026-12-03 §1, P2).
        case actionsIfChatGate(surface: String)
        /// An action surface whose conversation names no context to the CLI
        /// (no `--context-type`/`--context-id`): the "New automation" chat,
        /// which has no automation yet. `workbenchID` is the workbench it is
        /// made for (`--chat-workbench`), nil for a personal one.
        case actionsWithoutContext(surface: String, workbenchID: Int64? = nil)
        /// The connect assistant (agent connect spec §5.2): `ai query --tools
        /// connect` with the run's service and mode. Not a chat surface: no
        /// conversation and no `--tool-mode` (AGENT-04's `chat_surfaces.txt`
        /// does not list it). Its tools reach the run's own socket.
        case connect(service: String, mode: ConnectAssistantMode)

        /// Whether the surface mounts the chat-history reads (`get_chat_history`,
        /// `list_chat_artifacts`, `get_chat_artifact`): Go's
        /// `chatHistorySurfaces` in `internal/tools/chat_history.go`.
        package var readsChatHistory: Bool {
            switch self {
            case .draftOnly, .connect:
                return false
            case .actions(let surface), .actionsWithoutContext(let surface, _), .actionsIfChatGate(let surface):
                return ["main", "target", "automation_editor"].contains(surface)
            }
        }

        /// The connect run's `ai query` flags (the CLI contract of
        /// `--tools connect`); nil for every other access.
        package var connectArgs: [String]? {
            guard case let .connect(service, mode) = self else { return nil }
            return ["--tools", "connect", "--connect-service", service, "--connect-mode", mode.rawValue]
        }

        /// The tool mode of one turn run by `provider` (the turn's
        /// `--provider`, else the configured one); only
        /// `.actionsIfChatGate` reads it, from `catalog`'s row (the surface's
        /// own catalog, the app's one by default).
        @MainActor
        package func toolMode(
            key: EmbeddedChatKey, turnID: String, provider: String, catalog: AIModelCatalog = .shared
        ) -> ChatToolMode? {
            guard let conversationID = key.conversationID else { return nil }
            switch self {
            case .draftOnly, .connect:
                return nil
            case .actionsIfChatGate(let surface):
                guard catalog.capabilities(for: provider).chatGate else { return nil }
                return ChatToolMode(surface: surface, conversationID: conversationID, turnID: turnID,
                                    contextType: key.contextType, contextID: key.contextID)
            case .actions(let surface):
                return ChatToolMode(surface: surface, conversationID: conversationID, turnID: turnID,
                                    contextType: key.contextType, contextID: key.contextID)
            case let .actionsWithoutContext(surface, workbenchID):
                return ChatToolMode(surface: surface, conversationID: conversationID, turnID: turnID,
                                    workbenchID: workbenchID)
            }
        }
    }

    package let key: EmbeddedChatKey
    package let persistence: Persistence
    package let toolAccess: ToolAccess

    /// One turn's tool mode: the access's for `provider` (the turn's
    /// `--provider`, else the configured one), except that a turn reading a
    /// folder on a provider without the chat gate sends none and runs as a
    /// plain read-folder run. `ai query` refuses that pair (spec 2026-12-03
    /// §1, P2): codex's shell reads under its sandbox with no press, so it
    /// never gets the chat tools beside a folder. An unknown provider, or a
    /// catalog not read yet, has no gate: such a turn reads without tools.
    /// The chat gate is read from the surface's catalog (`catalog`, the
    /// app's one when nil) — the one its folder access was read from.
    @MainActor
    package func turnToolMode(turnID: String, options: ChatRunOptions, provider: String) -> ChatToolMode? {
        let catalog = catalog ?? .shared
        if options.readsFolder, !catalog.capabilities(for: provider).chatGate { return nil }
        return toolAccess.toolMode(key: key, turnID: turnID, provider: provider, catalog: catalog)
    }
    /// The line under the composer when this surface has a tool mode but the
    /// turn's provider cannot hold its tool calls (no chat gate): the Setup
    /// assistant (draft-only) and the connect assistant show nothing, and so
    /// does a catalog not read yet. `provider` is the turn's, else the configured one.
    @MainActor
    package func builtinsNeedClaudeLine(provider: String) -> String? {
        switch toolAccess {
        case .draftOnly, .connect: return nil
        case .actions, .actionsIfChatGate, .actionsWithoutContext: break
        }
        let catalog = catalog ?? .shared
        guard let row = catalog.provider(provider)?.capabilities, row.chatGateKnown, !row.chatGate else { return nil }
        return ChatRoutingPresentation.builtinsUnavailable
    }
    /// The catalog the surface reads provider rows from; nil = the app's
    /// one (`AIModelCatalog.shared`).
    package let catalog: AIModelCatalog?
    /// The chat shows its own approval cards under the reply (the target
    /// chat): a reply that only proposed points at them, not at the Inbox.
    package let actionCardsInChat: Bool
    /// The embedded feed draws the conversation's approval cards under each reply itself, from an action feed its
    /// engine holds (`EmbeddedChatEngine.actionFeed`): the former draft-only chats (idea, track, meeting, "Not
    /// clear?", spec review, reviewer, code question; #2595), so a turn paused on a card — a built-in call held for
    /// the owner — is answerable where it was asked, not only in Needs approval. Off for a surface that draws its
    /// cards itself (the target chat, the automation editor, the Inbox Tune chat).
    package let feedDrawsActionCards: Bool
    /// The turn runs with `ai query --owner-instructions`: the owner's chat
    /// instructions join the system prompt and a "remember:" message is
    /// stored. Explicit on every surface; false for setup assistants.
    package let ownerInstructions: Bool
    /// A remember message is stored and its bubble shows the mark: a database
    /// chat with the owner's instructions only. An in-memory chat's ids are
    /// not `chat_messages` ids, so they could match another chat's ledger row.
    package var showsRememberMarks: Bool {
        guard ownerInstructions, case .database = persistence else { return false }
        return true
    }
    /// Sent only while the conversation has no provider session yet.
    package let systemPrompt: @MainActor () -> String
    /// The system prompt of a turn that has a tool mode, when its wording of
    /// what the assistant may do differs (writes are proposals, Quick
    /// Connections may be used); nil = `systemPrompt` for every turn.
    package let systemPromptWithTools: (@MainActor () -> String)?

    /// The system prompt the turn sends: `systemPromptWithTools` for a turn
    /// with a tool mode, else `systemPrompt`.
    @MainActor
    package func systemPrompt(hasToolMode: Bool) -> String {
        if hasToolMode, let systemPromptWithTools { return systemPromptWithTools() }
        return systemPrompt()
    }
    package let turnPrompt: @MainActor (ChatTurnInput) -> String
    /// Whether the engine writes the Swift replay of the earlier turns
    /// (`EmbeddedChatReplay`) ahead of `turnPrompt`. False for a surface
    /// whose `ai query --compose` child builds the replay itself (the Inbox
    /// Tune chat).
    package let historyInPrompt: Bool
    /// `--compose <surface>` (only `inbox_tuning`), static surface metadata:
    /// the persisted turn's `ai query` builds the system prompt, the
    /// per-turn blocks and the replay from the database itself, remembers a
    /// `remember:` line in its own process and titles the chat (spec
    /// 2026-11-28, "Where the prompt lives"). Such a conversation can also
    /// get turns from another process (the phone's, through the hub), so the
    /// engine re-derives its Retry from the newest stored reply.
    package let compose: String?
    /// Flags appended after `--compose` on every persisted turn of this
    /// surface (the project chat's `--turn-origin mac`, #2731): static
    /// surface metadata Go checks against the compose kind. Empty for every
    /// other surface, whose argv is unchanged.
    package let composeArgs: [String]
    /// Runs once, only for a turn that streamed to its end (never a stopped
    /// or failed one). A result with no text to show still fails the turn.
    /// Async, so a surface that writes (the target chat's execute-mode
    /// actions) awaits the database writer instead of blocking the main
    /// thread (board #670); the turn stays live until it returns.
    package let postTurn: @MainActor (ChatPostTurnInput) async -> ChatPostTurnResult
    /// Runs before an owner turn is accepted (composer, starter prompt or
    /// `send`); false refuses it and the text stays in the composer — the
    /// target chat re-reads its task here and refuses once it is deleted.
    package let willSend: @MainActor (String) -> Bool
    /// Asked before a turn the owner did not type starts (queued follow-ups,
    /// Retry); false drops the follow-ups and refuses the retry — the target
    /// chat stops once its task is deleted.
    package let mayContinue: @MainActor () -> Bool
    /// True while the surface holds new turns back for a moment (the Watchman goal chat while its model pick is being
    /// stored, #3014): Send, Retry and Regenerate start nothing and the composer's Send is off; follow-ups wait in
    /// their queue. Unlike `willSend`/`mayContinue` it drops nothing and is read with no side effects.
    package let holdsTurns: @MainActor () -> Bool
    package let emptyHint: String
    package let starterPrompts: [ChatStarterPrompt]
    /// Read when each turn starts, so a choice stored between turns (the
    /// code question's model picker) applies to the next one.
    package let runOptions: @MainActor () -> ChatRunOptions
    /// The provider the next turn is proposed to run on, read with no side effects (the footer reads it on every
    /// render, never `runOptions`, which a surface runs only at a turn's start); nil = the configured one.
    package let proposedProvider: @MainActor () -> String?
    /// A provider the owner pinned for this chat, read with no side effects: it outranks the running reply's route
    /// for the next turn (the route was the old pick's); nil = none pinned, the route and then `proposedProvider` lead.
    package let pinnedProvider: @MainActor () -> String?
    /// Entries merged over the `ai query` child's environment, for that
    /// child only: the connect run's socket and token, which never go in
    /// argv. Read when each turn starts; empty on every other surface.
    package let extraEnvironment: @MainActor () -> [String: String]
    /// A row another process wrote into the chat that is no reply (Watchman's notes, Go's `NotWatchmanNoteSQL`):
    /// the newest reply — its Retry, `--expect-reply`, the feed's latest-reply actions — skips it.
    package let isNote: @Sendable (ChatMessageRecord) -> Bool
    /// An owner row whose failed reply may be retried only while that reply is the chat's last row, notes included:
    /// a Watchman check-in trigger, whose rerun the CLI refuses once anything follows it (`checkin_stale`, #3048).
    package let retryNeedsLeaf: @Sendable (ChatMessageRecord) -> Bool
    /// The composer takes files (paperclip, drop, paste) and the owner turn
    /// carries them as `--attachment` ids (#3001): only the two Watchman
    /// chats (goal and project console, #3014), database chats whose `ai
    /// query` links them; false everywhere else.
    package let attachments: Bool
    /// Files alone are no message: Send needs text beside them. False for the
    /// Watchman chats, which send a message of files only (#3014 B1); true
    /// for every other surface.
    package let filesNeedText: Bool
    /// Quote-reply: a reply can be quoted into the composer's batch and the owner message carries the quotes
    /// (`ChatQuoteReply`, #3014 C1/C2). True only for the two Watchman chats.
    package let quotes: Bool
    /// Edit, regenerate and the branch switcher (#3014 D7b): the chat is a tree (`parent_id` + the active leaf), read
    /// along its active path, and a turn may be an edit (`--edit`) or a regenerate (`--regenerate`). True only for
    /// the Watchman goal chat, which needs `compose` (Go refuses the two flags elsewhere); every other embedded chat
    /// stays flat.
    package let branches: Bool

    package init(
        key: EmbeddedChatKey,
        persistence: Persistence,
        toolAccess: ToolAccess,
        ownerInstructions: Bool,
        systemPrompt: @escaping @MainActor () -> String,
        systemPromptWithTools: (@MainActor () -> String)? = nil,
        catalog: AIModelCatalog? = nil,
        actionCardsInChat: Bool = false,
        feedDrawsActionCards: Bool = false,
        turnPrompt: @escaping @MainActor (ChatTurnInput) -> String = { $0.text },
        historyInPrompt: Bool = true,
        compose: String? = nil,
        composeArgs: [String] = [],
        postTurn: @escaping @MainActor (ChatPostTurnInput) async -> ChatPostTurnResult = ChatPostTurnResult.identity,
        willSend: @escaping @MainActor (String) -> Bool = { _ in true },
        mayContinue: @escaping @MainActor () -> Bool = { true },
        holdsTurns: @escaping @MainActor () -> Bool = { false },
        emptyHint: String,
        starterPrompts: [ChatStarterPrompt] = [],
        runOptions: @escaping @MainActor () -> ChatRunOptions = { ChatRunOptions() },
        proposedProvider: @escaping @MainActor () -> String? = { nil },
        pinnedProvider: @escaping @MainActor () -> String? = { nil },
        extraEnvironment: @escaping @MainActor () -> [String: String] = { [:] },
        isNote: @escaping @Sendable (ChatMessageRecord) -> Bool = { _ in false },
        retryNeedsLeaf: @escaping @Sendable (ChatMessageRecord) -> Bool = { _ in false },
        attachments: Bool = false,
        filesNeedText: Bool = true,
        quotes: Bool = false,
        branches: Bool = false
    ) {
        self.key = key
        self.persistence = persistence
        self.toolAccess = toolAccess
        self.ownerInstructions = ownerInstructions
        self.systemPrompt = systemPrompt
        self.systemPromptWithTools = systemPromptWithTools
        self.catalog = catalog
        self.actionCardsInChat = actionCardsInChat || feedDrawsActionCards
        self.feedDrawsActionCards = feedDrawsActionCards
        self.turnPrompt = turnPrompt
        self.historyInPrompt = historyInPrompt
        self.compose = compose
        self.composeArgs = composeArgs
        self.postTurn = postTurn
        self.willSend = willSend
        self.mayContinue = mayContinue
        self.holdsTurns = holdsTurns
        self.emptyHint = emptyHint
        self.starterPrompts = starterPrompts
        self.runOptions = runOptions
        self.proposedProvider = proposedProvider
        self.pinnedProvider = pinnedProvider
        self.extraEnvironment = extraEnvironment
        self.isNote = isNote
        self.retryNeedsLeaf = retryNeedsLeaf
        self.attachments = attachments
        self.filesNeedText = filesNeedText
        self.quotes = quotes
        self.branches = branches && compose != nil
    }
}
