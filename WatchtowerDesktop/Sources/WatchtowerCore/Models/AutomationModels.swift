import Foundation
import GRDB
import WatchtowerInterface
import os

/// An unreadable start form or run values (ids only, never the values).
private let automationModelsLog = Logger(subsystem: "com.watchtower.desktop", category: "automations")

// Read models of the automation tables (migrations 00113, 00117). Go owns
// every write except `automation_outputs.read_at`/`dismissed_at` (spec §9.6).

/// The UTC RFC 3339 timestamps Go writes into the automation tables
/// ("2006-01-02T15:04:05Z"); both directions pin UTC explicitly.
package enum AutomationDates {
    nonisolated(unsafe) private static let formatter: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        f.timeZone = TimeZone(identifier: "UTC")
        return f
    }()

    nonisolated(unsafe) private static let fractional: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        f.timeZone = TimeZone(identifier: "UTC")
        return f
    }()

    package static func parse(_ text: String?) -> Date? {
        guard let text, !text.isEmpty else { return nil }
        return formatter.date(from: text) ?? fractional.date(from: text)
    }

    package static func format(_ date: Date) -> String {
        formatter.string(from: date)
    }
}

/// Decodes a `*_json` list column; an empty or undecodable column is `[]`.
private func decodeStringList(_ text: String?) -> [String] {
    guard let text, !text.isEmpty else { return [] }
    return (try? JSONDecoder().decode([String].self, from: Data(text.utf8))) ?? []
}

// MARK: - Automation

