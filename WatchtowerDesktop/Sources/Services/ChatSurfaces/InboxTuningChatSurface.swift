import Foundation
import GRDB
import os
import WatchtowerCore
import WatchtowerInterface

private let inboxTuningLog = Logger(subsystem: Constants.bundleID, category: "inbox-tuning-chat")

/// The Inbox's Tune chat (Inbox redesign spec 2026-11-28 §4): an assistant
/// that reads the Inbox (`inbox_overview`, `inbox_presses`, the recipes and
/// folders) and proposes changes through `save_automation` and
/// `propose_inbox_route` — ordinary `agent_actions` rows the owner approves,
/// which also wait in Needs approval. The chat changes nothing itself.
///
/// - An action surface (`--surface inbox_tuning`) only on a provider the
///   catalog knows as a CLI child; otherwise draft-only (AGENT-04), decided
///   through the catalog's kind, never by a provider name (LLMTRANSPORT-01).
/// - `context_type = 'inbox_tuning'` (Go `inboxtune.ContextType`),
///   `context_id` = the folder open when the conversation started; never
///   listed in the Chats panel (its rows have a context type), and a
///   knowledge prefix saves nothing here.
enum InboxTuningChatSurface {
    static let contextType = "inbox_tuning"
    static let surface = AgentSurface.inboxTuning.rawValue
    /// How many conversations the panel's recent list shows.
    static let recentLimit = 10
    /// The empty state's figures window.
    static let figureDays = 7
    /// The Go `inboxtune.ChatPurpose`: the Tune chat's own Usage line.
    static let purpose = "inbox_tune.chat"
    /// The automatic title's length (`setTitleIfEmpty`).
    static let titleLimit = 60

    /// AGENT-04 (the `AutomationEditorChatSurface.toolsAvailable` shape):
    /// tools only on a provider the catalog knows as a CLI child.
    @MainActor static func toolsAvailable(provider: String?) -> Bool {
        AIModelCatalog.shared.isKnownCLI(provider ?? Constants.aiProviderID())
    }

    /// The panel's no-tools line: the catalog's read failure when that is
    /// why, else the provider needs to change.
    @MainActor static func unavailableHelp(catalog: AIModelCatalog = .shared) -> String {
        catalog.unreadReason ?? InboxTuningTexts.noTools
    }

    // MARK: - Conversations

    /// A conversation the panel shows: its id and the folder it started in.
    struct Conversation: Equatable {
        let id: Int64
        let contextID: String
    }

    /// The newest Tune conversation of any folder, or a new one started in
    /// `folderID`.
    static func latestOrNewConversation(dbPool: DatabasePool, writes: ChatWrites, folderID: Int64) async throws
        -> Conversation {
        if let latest = try await dbPool.read({ db in try recent(db).first }) {
            return Conversation(id: latest.id, contextID: latest.contextID ?? String(folderID))
        }
        return Conversation(id: try await newConversation(writes: writes, folderID: folderID),
                            contextID: String(folderID))
    }

    /// Another conversation (**New**), started in `folderID`: always a new row.
    static func newConversation(writes: ChatWrites, folderID: Int64) async throws -> Int64 {
        let created: ChatNewResponse = try await writes.perform(.chatNew) {
            ChatNewRequest(requestID: $0, context: ChatContext(type: contextType, id: String(folderID)))
        }
        return created.conversationID
    }

    /// The newest Tune conversations, `recentLimit` at most.
    static func recent(_ db: Database) throws -> [ChatConversation] {
        try ChatConversation.fetchAll(db, sql: """
            SELECT * FROM chat_conversations
            WHERE context_type = ?
            ORDER BY updated_at DESC, id DESC
            LIMIT ?
            """, arguments: [contextType, recentLimit])
    }

    /// The conversation's automatic title, once: the first owner message's
    /// first `titleLimit` characters, written only while the title is empty.
    /// `chat.set_title` has no "only if empty" form, so the read checks the
    /// title first; a Tune chat has no owner rename, so the only other
    /// writer is another fan-out writing the same line.
    static func setTitleIfEmpty(dbPool: DatabasePool, writes: ChatWrites, conversationID: Int64) async throws {
        guard let text = try await dbPool.read({ db -> String? in
            let title = try String.fetchOne(db, sql: "SELECT title FROM chat_conversations WHERE id = ?",
                                            arguments: [conversationID])
            guard title?.isEmpty == true else { return nil }
            return try String.fetchOne(db, sql: """
                SELECT text FROM chat_messages WHERE conversation_id = ? AND role = 'user' ORDER BY id LIMIT 1
                """, arguments: [conversationID])
        }) else { return }
        let joined = text.split(whereSeparator: \.isNewline).joined(separator: " ")
        let line = joined.trimmingCharacters(in: .whitespaces)
        let title = String(line.prefix(titleLimit)).trimmingCharacters(in: .whitespaces)
        guard !title.isEmpty else { return }
        let _: ChatDone = try await writes.perform(.chatSetTitle) {
            ChatSetTitleRequest(requestID: $0, conversationID: conversationID, title: title)
        }
    }

