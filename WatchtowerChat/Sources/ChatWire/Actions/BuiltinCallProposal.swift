import Foundation

/// A chat's built-in call (`builtin_tool_call`, #2595) as its card reads it: the Claude Code tool the chat wants to
/// run, what it acts on, the folder it runs in, the Allow always rule its card offers (Go `connectorpolicy`'s
/// label, verbatim). Parsed from the row's args; what the owner's Allow always did is read off the row's result
/// (`ruleOutcome(of:)`: `rule` / `rule_error`, the phone Inbox card's rule fields), so a clipped card says it too. The
/// card shows the whole call before Allow (AGENT-07): every input key the summary and the diff do not cover is a
/// labelled value, and the cwd is named.
public struct BuiltinCallProposal: Equatable, Sendable {
    /// Go's `tools.BuiltinToolCallTool`.
    public static let tool = "builtin_tool_call"

    /// The card's kind, by the tool: its title line (mockups §1, §2, §5).
    public enum Kind: Equatable, Sendable {
        case command, edit, read, fetch, skill, other
    }

    /// One labelled value of the call: a Grep's pattern and path, a NotebookEdit's cell and mode, a WebFetch's prompt,
    /// and every other input key (its key as the label, the value as text, or compact JSON when it is not a string).
    public struct Field: Equatable, Sendable {
        public let label: String
        public let value: String

        public init(label: String, value: String) {
            self.label = label
            self.value = value
        }
    }

    /// The built-in the model called (Bash, Edit, WebFetch…).
    public let tool: String
    /// What it acts on, whole: the command, the path, the url, the skill; a Grep's "pattern in path". "" when the input
    /// names nothing.
    public let summary: String
    /// The chat's folder the call runs in; "" when unknown.
    public let cwd: String
    /// The Allow always button's words ("Allow always “git log”"); nil when the card offers none (a compound command,
    /// a credentials path, a home root).
    public let alwaysLabel: String?
    /// A command naming Watchtower's or the assistant's credentials: the card warns and offers no Allow always.
    public let touchesCredentials: Bool
    /// An Edit's, Write's or NotebookEdit's change; nil for any other tool and for a NotebookEdit delete.
    public let diff: EditDiff?
    /// The labelled values below the summary (`Field`).
    public let fields: [Field]
    /// The gate's reason for the card ("runs a command", "not one plain command…").
    public let reason: String
    /// The agent's own words for the call (a Bash input's `description`): the feed's headline for it
    /// (`ActionHeadline`), so it is not one of `fields`. "" when the input carries none.
    public let description: String

    public init(
        tool: String,
        summary: String,
        cwd: String = "",
        alwaysLabel: String? = nil,
        touchesCredentials: Bool = false,
        diff: EditDiff? = nil,
        fields: [Field] = [],
        reason: String = "",
        description: String = ""
    ) {
        self.tool = tool
        self.summary = summary
        self.cwd = cwd
        self.alwaysLabel = alwaysLabel
        self.touchesCredentials = touchesCredentials
        self.diff = diff
        self.fields = fields
        self.reason = reason
        self.description = description
    }

    /// The call of a `builtin_tool_call` row; nil for any other tool and for args this device cannot read (clipped on
    /// the way, or naming no tool) — the card then draws `clippedHeadline` and offers no Allow. One args decode.
    public init?(action: ChatAgentAction) {
        guard action.tool == Self.tool else { return nil }
        let args = action.args
        guard let tool = args["tool"] as? String, !tool.isEmpty else { return nil }
        let input = args["input"] as? [String: Any] ?? [:]
        let label = (args["always_label"] as? String).flatMap { $0.isEmpty ? nil : $0 }
        let credentials = args["touches_credentials"] as? Bool ?? false
        self.init(
            tool: tool,
            summary: Self.summary(tool: tool, input: input),
            cwd: args["cwd"] as? String ?? "",
            alwaysLabel: credentials ? nil : label,
            touchesCredentials: credentials,
            diff: EditDiff.of(tool: tool, input: input),
            fields: Self.fields(tool: tool, input: input),
            reason: args["reason"] as? String ?? action.reason,
            description: Self.description(input)
        )
    }

    public var kind: Kind {
        switch tool {
        case "Bash", "BashOutput", "KillShell": .command
        case "Edit", "Write", "NotebookEdit": .edit
        case "Read", "Grep", "Glob", "LS": .read
        case "WebFetch": .fetch
        case "Skill": .skill
        default: .other
        }
    }