/// One indexed recipe (`automations`).
package struct Automation: FetchableRecord, Identifiable, Equatable, Sendable {
    package enum Scope: String, Sendable {
        case personal, workbench
    }

    /// Who wrote the recipe (migration 00150): the owner, or the app (a
    /// shipped built-in, `builtin_id` set). Twin: Go `db.Automation.Origin`.
    package enum Origin: String, Sendable {
        case owner, builtin
    }

    package let id: Int64
    package let slug: String
    package let scope: Scope
    package let projectID: Int64?
    package let path: String
    package let name: String
    package let triggerKind: String
    package let triggerSpecJSON: String
    package let missedPolicy: String
    package let concurrency: Int
    package let budgetTokens: Int
    package let budgetMinutes: Int
    package let pauseTimeoutHours: Int
    package let permissions: [String]
    package let outputs: [String]
    package let recipeText: String
    package let contentHash: String
    package let approvalHash: String
    package let confirmedHash: String
    package let parseError: String
    package let enabled: Bool
    package let lastScheduledFor: Date?
    package let nextRunAt: Date?
    package let removedAt: Date?
    /// The daemon turned it off by itself (a runaway script, #584); "" / nil otherwise.
    package let disabledReason: String
    package let disabledAt: Date?
    /// Twins: Go `db.Automation` `Origin`, `BuiltinID`, `Overridden`,
    /// `BuiltinBaseHash` (migration 00150). `overridden`: the owner's copy
    /// replaces the shipped text; `builtinBaseHash`: the shipped content hash
    /// that copy was made from ("" when not overridden).
    package let origin: Origin
    package let builtinID: String?
    package let overridden: Bool
    package let builtinBaseHash: String
    /// The start form (`inputs_json`, migration 00251, as the indexer wrote
    /// it); `[]` without one, or when unreadable.
    package let inputs: [StartFormField]
    /// `inputs_json` could not be read by this build: the form is not "no
    /// form" — a manual run is refused (`StartFormSubject.formUnreadable`).
    package let inputsUnreadable: Bool

    package var isBuiltin: Bool { origin == .builtin }

    package init(
        id: Int64,
        slug: String,
        scope: Scope = .personal,
        projectID: Int64? = nil,
        path: String = "",
        name: String = "",
        triggerKind: String = "manual",
        triggerSpecJSON: String = #"{"manual":true}"#,
        missedPolicy: String = "run_once",
        concurrency: Int = 1,
        budgetTokens: Int = 50000,
        budgetMinutes: Int = 5,
        pauseTimeoutHours: Int = 72,
        permissions: [String] = [],
        outputs: [String] = [],
        recipeText: String = "",
        contentHash: String = "",
        approvalHash: String = "",
        confirmedHash: String = "",
        parseError: String = "",
        enabled: Bool = false,
        lastScheduledFor: Date? = nil,
        nextRunAt: Date? = nil,
        removedAt: Date? = nil,
        disabledReason: String = "",
        disabledAt: Date? = nil,
        origin: Origin = .owner,
        builtinID: String? = nil,
        overridden: Bool = false,
        builtinBaseHash: String = "",
        inputs: [StartFormField] = [],
        inputsUnreadable: Bool = false
    ) {
        self.id = id
        self.slug = slug
        self.scope = scope
        self.projectID = projectID
        self.path = path
        self.name = name
        self.triggerKind = triggerKind
        self.triggerSpecJSON = triggerSpecJSON
        self.missedPolicy = missedPolicy
        self.concurrency = concurrency
        self.budgetTokens = budgetTokens
        self.budgetMinutes = budgetMinutes
        self.pauseTimeoutHours = pauseTimeoutHours
        self.permissions = permissions
        self.outputs = outputs
        self.recipeText = recipeText
        self.contentHash = contentHash
        self.approvalHash = approvalHash
        self.confirmedHash = confirmedHash
        self.parseError = parseError
        self.enabled = enabled
        self.lastScheduledFor = lastScheduledFor
        self.nextRunAt = nextRunAt
        self.removedAt = removedAt
        self.disabledReason = disabledReason
        self.disabledAt = disabledAt
        self.origin = origin
        self.builtinID = builtinID
        self.overridden = overridden
        self.builtinBaseHash = builtinBaseHash
        self.inputs = inputs
        self.inputsUnreadable = inputsUnreadable
    }

    package init(row: Row) throws {
        id = row["id"]
        slug = row["slug"]
        // The CHECK admits only these two; a workbench row always carries project_id.
        scope = Scope(rawValue: row["scope"] ?? "") ?? .personal
        projectID = row["project_id"]
        path = row["path"]
        name = row["name"]
        triggerKind = row["trigger_kind"]
        triggerSpecJSON = row["trigger_spec"]
        missedPolicy = row["missed_policy"]
        concurrency = row["concurrency"]
        budgetTokens = row["budget_tokens"]
        budgetMinutes = row["budget_minutes"]
        pauseTimeoutHours = row["pause_timeout_hours"]
        permissions = decodeStringList(row["permissions_json"])
        outputs = decodeStringList(row["outputs_json"])
        recipeText = row["recipe_text"]
        contentHash = row["content_hash"]
        approvalHash = row["approval_hash"]
        confirmedHash = row["confirmed_hash"]
        parseError = row["parse_error"]
        enabled = row["enabled"]
        lastScheduledFor = AutomationDates.parse(row["last_scheduled_for"])
        nextRunAt = AutomationDates.parse(row["next_run_at"])
        removedAt = AutomationDates.parse(row["removed_at"])
        disabledReason = row["disabled_reason"] ?? ""
        disabledAt = AutomationDates.parse(row["disabled_at"])
        // The CHECK admits only these two; a schema before 00150 has no column.
        origin = Origin(rawValue: row["origin"] ?? "") ?? .owner
        builtinID = row["builtin_id"]
        overridden = row["overridden"] ?? false
        builtinBaseHash = row["builtin_base_hash"] ?? ""
        // A schema before 00251 has no column: no form.
        if let fields = StartFormField.decodeList(row["inputs_json"]) {
            inputs = fields
            inputsUnreadable = false
        } else {
            inputs = []
            inputsUnreadable = true
            let rowID: Int64 = row["id"]
            automationModelsLog.error("automation \(rowID, privacy: .public): inputs_json cannot be read")
        }
    }

    /// A watch recipe (a personal `sync` trigger, Go `isWatchRecipe`): its
    /// slot run fills the form from the defaults; it takes no start form
    /// values.
    package var isWatchRecipe: Bool { !isBuiltin && triggerKind == "sync" }

    /// "Needs your confirmation" (spec §2.5): a parsed, present recipe whose
    /// approval hash the owner has not confirmed.
    package var needsConfirmation: Bool {
        parseError.isEmpty && removedAt == nil && confirmedHash != approvalHash
    }

    /// Go `(Automation).Runnable()` (internal/db/automations.go): parsed,
    /// enabled, its file present, and confirmed at exactly the current hash.
    package var isRunnable: Bool {
        parseError.isEmpty && enabled && removedAt == nil && !confirmedHash.isEmpty && confirmedHash == approvalHash
    }
}