    /// The empty state's figures: the Inbox cards written in the last
    /// `figureDays` (a card's last write, `written_at`, else `created_at`),
    /// how many of them were opened, and the automation that wrote the most.
    /// Read-only; the same window as Go's `inbox_presses` `written` and
    /// `never_opened`.
    static func figures(_ db: Database, now: Date) throws -> InboxTuningTexts.Figures {
        let since = Self.stamp(now.addingTimeInterval(-Double(figureDays) * 86_400))
        let rows = try Row.fetchAll(db, sql: """
            SELECT CASE WHEN a.name != '' THEN a.name ELSE a.slug END AS name,
                   COUNT(*) AS written, SUM(o.read_at IS NOT NULL) AS opened
            FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
            WHERE o.kind = 'inbox' AND COALESCE(o.written_at, o.created_at) >= ?
            GROUP BY a.id
            ORDER BY written DESC, a.id
            """, arguments: [since])
        let cards = rows.reduce(0) { $0 + ($1["written"] as Int) }
        let opened = rows.reduce(0) { $0 + ($1["opened"] as Int) }
        return InboxTuningTexts.Figures(days: figureDays, cards: cards, opened: opened, neverOpened: cards - opened,
                                        noisiest: rows.first.map { $0["name"] as String })
    }

    /// How the automation tables write a time (RFC 3339 UTC, whole seconds).
    private static func stamp(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return formatter.string(from: date)
    }

    // MARK: - Spec

    /// The chat of one conversation. `outcomes` renders the decisions on its
    /// proposals since the previous owner message (the automation editor's
    /// shape), so the assistant does not propose again what the owner
    /// already accepted or declined; `onWillSend` runs before each owner
    /// turn is accepted (the controller decides the tool access again there).
    @MainActor static func spec(
        contextID: String,
        conversationID: Int64,
        tools: Bool,
        outcomes: @escaping @MainActor (Date?) -> String? = { _ in nil },
        onWillSend: @escaping @MainActor () -> Void
    ) -> ChatSurfaceSpec {
        // Every turn, draft-only too, is an `inbox_tune.chat` call.
        let runOptions = { @MainActor () -> ChatRunOptions in ChatRunOptions(purpose: purpose) }
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: contextType, contextID: contextID, conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: tools ? .actions(surface: surface) : .draftOnly,
            ownerInstructions: true,
            systemPrompt: { systemPrompt(tools: tools) },
            turnPrompt: { input in
                [outcomes(input.previousOwnerMessageAt), turnContext(contextID: contextID, tools: tools), input.text]
                    .compactMap { $0 }
                    .joined(separator: "\n\n")
            },
            willSend: { _ in
                onWillSend()
                return true
            },
            emptyHint: InboxTuningTexts.placeholder,
            starterPrompts: [],
            runOptions: runOptions
        )
    }

    /// What happened to the conversation's proposals at or after `after`:
    /// decided, applied or — unlike the shared block (`fetchDecidedAfter`,
    /// pinned with Go's chatstore port) — dismissed, a failed route's only
    /// end here. In `AgentToolsContract.actionsSinceLastTurnBlock`'s words,
    /// a dismissed failure said as `dismissed`. Nil before the first owner
    /// message, with none, or when the read fails (the turn goes on without
    /// the block).
    @MainActor static func outcomesBlock(dbPool: DatabasePool, conversationID: Int64, after: Date?) -> String? {
        guard let after else { return nil }
        let floor = AgentActionFeed.timestampString(after)
        do {
            let settled = try dbPool.read { db in
                try AgentAction.fetchAll(db, sql: """
                    SELECT * FROM agent_actions
                    WHERE conversation_id = ? AND (decided_at >= ? OR applied_at >= ? OR dismissed_at >= ?)
                    ORDER BY created_at ASC, id ASC
                    """, arguments: [conversationID, floor, floor, floor])
            }
            return outcomesText(settled)
        } catch {
            inboxTuningLog.error(
                "reading Tune outcomes of \(conversationID): \(error.localizedDescription, privacy: .private)")
            return nil
        }
    }

    /// The shared block (`AgentToolsContract.actionsSinceLastTurnBlock`)
    /// with each dismissed failure said as `dismissed`.
    static func outcomesText(_ rows: [AgentAction]) -> String? {
        AgentToolsContract.actionsSinceLastTurnBlock(rows) { row in
            row.status == "failed" && !row.dismissedAt.isEmpty ? "dismissed" : row.status
        }
    }

    // MARK: - Prompt

    /// The surface's own rules with tools. What the tool contract
    /// (`AgentToolsContract.promptBlock(.inboxTuning)`) says — the tools, the
    /// proposals the owner approves — is said there once, never here.
    private static let toolsRules = """
        You are Watchtower's Inbox tuning assistant. You help the owner tune their Inbox: which automations \
        write cards, when they run, what they keep, how their cards look and which folder they go to.
        Read the Inbox before you answer and quote its figures, never guesses. Keep each proposal to one change \
        and say in one line what it does.
        """

    /// Without tools, neutral about why: the panel's line names the cause.
    private static let noToolsRules = """
        You are Watchtower's Inbox tuning assistant. Inbox tools are not available for this turn — say so in one \
        line and answer from what the owner pastes. You cannot read the Inbox or propose a change.
        """

    static func systemPrompt(tools: Bool) -> String {
        var parts = [tools ? toolsRules : noToolsRules]
        if tools { parts.append(AgentToolsContract.promptBlock(surface: .inboxTuning)) }
        parts.append(ChatQuestionsContract.promptBlock)
        return parts.joined(separator: "\n\n")
    }

    /// The per-turn block: the folder the conversation started in.
    static func turnContext(contextID: String, tools: Bool) -> String {
        "=== INBOX ===\nOpen folder: \(contextID)" + (tools ? " (inbox_overview reads it as open_folder_id)" : "")
    }
}