    /// The card's title line.
    public var title: String { Self.title(kind: kind, tool: tool) }

    public static func title(kind: Kind, tool: String) -> String {
        switch kind {
        case .command: "Run a command"
        case .edit: "Edit a file"
        case .read: "Read outside this chat's folder"
        case .fetch: "Fetch a web page"
        case .skill: "Use a skill"
        case .other: "Use \(tool)"
        }
    }

    /// The summary shows as code (a command) rather than as a path or url line.
    public var summaryIsCode: Bool { kind == .command }

    /// The body shows the summary line; a Grep's or Glob's labelled pattern and path stand in for it.
    public var showsSummary: Bool { !summary.isEmpty && !["Grep", "Glob"].contains(tool) }

    /// Which helper of the answer asked: the reason's last line (Go `reasonWithAsker`), nil for the chat's own call.
    /// The model wrote the name, so it is shown as plain text only.
    public var askedByLine: String? {
        guard let last = reason.split(separator: "\n").last, last.hasPrefix(Self.askedByPrefix) else { return nil }
        return String(last)
    }

    /// The gate's own reason, without `askedByLine`.
    public var gateReason: String {
        guard let askedByLine else { return reason }
        return reason.dropLast(askedByLine.count).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static let askedByPrefix = "Asked by: "

    /// A Bash card that offers no rule because the command is not one plain command: the line under it.
    public var isCompound: Bool {
        tool == "Bash" && alwaysLabel == nil && !touchesCredentials
            && (gateReason.isEmpty || gateReason.hasPrefix(Self.compoundReasonPrefix))
    }

    /// Go `connectorpolicy`'s reason for a command a rule may not cover.
    static let compoundReasonPrefix = "not one plain command"

    // MARK: - The card's copy (mockups §1, §5)

    public static let compoundLine = "Several commands — each run needs your OK."
    public static let credentialsLine = "Touches Watchtower's or the assistant's credentials."
    /// The Skill card's warning, verbatim (Go `connectorpolicy.SkillCardWarning`, ask #2119).
    public static let skillWarning = "This skill can run its own allowed tools without asking again."
    public static let allowLabel = "Allow"
    public static let denyLabel = "Deny"
    public static let showDiffLabel = "Show diff ▸"
    public static let hideDiffLabel = "Hide diff ▾"
    public static let showAllLabel = "Show all ▸"
    public static let showLessLabel = "Show less"
    public static let expiredTimeoutLine = "Expired — no answer in 15 min"
    public static let expiredSessionLine = "Expired — the chat ended before an answer"
    public static let stoppedLine = "Stopped — the chat stopped before an answer"
    public static let stoppedAfterAnswerLine = "Stopped — the chat stopped before the call ran"
    /// Stopped, and this device cannot tell whether the owner had answered (a payload carries no decision time).
    public static let stoppedUnknownLine = "Stopped — the call did not run"
    public static let expiredAfterAnswerLine = "Expired — the chat ended before the call ran"
    public static let expiredUnknownLine = "Expired — the chat ended; the call did not run"
    public static let interruptedLine = "Interrupted — it may have run in part"
    public static let deniedLine = "Denied"
    /// Beside Dismiss on a settled card no one runs again (an expired or interrupted call).
    public static let dismissNote = "The assistant asks again if it still needs this."

    /// The line under the call's summary: where it runs ("in ~/IdeaProjects/acme").
    public func cwdLine(home: String? = Self.localHome) -> String? {
        cwd.isEmpty ? nil : "in \(Self.tildePath(cwd, home: home))"
    }

    /// The home of the account that runs the call, where this device knows it: the Mac's own (the Desktop runs as
    /// the owner, the account its chats run under). Nil on the phone, whose home is its app container, not the Mac's.
    public static var localHome: String? {
        #if os(macOS)
        NSHomeDirectory()
        #else
        nil
        #endif
    }

    /// A path under `home` as the mockups write it (`~/x`); any other path, another account's or `/Users/Shared`
    /// included, and every path when the home is not known, stays absolute.
    public static func tildePath(_ path: String, home: String?) -> String {
        guard let home, !home.isEmpty, home != "/" else { return path }
        let root = home.hasSuffix("/") ? String(home.dropLast()) : home
        if path == root { return "~" }
        guard path.hasPrefix(root + "/") else { return path }
        return "~" + path.dropFirst(root.count)
    }

    // MARK: - States

    /// Where the card stands: waiting for the owner, or the one line it closes to.
    public enum State: Equatable, Sendable {
        case pending
        case allowed
        case allowedAlways
        case allowedOnce(ruleError: String)
        case denied
        case expired
        case stopped
        case interrupted
    }

    /// The state of `action`'s card (Go owns every transition): allowed once the owner said yes (approved, running,
    /// done, or failed while it ran), with what Allow always did; denied, or expired (the 15-minute timeout, or the
    /// chat ended first), stopped (Stop or Close), interrupted (the chat died while it ran).
    ///
    /// The Allow always outcome is read off the row's result, never off the args: a card whose args reached this
    /// device clipped still says what the press did.
    ///
    /// `outcome` is the row's result already read (`ruleOutcome(of:)`, one decode per card render); nil reads it here.
    public static func state(of action: ChatAgentAction, proposal: Self?, outcome: RuleOutcome? = nil) -> State {
        switch action.status {
        case "pending":
            return .pending
        case "rejected":
            switch action.error {
            case ConnectorCallProposal.notApprovedInTime: return .expired
            case ConnectorCallProposal.sessionEndedBeforeApproval: return .expired
            case ConnectorCallProposal.stopped: return .stopped
            default: return .denied
            }
        case "failed" where action.error == ConnectorCallProposal.sessionEndedBeforeApproval:
            return .expired
        case "failed" where action.error == ConnectorCallProposal.stopped:
            return .stopped
        case "failed" where action.error == interrupted,
             "failed" where action.error == ConnectorCallProposal.sessionEndedWhileRunning:
            // The chat died while the call ran: it may have run in part.
            return .interrupted
        default:
            let outcome = outcome ?? ruleOutcome(of: action)
            if let ruleError = outcome.error { return .allowedOnce(ruleError: ruleError) }
            return outcome.saved ? .allowedAlways : .allowed
        }
    }

    /// What an Allow always press did: the rule saved, or why it was not.
    public struct RuleOutcome: Equatable, Sendable {
        public let saved: Bool
        public let error: String?

        public init(saved: Bool, error: String?) {
            self.saved = saved
            self.error = error
        }

        /// An Allow always press is on the row (saved or failed): the owner answered.
        public var pressed: Bool { saved || error != nil }
    }

    /// What an Allow always press did, read off the row's result (`rule`, `rule_error`) whatever became of the call:
    /// the one decode of `resultJSON` a card's render needs (pass it to `state`, `closedLine`, `ruleLine`).
    public static func ruleOutcome(of action: ChatAgentAction) -> RuleOutcome {
        let keys = ResultKeys.read(action.resultJSON)
        let error = keys?.ruleError.flatMap { $0.isEmpty ? nil : $0 }
        return RuleOutcome(saved: keys?.rule == "saved", error: error)
    }

    /// A built-in row's result keys (Go `chatstore.builtinResultKeys`): `rule` and `rule_error` each only as a string,
    /// and whether the row carries the tool's own output (`result`). The output is never converted, so one JSON
    /// can not decode (1e400) drops nothing else.
    public struct ResultKeys: Decodable, Equatable, Sendable {
        public let rule: String?
        public let ruleError: String?
        public let carriesOutput: Bool

        private enum CodingKeys: String, CodingKey {
            case rule, ruleError = "rule_error", result
        }

        public init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            rule = try? container.decodeIfPresent(String.self, forKey: .rule)
            ruleError = try? container.decodeIfPresent(String.self, forKey: .ruleError)
            carriesOutput = container.contains(.result)
        }

        private init() {
            rule = nil
            ruleError = nil
            carriesOutput = false
        }

        /// The keys of `json`: none for "" (a row with no result), nil when it is not a JSON object.
        public static func read(_ json: String) -> Self? {
            if json.isEmpty { return Self() }
            return try? JSONDecoder().decode(Self.self, from: Data(json.utf8))
        }
    }