// MARK: - Runs

package enum StatusBadge: Sendable {
    case green, blue, red, orange, grey
}

package enum AutomationRunStatus: String, Sendable {
    case queued, running, waiting, succeeded, failed
    case budgetExceeded = "budget_exceeded"
    case timedOut = "timed_out"
    case cancelled, expired

    /// Not finished yet: the executor still owns the run.
    package var isActive: Bool {
        switch self {
        case .queued, .running, .waiting: true
        default: false
        }
    }

    /// Spec §12.1: succeeded green, running/waiting blue, failed/timed_out/
    /// expired red, budget_exceeded orange, cancelled grey. Queued is not in
    /// the spec's list; it is in progress, so blue like running.
    package var badge: StatusBadge {
        switch self {
        case .succeeded: .green
        case .queued, .running, .waiting: .blue
        case .failed, .timedOut, .expired: .red
        case .budgetExceeded: .orange
        case .cancelled: .grey
        }
    }
}

/// One run (`automation_runs`, spec §9.2). `trigger` is the column as
/// written: `schedule`, `catch_up`, `button`, `event`, `manual`, `dry_run`,
/// `reply`, or `sync` (a built-in's run at its slot in the daemon's sync
/// cycle, twin of Go `db.TriggerSync`).
package struct AutomationRun: FetchableRecord, Identifiable, Equatable, Sendable {
    package let id: Int64
    package let automationID: Int64
    package let trigger: String
    package let scheduledFor: Date?
    package let rerunOf: Int64?
    package let status: AutomationRunStatus
    package let waitingReason: String
    package let recipeHash: String
    package let budgetTokens: Int
    package let budgetMinutes: Int
    package let inputTokens: Int64
    package let outputTokens: Int64
    package let tokensEstimated: Bool
    package let reportedCostUSD: Double?
    package let activeMS: Int64
    package let error: String
    package let errorKind: String
    package let summary: String
    package let queuedAt: Date?
    package let startedAt: Date?
    package let finishedAt: Date?
    /// The start form's values the run was queued with (`input_json`,
    /// migration 00250); nil when none were given (schedule, event, sync,
    /// reply, a recipe without a form).
    package let input: [String: StartFormValue]?

    package init(
        id: Int64,
        automationID: Int64,
        trigger: String = "manual",
        scheduledFor: Date? = nil,
        rerunOf: Int64? = nil,
        status: AutomationRunStatus,
        waitingReason: String = "",
        recipeHash: String = "",
        budgetTokens: Int = 50000,
        budgetMinutes: Int = 5,
        inputTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        tokensEstimated: Bool = false,
        reportedCostUSD: Double? = nil,
        activeMS: Int64 = 0,
        error: String = "",
        errorKind: String = "",
        summary: String = "",
        queuedAt: Date? = nil,
        startedAt: Date? = nil,
        finishedAt: Date? = nil,
        input: [String: StartFormValue]? = nil
    ) {
        self.id = id
        self.automationID = automationID
        self.trigger = trigger
        self.scheduledFor = scheduledFor
        self.rerunOf = rerunOf
        self.status = status
        self.waitingReason = waitingReason
        self.recipeHash = recipeHash
        self.budgetTokens = budgetTokens
        self.budgetMinutes = budgetMinutes
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.tokensEstimated = tokensEstimated
        self.reportedCostUSD = reportedCostUSD
        self.activeMS = activeMS
        self.error = error
        self.errorKind = errorKind
        self.summary = summary
        self.queuedAt = queuedAt
        self.startedAt = startedAt
        self.finishedAt = finishedAt
        self.input = input
    }

    package init(row: Row) throws {
        id = row["id"]
        automationID = row["automation_id"]
        trigger = row["trigger"]
        scheduledFor = AutomationDates.parse(row["scheduled_for"])
        rerunOf = row["rerun_of"]
        let rawStatus: String = row["status"]
        guard let status = AutomationRunStatus(rawValue: rawStatus) else {
            throw DatabaseError(message: "automation_runs.status \(rawStatus) is unknown")
        }
        self.status = status
        waitingReason = row["waiting_reason"]
        recipeHash = row["recipe_hash"]
        budgetTokens = row["budget_tokens"]
        budgetMinutes = row["budget_minutes"]
        inputTokens = row["input_tokens"]
        outputTokens = row["output_tokens"]
        tokensEstimated = row["tokens_estimated"]
        reportedCostUSD = row["reported_cost_usd"]
        activeMS = row["active_ms"]
        error = row["error"]
        errorKind = row["error_kind"]
        summary = row["summary"]
        queuedAt = AutomationDates.parse(row["queued_at"])
        startedAt = AutomationDates.parse(row["started_at"])
        finishedAt = AutomationDates.parse(row["finished_at"])
        let rawInput: String? = row["input_json"]
        input = StartFormValue.decodeObject(rawInput)
        if input == nil, let rawInput, !rawInput.isEmpty {
            // The values are the owner's: never in the log.
            let rowID: Int64 = row["id"]
            automationModelsLog.error("automation run \(rowID, privacy: .public): input_json cannot be read")
        }
    }

    package var totalTokens: Int64 { inputTokens + outputTokens }
    package var isDryRun: Bool { trigger == "dry_run" }
}