/// Every string of the Inbox Tune panel, in the guide's voice.
enum InboxTuningTexts {
    static let title = "Tune Inbox"
    static let newChat = "New Tune chat"
    static let placeholder = "Tell me what to change in the Inbox…"
    static let newButton = "New"
    static let closeHelp = "Close (Esc)"
    static let noTools = "Tuning tools need Claude or Codex — pick one in Settings → System → AI"
    static let noToolsDetail = "Without them the chat can talk, but it cannot read the Inbox or propose a change."
    static let openSettings = "Open Settings"
    static let accept = "Accept"
    static let openDraft = "Open Draft"
    static let decline = "Decline"
    static let dismiss = "Dismiss"
    static let retry = "Retry"
    static let moving = "Moving…"
    static let saving = "Saving…"
    static let declined = "Declined"
    static let dismissed = "Failed · dismissed"
    static let gone = "This proposal is gone. It was removed before you decided."
    static let notReady = "The Tune chat opens once the database is ready."

    static func openFailed(_ reason: String) -> String { "Couldn't open the Tune chat: \(reason)" }
    static func newChatFailed(_ reason: String) -> String { "Couldn't start a new Tune chat: \(reason)" }
    static func cardsReadFailed(_ reason: String) -> String { "Couldn't read this chat's proposals: \(reason)" }

    // MARK: Figures and starters

    struct Figures: Equatable, Sendable {
        let days: Int
        let cards: Int
        let opened: Int
        let neverOpened: Int
        /// The automation that wrote the most cards; nil when none wrote any.
        let noisiest: String?
    }

    /// "Last 7 days: 42 cards, 30 opened, 12 never opened; noisiest: Morning brief"
    static func figures(_ f: Figures) -> String {
        var line = "Last \(f.days) days: \(count(f.cards, "card")), \(f.opened) opened, \(f.neverOpened) never opened"
        if let noisiest = f.noisiest { line += "; noisiest: \(noisiest)" }
        return line
    }

    /// Up to four starters from the figures: the noisiest automation, the
    /// cards never opened, then the two general ones.
    static func starters(_ f: Figures) -> [ChatStarterPrompt] {
        var out: [ChatStarterPrompt] = []
        if let noisiest = f.noisiest {
            out.append(ChatStarterPrompt(
                title: "Make \(noisiest) quieter",
                text: "\(noisiest) wrote the most Inbox cards in the last \(f.days) days. How can I make it quieter?",
                sendsImmediately: true))
        }
        if f.neverOpened > 0 {
            out.append(ChatStarterPrompt(
                title: "Why \(count(f.neverOpened, "card")) never opened?",
                text: "\(count(f.neverOpened, "card")) from the last \(f.days) days were never opened. "
                    + "Which automations wrote them, and what should change?",
                sendsImmediately: true))
        }
        out.append(ChatStarterPrompt(title: "Give an automation its own folder",
                                     text: "Which automation's cards should go to their own folder?",
                                     sendsImmediately: true))
        out.append(ChatStarterPrompt(title: "Change when an automation runs",
                                     text: "Which automation runs at a bad time, and when should it run instead?",
                                     sendsImmediately: true))
        return Array(out.prefix(4))
    }

    // MARK: Cards

    static func automationKind(_ name: String) -> String { "Automation · \(name)" }

    /// A route's folder path, each title quoted (`ActionSummaryLines`'s
    /// route lines): “Work” / “Release”.
    static func quotedPath(_ path: [String]) -> String { path.map { "“\($0)”" }.joined(separator: " / ") }

    /// A route whose automation had no open past cards when it was proposed
    /// (the count is Go's snapshot then, never taken again on apply).
    static func moveWithoutPastCards(automation: String) -> String {
        "Move “\(automation)” here (no open past cards when proposed)"
    }

    static func moved(automation: String, path: [String]) -> String {
        "Moved “\(automation)” to \(quotedPath(path))"
    }

    private static func count(_ n: Int, _ noun: String) -> String { "\(n) \(noun)\(n == 1 ? "" : "s")" }
}