    /// The rule's own line under a closed card whose state line does not say it (a call stopped or interrupted after
    /// Allow always): the rule outlives the call. Nil when the press saved nothing or the line already says it.
    public static func ruleLine(_ state: State, proposal: Self?, action: ChatAgentAction, outcome: RuleOutcome? = nil) -> String? {
        switch state {
        case .pending, .allowedAlways, .allowedOnce: return nil
        default: break
        }
        let outcome = outcome ?? ruleOutcome(of: action)
        if let error = outcome.error { return "The rule was not saved: \(error)" }
        guard outcome.saved else { return nil }
        let rule = proposal?.alwaysLabel.map(ruleWords) ?? ""
        return rule.isEmpty ? "The rule is saved." : "The rule “\(rule)” is saved."
    }

    /// Go `tools.builtinCallInterrupted`: an executing call whose chat died.
    public static let interrupted = "interrupted"

    /// The header's short state.
    public static func statusLabel(_ state: State) -> String {
        switch state {
        case .pending: "Waiting"
        case .allowed: "Allowed"
        case .allowedAlways: "Allowed always"
        case .allowedOnce: "Allowed once"
        case .denied: "Denied"
        case .expired: "Expired"
        case .stopped: "Stopped"
        case .interrupted: "Interrupted"
        }
    }

