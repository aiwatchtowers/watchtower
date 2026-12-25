import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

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

    /// AGENT-04 (the `AutomationEditorChatSurface.toolsAvailable` shape):
    /// tools only on a provider the catalog knows as a CLI child.
    @MainActor static func toolsAvailable(provider: String?) -> Bool {
        AIModelCatalog.shared.isKnownCLI(provider ?? Constants.aiProviderID())
    }

    /// The panel's no-tools line: the catalog's read failure when that is
    /// why, else the provider needs to change.
    @MainActor static func unavailableHelp(catalog: AIModelCatalog = .shared) -> String {
        catalog.unreadReason ?? InboxTuningTexts.noTools(needs: catalog.toolProviderNames)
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

    /// The chat of one conversation. Go composes each turn
    /// (`ai query --compose inbox_tuning`, spec 2026-11-28 "Where the prompt
    /// lives"): the system prompt for the tool mode, the decisions on the
    /// conversation's proposals since the previous owner message, the folder
    /// block and the replay of the earlier turns, all read from the
    /// database. So the spec sends no system prompt and no Swift replay, and
    /// the turn's text is the owner's words (the retried message on Retry).
    /// The child also remembers a `remember:` line, records its outcome and
    /// titles an untitled conversation, in its own process. `onWillSend`
    /// runs before each owner turn is accepted (the controller decides the
    /// tool access again there).
    @MainActor static func spec(
        contextID: String,
        conversationID: Int64,
        tools: Bool,
        onWillSend: @escaping @MainActor () -> Void
    ) -> ChatSurfaceSpec {
        // Every turn, draft-only too, is an `inbox_tune.chat` call.
        let runOptions = { @MainActor () -> ChatRunOptions in ChatRunOptions(purpose: purpose) }
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: contextType, contextID: contextID, conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: tools ? .actions(surface: surface) : .draftOnly,
            ownerInstructions: true,
            systemPrompt: { "" },
            historyInPrompt: false,
            compose: contextType,
            willSend: { _ in
                onWillSend()
                return true
            },
            emptyHint: InboxTuningTexts.placeholder,
            starterPrompts: [],
            runOptions: runOptions
        )
    }
}

/// Every string of the Inbox Tune panel, in the guide's voice.
enum InboxTuningTexts {
    static let title = "Tune Inbox"
    static let newChat = "New Tune chat"
    static let placeholder = "Tell me what to change in the Inbox…"
    static let newButton = "New"
    static let closeHelp = "Close (Esc)"
    static func noTools(needs providers: String) -> String {
        "Tuning tools need \(providers) — pick one in Settings → System → AI"
    }
    /// Under the newest reply while the phone's turn runs (the turn lock).
    static let answeringFromIPhone = "Answering from your iPhone…"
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
