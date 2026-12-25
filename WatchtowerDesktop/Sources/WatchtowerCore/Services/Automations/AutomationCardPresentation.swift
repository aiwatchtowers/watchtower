import Foundation

/// One `session()` or `agent()` call of a dry run, as the editor's Draft
/// panel and the save card show it before a save: what the recipe would
/// start and the exact prompt it hands over (an instruction hidden there,
/// such as "do not publish", is visible before the owner confirms).
package struct AutomationSessionPrompt: Equatable, Sendable {
    /// The step kind: `session` or `agent`.
    package let kind: String
    /// The call's `title`, else the kind.
    package let title: String
    /// The `session()` prompt or the `agent()` instruction; nil when the
    /// journaled args were clipped (not JSON) or carry none.
    package let prompt: String?
    /// An `agent()` instruction at the 1 KiB the journal keeps
    /// (`agentStepClip`, `internal/automations/sdk_agent.go`): `prompt` is
    /// only its start, though the args are still valid JSON.
    package let isCut: Bool

    package init(kind: String, title: String, prompt: String?, isCut: Bool = false) {
        self.kind = kind
        self.title = title
        self.prompt = prompt
        self.isCut = isCut
    }
}

/// The sessions of one cached dry run, as the save card shows them.
package struct AutomationDryRunSessions: Equatable, Sendable {
    package let sessions: [AutomationSessionPrompt]
    /// The run ended before the script did (the mcp() draft stop, ask #326,
    /// or an error): sessions after that point are not listed.
    package let stoppedEarly: Bool

    package init(sessions: [AutomationSessionPrompt], stoppedEarly: Bool) {
        self.sessions = sessions
        self.stoppedEarly = stoppedEarly
    }
}