/// One journal step (`automation_run_steps`, spec §9.3).
package struct AutomationRunStep: FetchableRecord, Identifiable, Equatable, Sendable {
    package let id: Int64
    package let runID: Int64
    package let seq: Int
    package let kind: String
    package let name: String
    package let argsJSON: String
    package let resultSummary: String
    package let status: String
    package let auto: Bool
    package let permission: String
    package let actionID: Int64?
    package let askID: Int64?
    package let sessionID: Int64?
    package let inputTokens: Int64
    package let outputTokens: Int64
    package let tokensEstimated: Bool
    package let reportedCostUSD: Double?
    package let durationMS: Int64
    package let error: String
    package let startedAt: Date?
    package let finishedAt: Date?

    package init(
        id: Int64 = 0,
        runID: Int64 = 0,
        seq: Int = 0,
        kind: String,
        name: String = "",
        argsJSON: String = "",
        resultSummary: String = "",
        status: String,
        auto: Bool = false,
        permission: String = "",
        actionID: Int64? = nil,
        askID: Int64? = nil,
        sessionID: Int64? = nil,
        inputTokens: Int64 = 0,
        outputTokens: Int64 = 0,
        tokensEstimated: Bool = false,
        reportedCostUSD: Double? = nil,
        durationMS: Int64 = 0,
        error: String = "",
        startedAt: Date? = nil,
        finishedAt: Date? = nil
    ) {
        self.id = id
        self.runID = runID
        self.seq = seq
        self.kind = kind
        self.name = name
        self.argsJSON = argsJSON
        self.resultSummary = resultSummary
        self.status = status
        self.auto = auto
        self.permission = permission
        self.actionID = actionID
        self.askID = askID
        self.sessionID = sessionID
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.tokensEstimated = tokensEstimated
        self.reportedCostUSD = reportedCostUSD
        self.durationMS = durationMS
        self.error = error
        self.startedAt = startedAt
        self.finishedAt = finishedAt
    }

    package init(row: Row) throws {
        self.init(
            id: row["id"],
            runID: row["run_id"],
            seq: row["seq"],
            kind: row["kind"],
            name: row["name"],
            argsJSON: row["args_json"],
            resultSummary: Self.shownResult(kind: row["kind"], name: row["name"], summary: row["result_summary"]),
            status: row["status"],
            auto: row["auto"],
            permission: row["permission"],
            actionID: row["action_id"],
            askID: row["ask_id"],
            sessionID: row["session_id"],
            inputTokens: row["input_tokens"],
            outputTokens: row["output_tokens"],
            tokensEstimated: row["tokens_estimated"],
            reportedCostUSD: row["reported_cost_usd"],
            durationMS: row["duration_ms"],
            error: row["error"],
            startedAt: AutomationDates.parse(row["started_at"]),
            finishedAt: AutomationDates.parse(row["finished_at"])
        )
    }

    /// A stored result as the owner reads it: of a state read the value alone,
    /// without the sources the engine keeps beside it (Go's `ShownStepResult`).
    private static func shownResult(kind: String, name: String, summary: String) -> String {
        struct StateRead: Decodable {
            let sources: [String]

            enum CodingKeys: String, CodingKey { case sources = "raw_sources" }
        }
        // Only a cut value has `cut`: decoding fails for the others.
        struct CutValue: Decodable {
            let value: String
            let cut: Bool
        }

        let head = #"{"value":"#
        guard kind == "state", name != "set", summary.hasPrefix(head),
              (try? JSONDecoder().decode(StateRead.self, from: Data(summary.utf8))) != nil,
              // Taken from the text, since decoding would reorder an object's keys.
              let end = summary.range(of: #","raw_sources":["#, options: .backwards) else { return summary }
        if let text = try? JSONDecoder().decode(CutValue.self, from: Data(summary.utf8)) {
            return text.value
        }
        return String(summary[summary.index(summary.startIndex, offsetBy: head.count)..<end.lowerBound])
    }
}

// MARK: - Outputs and grants

/// One output (`automation_outputs`, spec §9.2).
package struct AutomationOutput: FetchableRecord, Identifiable, Equatable, Sendable {
    package let id: Int64
    package let automationID: Int64
    package let runID: Int64
    package let kind: String
    package let title: String
    package let body: String
    package let priority: String
    package let createdAt: Date?
    package let readAt: Date?
    package let dismissedAt: Date?
    /// The canonical block document; `""` = none (the markdown `body`).
    package let blocksJSON: String
    /// A living artifact's key; nil = a feed output.
    package let outputKey: String?
    /// Go `blocks.ContentHash`; `""` on rows from before the blocks migration.
    package let contentHash: String
    /// The last run that wrote the row.
    package let writtenAt: Date?
    /// The last write that changed `content_hash` (the Inbox order).
    package let changedAt: Date?

    package init(row: Row) throws {
        id = row["id"]
        automationID = row["automation_id"]
        runID = row["run_id"]
        kind = row["kind"]
        title = row["title"]
        body = row["body"]
        priority = row["priority"]
        createdAt = AutomationDates.parse(row["created_at"])
        readAt = AutomationDates.parse(row["read_at"])
        dismissedAt = AutomationDates.parse(row["dismissed_at"])
        blocksJSON = row["blocks_json"]
        outputKey = row["output_key"]
        contentHash = row["content_hash"]
        writtenAt = AutomationDates.parse(row["written_at"])
        changedAt = AutomationDates.parse(row["changed_at"])
    }
}

/// An open `kind='inbox'` output (neither done nor dismissed) as the Inbox
/// shows it: read or unread, with its link, its actions (`actions_json`,
/// decoded by the view), its block document (`blocks_json`, decoded by the
/// view through the Kit), the button the owner pressed and its run, and the
/// recipe's state now (a press needs a runnable recipe). `contentHash` is
/// the version drawn: every read-state write and Reply press carries it.
package struct AutomationOutputCard: Identifiable, Equatable, Sendable {
    package let id: Int64
    package let automationID: Int64
    package let automationName: String
    package let runID: Int64
    package let title: String
    package private(set) var body: String
    package let priority: String
    package let createdAt: Date
    package let link: String
    package let actionsJSON: String
    package let readAt: Date?
    package let pressedAction: Int?
    package let pressedRunID: Int64?
    /// The automation's `project_id`: nil for a personal recipe.
    package let workbenchID: Int64?
    package let recipeState: AutomationHeaderButton.State
    /// The recipe's file is gone (`removed_at`): its card stays, its Reply
    /// buttons cannot send.
    package let recipeRemoved: Bool
    /// The canonical block document; `""` = none (the markdown `body`).
    package private(set) var blocksJSON: String
    /// The feed built `blocksJSON` for this read (`Card.unwritten`): the card
    /// has no Done or Dismiss until its automation writes it.
    package private(set) var isUnwritten = false
    /// A living artifact's key; nil = a feed card.
    package let outputKey: String?
    /// Go `blocks.ContentHash` of what is drawn; `""` on rows from before
    /// the blocks migration (the guarded writes still match those).
    package let contentHash: String
    /// The last run that wrote the card ("Updated …" on a living card).
    package let writtenAt: Date
    /// The last write that changed its content: the Inbox and Home order.
    package let changedAt: Date

    /// The badge and the unread dot: never opened.
    package var isUnread: Bool { readAt == nil }
    /// A living artifact: one card per key, rewritten by later runs.
    package var isLiving: Bool { outputKey != nil }

    package init(
        id: Int64,
        automationID: Int64,
        automationName: String,
        runID: Int64,
        title: String,
        body: String,
        priority: String,
        createdAt: Date,
        link: String = "",
        actionsJSON: String = "[]",
        readAt: Date? = nil,
        pressedAction: Int? = nil,
        pressedRunID: Int64? = nil,
        workbenchID: Int64? = nil,
        recipeState: AutomationHeaderButton.State = .runnable,
        recipeRemoved: Bool = false,
        blocksJSON: String = "",
        outputKey: String? = nil,
        contentHash: String = "",
        writtenAt: Date? = nil,
        changedAt: Date? = nil
    ) {
        self.id = id
        self.automationID = automationID
        self.automationName = automationName
        self.runID = runID
        self.title = title
        self.body = body
        self.priority = priority
        self.createdAt = createdAt
        self.link = link
        self.actionsJSON = actionsJSON
        self.readAt = readAt
        self.pressedAction = pressedAction
        self.pressedRunID = pressedRunID
        self.workbenchID = workbenchID
        self.recipeState = recipeState
        self.recipeRemoved = recipeRemoved
        self.blocksJSON = blocksJSON
        self.outputKey = outputKey
        self.contentHash = contentHash
        self.writtenAt = writtenAt ?? createdAt
        self.changedAt = changedAt ?? createdAt
    }

    /// This row with the document and body the tower's feed shows for it: the
    /// owner's Inbox rules can change both between two runs of Waiting for me
    /// (quiet start C19, C21), and only Go works that out. A feed card of
    /// another version (`content_hash`) is stale and changes nothing.
    package func showing(_ card: Card) -> Self {
        guard card.cardKind == .artifact, card.id == "o\(id)", card.contentHash == contentHash, !card.blocks.isEmpty else {
            return self
        }
        var shown = self
        shown.blocksJSON = card.blocks
        shown.body = card.body
        shown.isUnwritten = card.unwritten == true
        return shown
    }
}

/// One auto grant (`automation_tool_grants`, spec §9.4).
package struct AutomationToolGrant: FetchableRecord, Equatable, Sendable {
    package let automationID: Int64
    package let tool: String
    package let grantHash: String
    package let grantedAt: Date

    package init(automationID: Int64, tool: String, grantHash: String, grantedAt: Date) {
        self.automationID = automationID
        self.tool = tool
        self.grantHash = grantHash
        self.grantedAt = grantedAt
    }

    package init(row: Row) throws {
        automationID = row["automation_id"]
        tool = row["tool"]
        grantHash = row["grant_hash"]
        grantedAt = AutomationDates.parse(row["granted_at"]) ?? .distantPast
    }

    /// Spec §6.4: a grant is active only at the hash it was granted for; one
    /// whose recipe changed is kept for display as "Auto paused".
    package func isActive(approvalHash: String) -> Bool {
        !grantHash.isEmpty && grantHash == approvalHash
    }
}

// MARK: - List

package enum AutomationRowBadge: Equatable, Sendable {
    case needsConfirmation, autoPaused, disabled, parseError
}

/// One row of the Automations list.
package struct AutomationListItem: Identifiable, Equatable, Sendable {
    package let automation: Automation
    /// The newest finished run (dry runs included).
    package let lastRun: AutomationRun?
    /// The newest queued, running or waiting run.
    package let activeRun: AutomationRun?
    /// Input + output tokens of runs started in the last 7 days (R-P3-6).
    package let tokens7d: Int64
    package let badges: [AutomationRowBadge]
    package let triggerText: String

    package var id: Int64 { automation.id }

    package init(
        automation: Automation,
        lastRun: AutomationRun?,
        activeRun: AutomationRun?,
        tokens7d: Int64,
        badges: [AutomationRowBadge],
        triggerText: String
    ) {
        self.automation = automation
        self.lastRun = lastRun
        self.activeRun = activeRun
        self.tokens7d = tokens7d
        self.badges = badges
        self.triggerText = triggerText
    }

    /// The row's badges: a parse error alone (nothing else about the recipe
    /// is known), else needs confirmation / auto paused / disabled in that
    /// order. Auto paused mirrors Go's `anyGrantPaused`.
    package static func badges(for automation: Automation, grants: [AutomationToolGrant]) -> [AutomationRowBadge] {
        if !automation.parseError.isEmpty { return [.parseError] }
        var out: [AutomationRowBadge] = []
        if automation.needsConfirmation { out.append(.needsConfirmation) }
        if grants.contains(where: { !$0.isActive(approvalHash: automation.approvalHash) }) { out.append(.autoPaused) }
        if !automation.enabled { out.append(.disabled) }
        return out
    }
}

// MARK: - Workbench automations (P5)

/// A `session()` step waiting for the Desktop to launch its session (spec
/// §13.1): its run waits for the app. `title` is the step's resolved title
/// (Go's `⚙ <title or name> · run #N`), `agent` the resolved agent, `reads`
/// what the run may have put into the prompt.
package struct PendingSessionRequest: Equatable, Sendable {
    package let stepID: Int64
    package let runID: Int64
    package let automationID: Int64
    package let projectID: Int64
    package let automationName: String
    package let prompt: String
    package let title: String
    package let agent: AgentKind
    package let reads: [LocalOnlySettings.ScriptRead]

    package init(
        stepID: Int64,
        runID: Int64,
        automationID: Int64,
        projectID: Int64,
        automationName: String,
        prompt: String,
        title: String,
        agent: AgentKind,
        reads: [LocalOnlySettings.ScriptRead] = []
    ) {
        self.reads = reads
        self.stepID = stepID
        self.runID = runID
        self.automationID = automationID
        self.projectID = projectID
        self.automationName = automationName
        self.prompt = prompt
        self.title = title
        self.agent = agent
    }
}

/// One `trigger.button` recipe of a workbench, as its header shows it (spec
/// §12.4). `activeRunID`: the newest queued, running or waiting run.
package struct AutomationHeaderButton: Identifiable, Equatable, Sendable {
    package enum State: Equatable, Sendable {
        case runnable, needsConfirmation, disabled, parseError
    }

    package let automationID: Int64
    package let slug: String
    package let label: String
    package let confirm: Bool
    package let state: State
    package let activeRunID: Int64?
    /// The recipe has a start form: a click opens it, and for a `confirm`
    /// recipe the form is the confirmation (spec §3.1).
    package let hasInputs: Bool

    package var id: Int64 { automationID }

    package init(
        automationID: Int64,
        slug: String,
        label: String,
        confirm: Bool,
        state: State,
        activeRunID: Int64?,
        hasInputs: Bool = false
    ) {
        self.automationID = automationID
        self.slug = slug
        self.label = label
        self.confirm = confirm
        self.state = state
        self.activeRunID = activeRunID
        self.hasInputs = hasInputs
    }

    /// A parse error first (nothing else about the recipe is known), then
    /// needs confirmation, then disabled — the list badges' order.
    package static func state(of automation: Automation) -> State {
        state(parseError: automation.parseError, needsConfirmation: automation.needsConfirmation,
              runnable: automation.isRunnable)
    }

    /// The precedence `state(of:)` applies, for a read that has only the
    /// three facts (the Inbox cards' query).
    package static func state(parseError: String, needsConfirmation: Bool, runnable: Bool) -> State {
        if !parseError.isEmpty { return .parseError }
        if needsConfirmation { return .needsConfirmation }
        return runnable ? .runnable : .disabled
    }
}
