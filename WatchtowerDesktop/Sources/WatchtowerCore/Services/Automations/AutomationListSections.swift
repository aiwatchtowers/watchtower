import Foundation
import GRDB

// MARK: - Draft rows

/// A New automation chat with a cached draft: listed at the top of its
/// section until it is saved or abandoned.
package struct AutomationDraftRow: Identifiable, Equatable, Sendable {
    package let conversationID: Int64
    /// The conversation's `context_id` (`<draft id>` or `<draft id>-wb<id>`).
    package let contextID: String
    package let workbenchID: Int64?
    package let name: String
    /// When its newest draft was cached.
    package let updatedAt: Date
    /// The drafted recipe's one-line summary (`AutomationRowSummary`); nil
    /// without a drafted recipe.
    package let summary: String?

    package var id: Int64 { conversationID }

    package init(
        conversationID: Int64,
        contextID: String,
        workbenchID: Int64?,
        name: String,
        updatedAt: Date,
        summary: String? = nil
    ) {
        self.conversationID = conversationID
        self.contextID = contextID
        self.workbenchID = workbenchID
        self.name = name
        self.updatedAt = updatedAt
        self.summary = summary
    }
}

package enum AutomationDraftRows {
    package static let contextType = "automation_draft"
    package static let untitled = "New automation"

    /// An `automation_draft` conversation, as `conversations` reads it, with
    /// its newest cached draft entry (nil without one) and when it was cached.
    package struct Conversation: Equatable, Sendable {
        package let id: Int64
        package let contextID: String
        package let updatedAt: Date
        package var newestDraft: String?
        package var draftAt: Date?
    }

    /// Every `automation_draft` conversation whose newest cached draft
    /// decodes, newest first. A draft of a workbench not in
    /// `liveWorkbenchIDs` (deleted since) is dropped; an unreadable or
    /// undecodable cache is not a row — unless the editor holds the draft
    /// (`openDrafts`, conversation id → name, `AutomationEditorCenter.openNewDraftNames`):
    /// then it is a row named as the editor reads it, dated by its chat.
    package static func load(
        _ db: Database, liveWorkbenchIDs: Set<Int64>, openDrafts: [Int64: String] = [:]
    ) throws -> [AutomationDraftRow] {
        rows(try conversations(db), liveWorkbenchIDs: liveWorkbenchIDs, openDrafts: openDrafts)
    }

    /// The database half of `load`: the draft conversations with their
    /// newest cached draft.
    package static func conversations(_ db: Database) throws -> [Conversation] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT id, context_id, updated_at FROM chat_conversations
            WHERE context_type = ? AND context_id IS NOT NULL
            """, arguments: [contextType])
        return try rows.map { row in
            let id: Int64 = row["id"]
            let newest = try AutomationDraftCacheQueries.newest(db, conversationID: id)
            return Conversation(id: id, contextID: row["context_id"],
                                updatedAt: Date(timeIntervalSince1970: row["updated_at"] ?? 0),
                                newestDraft: newest?.entry, draftAt: newest?.at)
        }
    }

    /// The pure half of `load`: the rows of the read conversations.
    package static func rows(
        _ conversations: [Conversation],
        liveWorkbenchIDs: Set<Int64>,
        openDrafts: [Int64: String] = [:]
    ) -> [AutomationDraftRow] {
        var drafts: [AutomationDraftRow] = []
        for conversation in conversations {
            let workbenchID = workbenchID(fromContextID: conversation.contextID)
            if let workbenchID, !liveWorkbenchIDs.contains(workbenchID) { continue }
            let name: String
            let updatedAt: Date
            var summary: String?
            if let json = conversation.newestDraft, let cachedAt = conversation.draftAt,
               case let .entry(entry) = AutomationDraftEntry.decodeNewest(json) {
                name = entry.result?.manifest.name ?? ""
                updatedAt = cachedAt
                summary = AutomationRowSummary.summary(recipeText: entry.recipeText)
            } else if let open = openDrafts[conversation.id] {
                name = open
                updatedAt = conversation.updatedAt
            } else {
                continue
            }
            drafts.append(AutomationDraftRow(conversationID: conversation.id, contextID: conversation.contextID,
                                             workbenchID: workbenchID, name: name.isEmpty ? untitled : name,
                                             updatedAt: updatedAt, summary: summary))
        }
        return drafts.sorted { ($0.updatedAt, $0.conversationID) > ($1.updatedAt, $1.conversationID) }
    }

    /// The workbench of a draft context id: the `-wb<id>` suffix that
    /// `AutomationEditorChatSurface.draftContextID` appends; nil for personal.
    package static func workbenchID(fromContextID contextID: String) -> Int64? {
        guard let range = contextID.range(of: "-wb", options: .backwards) else { return nil }
        let digits = contextID[range.upperBound...]
        guard !digits.isEmpty, digits.allSatisfy(\.isASCII), digits.allSatisfy(\.isNumber),
              let id = Int64(digits), id > 0 else { return nil }
        return id
    }
}

// MARK: - Sections

/// One section of the list: Built in, Personal, or one workbench.
package struct AutomationListSection: Identifiable, Equatable, Sendable {
    /// "builtin", "personal" or "workbench-<id>".
    package let id: String
    package let title: String
    package let drafts: [AutomationDraftRow]
    package let items: [AutomationListItem]
    /// Recipes deleted here whose deletion waits for the owner.
    package let deleted: [RecipeGitStatus]

    /// The section header's count.
    package var count: Int { drafts.count + items.count + deleted.count }
    package var isEmpty: Bool { drafts.isEmpty && items.isEmpty && deleted.isEmpty }

    /// What a folded header still says, in order: "1 failed", "1 draft",
    /// "1 needs confirmation" (plural: "2 drafts", "2 need confirmation"); empty when nothing needs the owner. Failed and
    /// needs-confirmation parts are warnings, a draft is not.
    package var attention: [AutomationAttentionPart] {
        let failed = items.filter { AutomationRowPresentation.isFailed($0) }.count
        let confirm = items.filter { $0.automation.needsConfirmation }.count
        return [failed > 0 ? AutomationAttentionPart(text: "\(failed) failed", isWarning: true) : nil,
                !drafts.isEmpty ? AutomationAttentionPart(text: "\(drafts.count) \(drafts.count == 1 ? "draft" : "drafts")", isWarning: false) : nil,
                confirm > 0 ? AutomationAttentionPart(text: "\(confirm) \(confirm == 1 ? "needs" : "need") confirmation", isWarning: true) : nil]
            .compactMap { $0 }
    }

    package init(
        id: String,
        title: String,
        drafts: [AutomationDraftRow],
        items: [AutomationListItem],
        deleted: [RecipeGitStatus] = []
    ) {
        self.id = id
        self.title = title
        self.drafts = drafts
        self.items = items
        self.deleted = deleted
    }
}

/// One part of a folded section header's attention suffix.
package struct AutomationAttentionPart: Equatable, Sendable {
    package let text: String
    package let isWarning: Bool
}

package enum AutomationListSections {
    package static let personalTitle = "Personal"
    package static let builtinTitle = "Built in"
    package static let builtinID = "builtin"
    package static let personalID = "personal"

    package static func workbenchID(_ id: Int64) -> String { "workbench-\(id)" }

    /// The section an automation is listed in; nil for a workbench recipe
    /// without a workbench.
    package static func sectionID(of automation: Automation) -> String? {
        if automation.isBuiltin { return builtinID }
        switch automation.scope {
        case .personal: return personalID
        case .workbench: return automation.projectID.map(workbenchID)
        }
    }

    /// Built in first (every `isBuiltin` item, never in Personal; a built-in
    /// has no drafts), then Personal, then each workbench by name, drafts at the top of
    /// their section and `deleted` recipes at its end. `query` filters items
    /// (name or slug), drafts (name) and deleted recipes (name or file),
    /// ignoring case; a section with nothing left is omitted. A workbench
    /// recipe or draft whose workbench is not in `workbenches` is not shown.
    package static func make(
        items: [AutomationListItem],
        drafts: [AutomationDraftRow],
        deleted: [RecipeGitStatus] = [],
        workbenches: [(id: Int64, name: String)],
        query: String
    ) -> [AutomationListSection] {
        let needle = query.trimmingCharacters(in: .whitespacesAndNewlines)
        func matches(_ fields: String...) -> Bool {
            needle.isEmpty || fields.contains { $0.localizedCaseInsensitiveContains(needle) }
        }
        let shownItems = items.filter { matches($0.automation.name, $0.automation.slug) }
        let shownDrafts = drafts.filter { matches($0.name) }
        let shownDeleted = deleted.filter { matches($0.name, $0.fileStem) }

        var sections: [AutomationListSection] = []
        let builtin = AutomationListSection(
            id: builtinID, title: builtinTitle, drafts: [], items: shownItems.filter(\.automation.isBuiltin)
        )
        if !builtin.isEmpty { sections.append(builtin) }
        let personal = AutomationListSection(
            id: personalID, title: personalTitle,
            drafts: shownDrafts.filter { $0.workbenchID == nil },
            items: shownItems.filter { $0.automation.scope == .personal && !$0.automation.isBuiltin }
        )
        if !personal.isEmpty { sections.append(personal) }

        let ordered = workbenches.sorted {
            let order = $0.name.localizedStandardCompare($1.name)
            return order == .orderedSame ? $0.id < $1.id : order == .orderedAscending
        }
        for workbench in ordered {
            let section = AutomationListSection(
                id: workbenchID(workbench.id), title: workbench.name,
                drafts: shownDrafts.filter { $0.workbenchID == workbench.id },
                items: shownItems.filter { $0.automation.scope == .workbench && $0.automation.projectID == workbench.id },
                deleted: shownDeleted.filter { $0.workbenchID == workbench.id }
            )
            if !section.isEmpty { sections.append(section) }
        }
        return sections
    }
}

// MARK: - Rows

/// A row's chip. "Disabled" is none: the dot and the "Off · " line say it.
package enum AutomationRowChip: Equatable, Sendable {
    case needsConfirmation, paused, cantRead, draft, blockedByPolicy
    /// Held while background AI is paused (#1886, spec §6.4).
    case waitingForBackgroundAI

    package var title: String {
        switch self {
        case .blockedByPolicy: "Blocked by your organization's policy"
        case .waitingForBackgroundAI: BackgroundAIConsentCopy.automationWaitingChip
        case .needsConfirmation: "Needs confirmation"
        case .paused: "Paused"
        case .cantRead: "Can't read"
        case .draft: "Draft"
        }
    }
}

package enum AutomationRowPresentation {
    /// Needs confirmation; Paused for auto-paused grants or a recipe the app
    /// turned off with a reason; Can't read for a parse error; Waiting for a
    /// recipe the background AI pause holds (`isHeld`). Waiting comes first:
    /// while paused that is why the recipe does not run on its own, ahead of
    /// an auto-paused grant (which shows again once background AI is allowed).
    package static func chips(_ item: AutomationListItem, consent: BackgroundAIConsent.State) -> [AutomationRowChip] {
        // A parse error alone, as the badges have it: nothing else is known.
        if !item.automation.parseError.isEmpty { return [.cantRead] }
        var chips: [AutomationRowChip] = []
        for badge in item.badges {
            switch badge {
            case .needsConfirmation: chips.append(.needsConfirmation)
            case .autoPaused: chips.append(.paused)
            case .parseError, .disabled: break
            }
        }
        if !item.automation.enabled, !item.automation.disabledReason.isEmpty, !chips.contains(.paused) {
            chips.append(.paused)
        }
        if !consent.isAllowed, isHeld(item) { chips.insert(.waitingForBackgroundAI, at: 0) }
        return chips
    }

    /// The triggers that start a run on their own (spec §2): the pause holds
    /// them. Go's background run triggers are these plus `catch_up`, a
    /// missed `schedule` slot. `manual` and `button` are the owner's.
    private static let backgroundTriggerKinds: Set<String> = ["schedule", "event", "sync"]

    /// A runnable recipe that grants AI and starts on its own: while
    /// background AI is paused its runs wait (Run now still runs).
    /// Known divergence (UI only): Go's `AutomationUsesAI` reads a
    /// `permissions_json` that does not decode as AI (fail closed), while
    /// `Automation.permissions` decodes it to `[]`, so such a recipe shows no
    /// Waiting here although the Go gate still holds its runs.
    package static func isHeld(_ item: AutomationListItem) -> Bool {
        item.automation.isRunnable && backgroundTriggerKinds.contains(item.automation.triggerKind)
            && AutomationAIUse.usesAI(permissions: item.automation.permissions)
    }

    /// The row's third line: the trigger and its fact. A failed last run
    /// leads with its error, so a cut line still shows it; when line 1 shows
    /// the next run (`state` is `.next`), the next run is not said again. No
    /// "Off · ": the dot and line 1 say it.
    package static func line(
        _ item: AutomationListItem, changes: [AutomationChange]?, now: Date, consent: BackgroundAIConsent.State
    ) -> String {
        let automation = item.automation
        if automation.parseError.isEmpty, item.activeRun == nil, let last = item.lastRun, isFailed(item) {
            let reason = last.error.isEmpty
                ? AutomationCardPresentation.statusText(last.status).lowercased()
                : AutomationCardPresentation.firstLine(last.error)
            return [reason, item.triggerText].filter { !$0.isEmpty }.joined(separator: " · ")
        }
        if case .next = state(item, now: now, consent: consent), automation.parseError.isEmpty, !automation.needsConfirmation,
           item.activeRun == nil, automation.triggerKind != "event" {
            let tokens = item.tokens7d > 0
                ? ["\(AutomationCardPresentation.compactTokens(item.tokens7d)) tokens this week"] : []
            return ([item.triggerText] + tokens).joined(separator: " · ")
        }
        return AutomationCardPresentation.rowDetailLine(item, changes: changes, now: now)
    }

    /// The row's on/off dot.
    package static func isOn(_ item: AutomationListItem) -> Bool {
        item.automation.enabled
    }

    /// The recipe's one-line summary: the `summary:` key, else the first
    /// sentence of the description.
    package static func summary(_ item: AutomationListItem) -> String? {
        item.automation.parseError.isEmpty ? AutomationRowSummary.summary(recipeText: item.automation.recipeText) : nil
    }

    /// The last run failed (red or orange badge): line 3 is in the warning tone.
    package static func isFailed(_ item: AutomationListItem) -> Bool {
        guard let last = item.lastRun else { return false }
        return [.red, .orange].contains(last.status.badge)
    }

    /// The compact right-hand state: chip > failed > off > last run > next run > none.
    package static func state(
        _ item: AutomationListItem, now: Date, consent: BackgroundAIConsent.State
    ) -> AutomationRowState {
        if let chip = chips(item, consent: consent).first { return .chip(chip) }
        if isFailed(item) { return .failed }
        if !isOn(item) { return .off }
        if let last = item.lastRun, let at = last.finishedAt ?? last.startedAt {
            let ago = AutomationCardPresentation.relative(now.timeIntervalSince(at)) + " ago"
            return .lastRun(word: last.status == .succeeded ? "ok" : last.status.rawValue, ago: ago)
        }
        if let next = item.automation.nextRunAt {
            let seconds = next.timeIntervalSince(now)
            return .next(seconds > 0 ? "in " + AutomationCardPresentation.relative(seconds) : "now")
        }
        return .none
    }
}

/// What a compact row shows at its right edge.
package enum AutomationRowState: Equatable, Sendable {
    case chip(AutomationRowChip), failed, off, lastRun(word: String, ago: String), next(String), none
}

// MARK: - Background AI notice (#1886, spec §6.4)

/// The one card above the Automations list while background AI is paused
/// and at least one recipe waits for it (`AutomationRowPresentation.isHeld`).
/// A recipe the organization's policy blocks does not count: its row reads
/// Blocked, not Waiting.
package struct AutomationsBackgroundAINotice: Equatable, Sendable {
    package let text: String
    /// "Allow background AI…" opens the consent screen; nil when the
    /// organization turned it off (nothing the owner can allow).
    package let actionTitle: String?
    package let isOrganization: Bool

    package static func make(
        state: BackgroundAIConsent.State,
        items: [AutomationListItem],
        isPolicyBlocked: (Automation) -> Bool
    ) -> Self? {
        guard !state.isAllowed,
              items.contains(where: { AutomationRowPresentation.isHeld($0) && !isPolicyBlocked($0.automation) })
        else { return nil }
        if state.reason == .organization {
            return Self(text: BackgroundAIConsentCopy.automationsOrgNotice, actionTitle: nil, isOrganization: true)
        }
        return Self(
            text: BackgroundAIConsentCopy.automationsNotice,
            actionTitle: BackgroundAIConsentCopy.allowAction,
            isOrganization: false
        )
    }
}