    /// The line a card closes to (mockup §1, §5); nil while pending. An expiry words the 15-minute approval window
    /// apart from a chat that ended first.
    public static func closedLine(_ state: State, proposal: Self?, action: ChatAgentAction, outcome: RuleOutcome? = nil) -> String? {
        let summary = proposal?.summary ?? ""
        switch state {
        case .pending: return nil
        case .allowed: return summary.isEmpty ? "Allowed" : "Allowed · \(summary)"
        case .allowedAlways:
            let rule = proposal?.alwaysLabel.map(ruleWords) ?? ""
            return rule.isEmpty ? "Allowed always" : "Allowed always · \(rule)"
        case let .allowedOnce(error): return "Allowed once — the rule was not saved: \(error)"
        case .denied: return deniedLine
        case .expired:
            if action.error == ConnectorCallProposal.notApprovedInTime { return expiredTimeoutLine }
            switch answered(action, outcome: outcome ?? ruleOutcome(of: action)) {
            case .yes: return expiredAfterAnswerLine
            case .no: return expiredSessionLine
            case .unknown: return expiredUnknownLine
            }
        case .stopped:
            switch answered(action, outcome: outcome ?? ruleOutcome(of: action)) {
            case .yes: return stoppedAfterAnswerLine
            case .no: return stoppedLine
            case .unknown: return stoppedUnknownLine
            }
        case .interrupted: return interruptedLine
        }
    }

    /// Whether the owner answered before the call was withdrawn, from the recorded decision: a `rejected` row was
    /// withdrawn while pending (Go `CancelSessionCall` takes only a pending row); an Allow always outcome on the row
    /// is a press; a row-built action (the Mac's `agent_actions` row) says it with `decided_at`, which an approve
    /// sets and an expiry of a pending row never does. Unknown: a payload, which carries no decision time.
    static func answered(_ action: ChatAgentAction, outcome: RuleOutcome) -> Answered {
        if action.status == "rejected" { return .no }
        if outcome.pressed { return .yes }
        guard action.argsStored else { return .unknown }
        return action.decidedAt.isEmpty ? .no : .yes
    }

    /// Whether the owner had answered a withdrawn card.
    enum Answered { case yes, no, unknown }

    /// The closed line already says what the row's error says: the card draws no red error line under it.
    public static func closedLineCarriesError(_ state: State) -> Bool {
        switch state {
        case .denied, .expired, .stopped, .interrupted: true
        case .pending, .allowed, .allowedAlways, .allowedOnce: false
        }
    }

    /// What an Allow always label covers, as the closed line names it: "Allow always “git log”" → "git log",
    /// "Allow edits in acme always" → "edits in acme", "Allow any “curl” command always" → "any “curl” command".
    public static func ruleWords(_ label: String) -> String {
        var words = label
        for prefix in ["Allow always ", "Allow "] where words.hasPrefix(prefix) {
            words.removeFirst(prefix.count)
            break
        }
        if words.hasSuffix(" always") { words.removeLast(" always".count) }
        if words.hasPrefix("“"), words.hasSuffix("”"), words.count >= 2,
           !words.dropFirst().dropLast().contains("“") {
            words = String(words.dropFirst().dropLast())
        }
        return words
    }

    /// One parser for the row's time, reused by the header's tick each second (a value type, safe to share).
    private static let createdAtStyle = Date.ISO8601FormatStyle()