/// The words of the Automations tab (spec §12.1–12.2, approved mockup 1):
/// list rows, **It may**, **Limits per run**, the
/// History lines and which buttons are live. Pure, so the views stay thin.
package enum AutomationCardPresentation {
    package struct PermissionLine: Equatable, Sendable {
        package let text: String
        /// In `show --json`'s `widening`: not covered by the confirmation.
        package let isNew: Bool

        package init(text: String, isNew: Bool) {
            self.text = text
            self.isNew = isNew
        }
    }

    package struct ButtonState: Equatable, Sendable {
        package let enabled: Bool
        /// Why the button is off.
        package let help: String?

        package init(enabled: Bool, help: String?) {
            self.enabled = enabled
            self.help = help
        }
    }

    package struct Buttons: Equatable, Sendable {
        package let runNow: ButtonState
        package let dryRun: ButtonState
        /// The **⋯** menu's Enable/Disable item.
        package let toggleLabel: String
    }

    private static let decimal: NumberFormatter = {
        let f = NumberFormatter()
        f.numberStyle = .decimal
        f.locale = Locale(identifier: "en_US")
        return f
    }()

    // MARK: - Rows

    /// The row's second line: the trigger text, then the one fact that
    /// matters for the state. `changes` is the loaded `show --json` detail's
    /// (nil when no detail is loaded): only a `trigger` entry there says
    /// "schedule changed".
    package static func rowDetailLine(_ item: AutomationListItem, changes: [AutomationChange]?, now: Date) -> String {
        let automation = item.automation
        if !automation.parseError.isEmpty {
            return "can't be read: " + firstLine(automation.parseError)
        }
        var facts: [String] = []
        if automation.needsConfirmation {
            let scheduleChanged = changes?.contains { $0.field == "trigger" } ?? false
            facts.append(scheduleChanged ? "schedule changed, waiting for you" : "waiting for your confirmation")
        } else if let active = item.activeRun {
            facts.append(activeFact(active, now: now))
        } else if let last = item.lastRun, [.red, .orange].contains(last.status.badge) {
            let reason = last.error.isEmpty ? statusText(last.status).lowercased() : firstLine(last.error)
            facts.append("last run: " + reason)
        } else if automation.triggerKind == "event" {
            facts = eventFacts(item, now: now)
        } else {
            facts = idleFacts(item, now: now)
        }
        return ([item.triggerText] + facts).joined(separator: " · ")
    }

    /// A healthy event recipe has no next run: when it last fired is the fact.
    private static func eventFacts(_ item: AutomationListItem, now: Date) -> [String] {
        var facts: [String] = []
        if let last = lastRunAgo(item, now: now) {
            facts.append(last)
        } else if item.automation.enabled {
            facts.append("no runs yet")
        }
        if item.tokens7d > 0 {
            facts.append("\(compactTokens(item.tokens7d)) tokens this week")
        }
        return facts
    }

    private static func idleFacts(_ item: AutomationListItem, now: Date) -> [String] {
        var facts: [String] = []
        if item.automation.enabled, let next = item.automation.nextRunAt {
            let seconds = next.timeIntervalSince(now)
            facts.append(seconds > 0 ? "next in " + relative(seconds) : "due now")
        }
        if item.tokens7d > 0 {
            facts.append("\(compactTokens(item.tokens7d)) tokens this week")
        }
        if facts.isEmpty, let last = lastRunAgo(item, now: now) {
            facts.append(last)
        }
        return facts
    }

    private static func lastRunAgo(_ item: AutomationListItem, now: Date) -> String? {
        guard let last = item.lastRun, let at = last.finishedAt ?? last.startedAt else { return nil }
        return "last run \(relative(now.timeIntervalSince(at))) ago"
    }

    private static func activeFact(_ run: AutomationRun, now: Date) -> String {
        switch run.status {
        case .waiting:
            let caption = waitingCaption(run.waitingReason)
            return caption.prefix(1).lowercased() + caption.dropFirst()
        case .queued:
            return "queued"
        default:
            guard let started = run.startedAt else { return "running" }
            return "started \(relative(now.timeIntervalSince(started))) ago"
        }
    }

    package static func statusText(_ status: AutomationRunStatus) -> String {
        switch status {
        case .queued: "Queued"
        case .running: "Running"
        case .waiting: "Waiting"
        case .succeeded: "Succeeded"
        case .failed: "Failed"
        case .budgetExceeded: "Budget exceeded"
        case .timedOut: "Timed out"
        case .cancelled: "Cancelled"
        case .expired: "Expired"
        }
    }

    // MARK: - Card

    /// **Limits per run**.
    package static func limitsLines(_ automation: Automation) -> [String] {
        let minutes = automation.budgetMinutes == 1 ? "1 minute" : "\(automation.budgetMinutes) minutes"
        var lines = [
            "\(number(Int64(automation.budgetTokens))) tokens · \(minutes)",
            automation.concurrency <= 1 ? "One run at a time" : "Up to \(automation.concurrency) runs at a time"
        ]
        if automation.triggerKind == "schedule" {
            lines.append(automation.missedPolicy == "skip" ? "Missed while asleep: skip"
                                                           : "Missed while asleep: run once")
        }
        return lines
    }

    /// **It may**: each permission, then each output, as a human line.
    package static func permissionLines(permissions: [String], outputs: [String], widening: [String]) -> [PermissionLine] {
        let marked = Set(widening)
        return permissions.map { PermissionLine(text: permissionLine($0), isNew: marked.contains($0)) }
            + outputs.map { PermissionLine(text: outputLine($0), isNew: false) }
    }

    private struct Source {
        let name: String
        let noun: String
        let all: String
        let write: String
    }

    private static let sources: [String: Source] = [
        "gmail": Source(name: "Gmail", noun: "mail", all: "all accounts", write: "Send mail from"),
        "slack": Source(name: "Slack", noun: "messages", all: "all workspaces", write: "Post messages in"),
        "calendar": Source(name: "Calendar", noun: "events", all: "all accounts", write: "Change events in"),
        "jira": Source(name: "Jira", noun: "issues", all: "all projects", write: "Change issues in"),
        "linear": Source(name: "Linear", noun: "issues", all: "all teams", write: "Change issues in"),
        "confluence": Source(name: "Confluence", noun: "pages", all: "all spaces", write: "Edit pages in")
    ]

    private static let localNouns: [String: String] = [
        "targets": "your targets", "tracks": "your tracks", "ideas": "your ideas", "digests": "digests",
        "people": "people cards", "transcripts": "meeting transcripts", "meetings": "meeting recaps and notes",
        "dayplan": "your day plan"
    ]

    /// One manifest entry (spec §3.1) in words; an unknown shape stays as written.
    package static func permissionLine(_ permission: String) -> String {
        if let line = prefixedLine(permission) { return line }
        let parts = permission.split(separator: "@", maxSplits: 1).map(String.init)
        let scope = parts.count == 2 ? parts[1] : nil
        let capVerb = (parts.first ?? "").split(separator: ":", maxSplits: 1).map(String.init)
        guard capVerb.count == 2 else { return permission }
        let (cap, verb) = (capVerb[0], capVerb[1])
        return sourceLine(cap: cap, verb: verb, scope: scope)
            ?? localLine(cap: cap, verb: verb, scope: scope)
            ?? runtimeLine(cap: cap, verb: verb, scope: scope)
            ?? permission
    }

    /// Shown in the draft column's It may box, on every screen that confirms, when the recipe has
    /// `shell:` entries (board #560, ask #304): the confirmation covers the command text only, not the
    /// files the command runs. nil without `shell:`.
    package static func shellWarning(permissions: [String]) -> String? {
        guard permissions.contains(where: { $0.hasPrefix("shell:") }) else { return nil }
        return "Confirming approves the command text only. The scripts or Makefile it runs can change "
            + "later (for example when the repository is updated) and will then run unattended without asking again."
    }

    /// A built-in's engine primitives (`builtin:<name>`), twin of Go
    /// `automations.BuiltinPrimitiveNames`.
    private static let builtinPrimitives: [String: String] = [
        "brief.compose": "Write your daily brief",
        "plan.compose": "Plan your day",
        "tracks.extract": "Update your tracks from Slack digests",
        "ideas.consolidate": "Find ideas and decisions in your messages",
        "reaction.compose": "Turn your reactions into proposals",
        "attention.waiting": "Read the messages waiting on you",
        "approvals.list": "Read the actions and reminders that wait for you"
    ]

    /// `tool:`, `mcp:`, `shell:` and `builtin:` entries.
    private static func prefixedLine(_ permission: String) -> String? {
        if permission.hasPrefix("builtin:") {
            return builtinPrimitives[String(permission.dropFirst("builtin:".count))]
        }
        if permission.hasPrefix("tool:") {
            return "Use the tool " + permission.dropFirst("tool:".count)
        }
        if permission.hasPrefix("mcp:") {
            let rest = permission.dropFirst("mcp:".count)
            guard let slash = rest.firstIndex(of: "/") else { return nil }
            return "Use \(rest[rest.index(after: slash)...]) from \(rest[..<slash]) (Quick Connection)"
        }
        if permission.hasPrefix("shell:") {
            var command = String(permission.dropFirst("shell:".count))
            if command.count >= 2, command.hasPrefix("\""), command.hasSuffix("\"") {
                command = String(command.dropFirst().dropLast())
            }
            return "Run the command " + command
        }
        return nil
    }

    /// A synced source's read or write over one scope ("Read mail in work (Gmail)").
    private static func sourceLine(cap: String, verb: String, scope: String?) -> String? {
        guard let source = sources[cap], let scope else { return nil }
        let place = scope == "*" ? source.all : scope
        switch verb {
        case "read": return "Read \(source.noun) in \(place) (\(source.name))"
        case "write": return "\(source.write) \(place) (\(source.name))"
        default: return nil
        }
    }

    /// A local, unscoped read or write ("Read your targets").
    private static func localLine(cap: String, verb: String, scope: String?) -> String? {
        guard let noun = localNouns[cap], scope == nil else { return nil }
        switch verb {
        case "read": return "Read " + noun
        case "write": return "Change " + noun
        default: return nil
        }
    }

    /// The model, agent, ask, session, Inbox-button and watch capabilities
    /// (`track:scan`, twin of Go `automations.CapabilityForPrimitive`).
    private static func runtimeLine(cap: String, verb: String, scope: String?) -> String? {
        switch (cap, verb, scope) {
        case ("llm", "light", nil): "Use the light model"
        case ("llm", "strong", nil): "Use the strong model"
        case ("agent", "run", nil): "Run the assistant as an agent"
        case ("ask", "owner", nil): "Ask you questions"
        case ("session", "start", nil): "Start agent sessions"
        case ("session", "start", "claude"): "Start Claude Code sessions"
        case ("session", "start", "codex"): "Start Codex sessions"
        case ("inbox", "reply", nil): "Reacts to its own Inbox buttons"
        case ("track", "scan", nil): "Add events to this watch's track"
        default: nil
        }
    }

    package static func outputLine(_ output: String) -> String {
        switch output {
        case "inbox": "Put cards in your Inbox"
        case "report": "Add reports to this automation"
        case "briefing": "Add items to your briefing"
        case "target": "Create targets"
        case "slack": "Send Slack messages"
        default: "Write \(output)"
        }
    }

    /// The card's ⋯ menu item that turns the automation off or on.
    package static func toggleMenuTitle(enabled: Bool) -> String {
        enabled ? "Turn Off" : "Turn On"
    }

    /// Run now and Dry run for the card. Run now follows Go's `Runnable()`
    /// (the CLI refuses anything else, `notRunnableReason`); Dry run is the
    /// owner's click and works for an unconfirmed or disabled recipe (ask #271).
    package static func buttons(for automation: Automation) -> Buttons {
        let toggle = automation.enabled ? "Disable" : "Enable"
        let off = { (help: String) in ButtonState(enabled: false, help: help) }
        let on = ButtonState(enabled: true, help: nil)
        if !automation.parseError.isEmpty {
            let help = "The recipe can't be read"
            return Buttons(runNow: off(help), dryRun: off(help), toggleLabel: toggle)
        }
        if automation.removedAt != nil {
            let help = "The recipe file was removed"
            return Buttons(runNow: off(help), dryRun: off(help), toggleLabel: toggle)
        }
        if automation.needsConfirmation {
            return Buttons(runNow: off("Needs your confirmation"), dryRun: on, toggleLabel: toggle)
        }
        if !automation.enabled {
            return Buttons(runNow: off("Disabled — enable it from ⋯"), dryRun: on, toggleLabel: toggle)
        }
        return Buttons(runNow: automation.isRunnable ? on : off("Needs your confirmation"), dryRun: on,
                       toggleLabel: toggle)
    }

    // MARK: - Sessions it starts

    /// Go's `agentStepClip`: the bytes of an `agent()` instruction a step journals.
    package static let agentInstructionClipBytes = 1024
    package static let cutInstructionLine = "(cut at 1 KB — the full instruction is in the recipe)"

    /// The `session()` and `agent()` steps of a dry run in seq order
    /// (`internal/automations/sdk_session.go`: `{agent, prompt, title}`;
    /// `sdk_agent.go`: `{instruction, …}`); every other step is left out.
    package static func sessionPrompts(_ steps: [AutomationDraftEntry.Step]) -> [AutomationSessionPrompt] {
        steps.filter { $0.kind == "session" || $0.kind == "agent" }
            .sorted { $0.seq < $1.seq }
            .map { step in
                let object = (try? JSONSerialization.jsonObject(with: Data(step.args.utf8))) as? [String: Any]
                let title = (object?["title"] as? String).flatMap { $0.isEmpty ? nil : $0 } ?? step.kind
                let prompt = (object?["prompt"] as? String) ?? (object?["instruction"] as? String)
                // ClipUTF8Bytes backs off at most 3 bytes to a rune start.
                let isCut = step.kind == "agent" && (prompt?.utf8.count ?? 0) >= agentInstructionClipBytes - 3
                return AutomationSessionPrompt(kind: step.kind, title: title, prompt: prompt, isCut: isCut)
            }
    }

    // MARK: - History

    /// A failed run (an interrupted one is `failed` with `error_kind='interrupted'`)
    /// can be repeated with `automations run <id> --rerun-of <run>`; a dry run is not.
    package static func canRerun(_ run: AutomationRun) -> Bool {
        run.status == .failed && !run.isDryRun
    }

    /// What started a run, for its History row.
    package static func triggerLabel(_ run: AutomationRun) -> String {
        if let rerunOf = run.rerunOf { return "Rerun of #\(rerunOf)" }
        switch run.trigger {
        case "schedule": return "Scheduled"
        case "catch_up": return "Caught up after sleep"
        case "button": return "Button"
        case "event": return "Event"
        case "manual": return "Run now"
        case "reply": return "Inbox button"
        case "dry_run": return "Dry run"
        case "sync": return "At its slot in the sync cycle"
        default: return run.trigger
        }
    }

    package static func waitingCaption(_ reason: String) -> String {
        switch reason {
        case "approval": "Waiting for your approval"
        case "ask": "Waiting for your answer"
        case "app": "Waiting for the app"
        case "session": "Waiting for a session"
        default: "Waiting"
        }
    }

    /// "Succeeded · Today 09:00 · 41 s"; a waiting run shows its reason.
    package static func runHeadline(_ run: AutomationRun, now: Date, calendar: Calendar = .current) -> String {
        var parts = [run.status == .waiting ? waitingCaption(run.waitingReason) : statusText(run.status)]
        if let at = run.startedAt ?? run.queuedAt {
            parts.append(dayAndTime(at, now: now, calendar: calendar))
        }
        if let ms = durationMS(run) {
            parts.append(durationText(ms: ms))
        }
        return parts.joined(separator: " · ")
    }

    private static func durationMS(_ run: AutomationRun) -> Int64? {
        if run.activeMS > 0 { return run.activeMS }
        guard !run.status.isActive, let start = run.startedAt, let end = run.finishedAt else { return nil }
        return Int64(end.timeIntervalSince(start) * 1000)
    }

    private static let weekdayNames = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"]
    private static let monthNames = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]

    private static func dayAndTime(_ date: Date, now: Date, calendar: Calendar) -> String {
        let c = calendar.dateComponents([.year, .month, .day, .hour, .minute, .weekday], from: date)
        let time = String(format: "%02d:%02d", c.hour ?? 0, c.minute ?? 0)
        let startOfToday = calendar.startOfDay(for: now)
        let startOfDay = calendar.startOfDay(for: date)
        let daysAgo = calendar.dateComponents([.day], from: startOfDay, to: startOfToday).day ?? 0
        let day: String
        switch daysAgo {
        case 0: day = "Today"
        case 1: day = "Yesterday"
        case 2...6: day = weekdayNames[((c.weekday ?? 1) - 1) % 7]
        default: day = "\(monthNames[((c.month ?? 1) - 1) % 12]) \(c.day ?? 1)"
        }
        return "\(day) \(time)"
    }

    /// "✓ list_emails — 23 messages", "✗ get_email — timeout".
    package static func stepLine(_ step: AutomationRunStep) -> String {
        var fact = !step.error.isEmpty ? firstLine(step.error) : shownResult(step)
        if fact.isEmpty, step.status == "denied", !step.permission.isEmpty {
            fact = "needs " + step.permission
        }
        if fact.isEmpty, step.kind == "llm", step.inputTokens + step.outputTokens > 0 {
            fact = tokensText(step.inputTokens + step.outputTokens, estimated: step.tokensEstimated)
        }
        let head = "\(stepIcon(step.status)) \(stepLabel(step))"
        return fact.isEmpty ? head : "\(head) — \(fact)"
    }

    /// A step's result as the owner reads it: of a state read the value alone,
    /// without the sources the engine keeps beside it (Go's `ShownStepResult`).
    private static func shownResult(_ step: AutomationRunStep) -> String {
        struct StateRead: Decodable {
            let sources: [String]

            enum CodingKeys: String, CodingKey { case sources = "raw_sources" }
        }
        // Only a cut value has `cut`: decoding fails for the others.
        struct CutValue: Decodable {
            let value: String
            let cut: Bool
        }

        let summary = step.resultSummary
        let head = #"{"value":"#
        guard step.kind == "state", step.name != "set", summary.hasPrefix(head),
              (try? JSONDecoder().decode(StateRead.self, from: Data(summary.utf8))) != nil,
              // Taken from the text, since decoding would reorder an object's keys.
              let end = summary.range(of: #","raw_sources":["#, options: .backwards) else { return summary }
        if let text = try? JSONDecoder().decode(CutValue.self, from: Data(summary.utf8)) {
            return text.value
        }
        return String(summary[summary.index(summary.startIndex, offsetBy: head.count)..<end.lowerBound])
    }

    private static func stepIcon(_ status: String) -> String {
        switch status {
        case "ok", "applied": "✓"
        case "error", "failed", "rejected": "✗"
        case "denied": "⊘"
        case "proposed": "→"
        case "waiting": "…"
        default: "○"
        }
    }

    private static func stepLabel(_ step: AutomationRunStep) -> String {
        switch step.kind {
        case "tool", "mcp":
            return step.name.isEmpty ? step.kind : step.name
        case "llm":
            return step.name.isEmpty ? "llm" : "llm (\(step.name))"
        case "output":
            return step.name == "inbox" ? "inbox card" : (step.name.isEmpty ? "output" : step.name)
        default:
            return step.name.isEmpty ? step.kind : "\(step.kind) \(step.name)"
        }
    }

    // MARK: - Numbers

    /// "1,180 tokens"; "≈1,180 tokens" when the count is an estimate.
    package static func tokensText(_ tokens: Int64, estimated: Bool) -> String {
        (estimated ? "≈" : "") + number(tokens) + " tokens"
    }

    /// The backend's reported cost — display only (D4); nil when none was reported.
    package static func reportedCostText(_ usd: Double?) -> String? {
        guard let usd else { return nil }
        return String(format: "$%.2f reported", usd)
    }

    /// "950", "3.2k", "3k", "1.3M".
    package static func compactTokens(_ tokens: Int64) -> String {
        func short(_ value: Double, _ suffix: String) -> String {
            let rounded = (value * 10).rounded() / 10
            return rounded == rounded.rounded() ? "\(Int64(rounded))\(suffix)" : String(format: "%.1f%@", rounded, suffix)
        }
        if tokens < 1000 { return "\(tokens)" }
        if tokens < 1_000_000 { return short(Double(tokens) / 1000, "k") }
        return short(Double(tokens) / 1_000_000, "M")
    }

    /// "41 s", "2 min", "1 h 5 min".
    package static func durationText(ms: Int64) -> String {
        let seconds = max(ms, 0) / 1000
        if seconds < 60 { return "\(seconds) s" }
        let minutes = seconds / 60
        if minutes < 60 { return "\(minutes) min" }
        let rest = minutes % 60
        return rest == 0 ? "\(minutes / 60) h" : "\(minutes / 60) h \(rest) min"
    }

    /// "40 s", "12 min", "14 h", "3 d".
    package static func relative(_ seconds: TimeInterval) -> String {
        let s = max(Int(seconds), 0)
        if s < 60 { return "\(s) s" }
        if s < 3600 { return "\(s / 60) min" }
        if s < 48 * 3600 { return "\(Int((Double(s) / 3600).rounded())) h" }
        return "\(Int((Double(s) / 86400).rounded())) d"
    }

    package static func number(_ value: Int64) -> String {
        decimal.string(from: NSNumber(value: value)) ?? String(value)
    }

    package static func firstLine(_ text: String) -> String {
        String(text.split(separator: "\n", maxSplits: 1, omittingEmptySubsequences: true).first ?? "")
    }
}