    /// The pending card's header: "waiting 0:42" since the row was proposed; "Waiting" when the time is unknown or
    /// past an hour (the gate expires a call after 15 minutes, so a longer count means a skewed clock, not a wait).
    public static func waitingLabel(createdAt: String, now: Date) -> String {
        guard let created = try? createdAtStyle.parse(createdAt) else { return "Waiting" }
        let seconds = max(0, Int(now.timeIntervalSince(created)))
        guard seconds < 3600 else { return "Waiting" }
        return String(format: "waiting %d:%02d", seconds / 60, seconds % 60)
    }

    // MARK: - Parsing

    /// What the call acts on, whole.
    static func summary(tool: String, input: [String: Any]) -> String {
        func str(_ key: String) -> String { (input[key] as? String) ?? "" }
        switch tool {
        case "WebFetch": return str("url")
        case "Grep", "Glob":
            let path = str("path")
            return path.isEmpty ? str("pattern") : "\(str("pattern")) in \(path)"
        default: return target(tool: tool, input: input)
        }
    }

    /// The input's `description` when it is a non-empty string (the agent's explanation); "" otherwise.
    static func description(_ input: [String: Any]) -> String {
        ((input["description"] as? String) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// The input keys the summary, the diff, the labelled fields and the headline (`description`) cover; every other
    /// key is listed by its name.
    static func coveredKeys(_ tool: String, input: [String: Any]) -> Set<String> {
        let keys = toolKeys(tool, input: input)
        return description(input).isEmpty ? keys : keys.union(["description"])
    }

    private static func toolKeys(_ tool: String, input: [String: Any]) -> Set<String> {
        switch tool {
        case "Bash": ["command"]
        case "Read", "LS": ["file_path", "path"]
        case "Edit": ["file_path", "old_string", "new_string"]
        case "Write": ["file_path", "content"]
        case "NotebookEdit":
            (input["edit_mode"] as? String) == "delete" || input["new_source"] == nil
                ? ["notebook_path", "cell_id", "edit_mode"] : ["notebook_path", "cell_id", "edit_mode", "new_source"]
        case "Grep", "Glob": ["pattern", "path"]
        case "WebFetch": ["url", "prompt"]
        case "Skill": ["skill"]
        default: []
        }
    }

    /// The labelled values: the tool's own (a Grep's Pattern and Path, a NotebookEdit's Cell and Mode, a WebFetch's
    /// Prompt), then every input key not covered yet, sorted.
    static func fields(tool: String, input: [String: Any]) -> [Field] {
        func str(_ key: String) -> String { (input[key] as? String) ?? "" }
        var out: [Field] = []
        switch tool {
        case "Grep", "Glob":
            out.append(Field(label: "Pattern", value: str("pattern")))
            if !str("path").isEmpty { out.append(Field(label: "Path", value: str("path"))) }
        case "NotebookEdit":
            if !str("cell_id").isEmpty { out.append(Field(label: "Cell", value: str("cell_id"))) }
            out.append(Field(label: "Mode", value: str("edit_mode").isEmpty ? "replace" : str("edit_mode")))
        case "WebFetch" where !str("prompt").isEmpty:
            out.append(Field(label: "Prompt", value: str("prompt")))
        default: break
        }
        let covered = coveredKeys(tool, input: input)
        for key in input.keys.sorted() where !covered.contains(key) {
            let value = input[key]
            out.append(Field(label: key, value: (value as? String) ?? compactJSON(value)))
        }
        return out
    }
}

/// An Edit's, Write's or NotebookEdit's change, counted in lines: the card's "(+3 −1)" and, behind **Show diff ▸**,
/// the unified text (" " kept, "-" removed, "+" added). An Edit compares `old_string` with `new_string` — the common
/// head and tail kept, the middle removed and added; a Write's content and a NotebookEdit's new source are all added.
public struct EditDiff: Equatable, Sendable {
    public let added: Int
    public let removed: Int
    public let unified: String

    public init(added: Int, removed: Int, unified: String) {
        self.added = added
        self.removed = removed
        self.unified = unified
    }

    /// "(+3 −1)".
    public var stat: String { "(+\(added) −\(removed))" }

    static func of(tool: String, input: [String: Any]) -> Self? {
        func str(_ key: String) -> String? { input[key] as? String }
        switch tool {
        case "Edit":
            guard let old = str("old_string"), let new = str("new_string") else { return nil }
            return lines(before: old, after: new)
        case "Write":
            return str("content").map { lines(before: nil, after: $0) }
        case "NotebookEdit":
            guard str("edit_mode") != "delete", let source = str("new_source") else { return nil }
            return lines(before: nil, after: source)
        default:
            return nil
        }
    }

    /// The line diff of `before` (nil: a new text) and `after`. When one side ends in a newline and the other does
    /// not, their last lines differ (as in `diff -u`): the side without one is marked "\ No newline at end of file".
    public static func lines(before: String?, after: String) -> Self {
        var old = before.map(split) ?? []
        var new = split(after)
        if let before, endsInNewline(before) != endsInNewline(after) {
            if !endsInNewline(before), !old.isEmpty { old[old.count - 1] += noNewlineMark }
            if !endsInNewline(after), !new.isEmpty { new[new.count - 1] += noNewlineMark }
        }
        var head = 0
        // Byte for byte: Swift's String == folds canonically equal text ("é" and "e" + U+0301), which would hide a
        // line the edit does change.
        func same(_ a: String, _ b: String) -> Bool { a.utf8.elementsEqual(b.utf8) }
        while head < old.count, head < new.count, same(old[head], new[head]) { head += 1 }
        var tail = 0
        while tail < old.count - head, tail < new.count - head, same(old[old.count - 1 - tail], new[new.count - 1 - tail]) {
            tail += 1
        }
        let removed = old[head ..< old.count - tail]
        let added = new[head ..< new.count - tail]
        let text = old[..<head].map { " " + $0 } + removed.map { "-" + $0 } + added.map { "+" + $0 }
            + old[(old.count - tail)...].map { " " + $0 }
        return Self(added: added.count, removed: removed.count, unified: text.joined(separator: "\n"))
    }

    /// Appended to a last line without a final newline when the other side has one: `unified` draws it on its own
    /// line, and the two last lines never compare equal.
    private static let noNewlineMark = "\n\\ No newline at end of file"

    /// The text's lines; a final newline ends the last line, it does not start another (`hello\n` is one line).
    private static func split(_ text: String) -> [String] {
        var lines = text.isEmpty ? [] : text.components(separatedBy: "\n")
        if endsInNewline(text) { lines.removeLast() }
        return lines
    }

    /// The text's last scalar is a line feed — as `split` cuts it, so "a\r\n" ends in one. `hasSuffix("\n")` would
    /// say no: "\r\n" is one grapheme in Swift.
    private static func endsInNewline(_ text: String) -> Bool {
        text.unicodeScalars.last == "\n"
    }
}

// MARK: - The row's and the summary's words

extension BuiltinCallProposal {
    /// One decode of a row's args, for the text summary.
    private struct Call {
        let tool: String
        let input: [String: Any]
        let cwd: String

        /// Nil for any other tool; a row whose args do not name a tool is `.unreadable`.
        static func of(_ action: ChatAgentAction) -> Self?? {
            guard action.tool == BuiltinCallProposal.tool else { return nil }
            let args = action.args
            guard let tool = args["tool"] as? String, !tool.isEmpty else { return .some(nil) }
            return Self(tool: tool, input: args["input"] as? [String: Any] ?? [:], cwd: args["cwd"] as? String ?? "")
        }

        func str(_ key: String) -> String { (input[key] as? String) ?? "" }
    }

    /// The call as text lines, for a surface that draws a proposal as lines (`ActionSummaryLines`); nil for any other
    /// tool: the headline, then the whole call — Edit's old and new strings, Write's content, NotebookEdit's source,
    /// then every input key not shown yet (`key: value`, the value as compact JSON), then the folder it runs in.
    /// Unreadable args show the raw text. One args decode per call.
    public static func lines(for action: ChatAgentAction) -> [String]? {
        guard let decoded = Call.of(action) else { return nil }
        guard let call = decoded else { return [action.argsJSON] }
        var lines = headline(of: call)
        var shown = Set(targetKeys(call.tool))
        switch call.tool {
        case "Edit":
            lines += ["Replace:\n\(call.str("old_string"))", "With:\n\(call.str("new_string"))"]
            if call.input["replace_all"] as? Bool == true { lines.append("Every occurrence") }
            shown.formUnion(["old_string", "new_string", "replace_all"])
        case "Write":
            lines.append("Content:\n\(call.str("content"))")
            shown.insert("content")
        case "NotebookEdit" where call.input["new_source"] != nil && call.str("edit_mode") != "delete":
            lines.append("Source:\n\(call.str("new_source"))")
            shown.insert("new_source")
        default: break
        }
        for key in call.input.keys.sorted() where !shown.contains(key) {
            lines.append("\(key): \(compactJSON(call.input[key]))")
        }
        if !call.cwd.isEmpty { lines.append("In: \(call.cwd)") }
        return lines
    }

    /// The card's and the row's headline: the tool and its target, and a Skill's warning; nil for any other tool.
    public static func headline(for action: ChatAgentAction) -> [String]? {
        guard let decoded = Call.of(action) else { return nil }
        guard let call = decoded else { return [action.argsJSON] }
        return headline(of: call)
    }

    private static func headline(of call: Call) -> [String] {
        let target = Self.target(tool: call.tool, input: call.input)
        var lines = [target.isEmpty ? call.tool : "\(call.tool): \(target)"]
        if call.tool == "Skill" { lines.append(skillWarning) }
        return lines
    }

    /// The headline of args that reached this device clipped (`ChatAgentAction.argsClipped`): the tool — always the
    /// first key Go writes — and its target when the clip left that string whole; nil when not even the tool can be
    /// read. Read by a tolerant scan of the clipped JSON text, never trusted for an approve: a clipped card offers no
    /// Allow (`AgentActionCard.builtinApproval`).
    public static func clippedHeadline(_ argsText: String) -> String? {
        guard let tool = stringValue(named: "tool", in: argsText), !tool.isEmpty else { return nil }
        let target = targetKeys(tool).lazy.compactMap { stringValue(named: $0, in: argsText) }.first ?? ""
        return target.isEmpty ? tool : "\(tool): \(target)"
    }

    /// The first `"name": "<string>"` in a JSON text, decoded; nil when absent or cut before its closing quote.
    static func stringValue(named name: String, in text: String) -> String? {
        let pattern = "\"" + NSRegularExpression.escapedPattern(for: name) + #""\s*:\s*("(?:[^"\\]|\\.)*")"#
        guard let regex = try? NSRegularExpression(pattern: pattern),
              let match = regex.firstMatch(in: text, range: NSRange(text.startIndex..., in: text)),
              let range = Range(match.range(at: 1), in: text),
              let data = text[range].data(using: .utf8) else { return nil }
        return (try? JSONSerialization.jsonObject(with: data, options: .fragmentsAllowed)) as? String
    }

    /// The input keys the headline shows in full. WebFetch's headline names only the host, so its url is listed
    /// whole below it.
    static func targetKeys(_ tool: String) -> [String] {
        switch tool {
        case "Bash": ["command"]
        case "Read", "Edit", "Write": ["file_path"]
        case "NotebookEdit": ["notebook_path"]
        case "Grep", "Glob": ["pattern", "path"]
        case "LS": ["path"]
        case "Skill": ["skill"]
        default: []
        }
    }

    /// What the call acts on, per tool; "" when the input names nothing.
    static func target(tool: String, input: [String: Any]) -> String {
        func str(_ key: String) -> String { (input[key] as? String) ?? "" }
        switch tool {
        case "Bash": return str("command")
        case "Read", "Edit", "Write": return str("file_path")
        case "NotebookEdit": return str("notebook_path")
        case "Grep", "Glob":
            let path = str("path")
            return path.isEmpty ? str("pattern") : "\(str("pattern")) in \(path)"
        case "LS": return str("path")
        case "WebFetch": return URL(string: str("url"))?.host ?? str("url")
        case "Skill": return str("skill")
        case "BashOutput", "KillShell": return str("bash_id").isEmpty ? str("shell_id") : str("bash_id")
        default: return ""
        }
    }

    /// A value as compact JSON (sorted keys); a value JSON cannot write as its description.
    static func compactJSON(_ value: Any?) -> String {
        guard let value else { return "null" }
        let options: JSONSerialization.WritingOptions = [.sortedKeys, .fragmentsAllowed, .withoutEscapingSlashes]
        guard JSONSerialization.isValidJSONObject([value]),
              let data = try? JSONSerialization.data(withJSONObject: value, options: options),
              let text = String(data: data, encoding: .utf8) else { return String(describing: value) }
        return text
    }

    /// A row's one line: the headline joined, the target clipped to `limit` characters (the whole call is on the
    /// card, behind the row's **View full call**).
    public static func rowLine(for action: ChatAgentAction, limit: Int = 160) -> String? {
        guard var lines = headline(for: action) else { return nil }
        if lines[0].count > limit { lines[0] = String(lines[0].prefix(limit)) + "…" }
        return lines.joined(separator: " · ")
    }
}
