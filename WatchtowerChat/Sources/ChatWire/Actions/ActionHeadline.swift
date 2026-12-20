import Foundation

/// What an agent action does, in one line of plain words (spec 2026-12-06-chat-compact-action-cards goal 3): the feed's
/// action row and the pending card's title. A built-in call says it with the agent's own explanation (a Bash input's
/// `description`), else its kind and short object ("Read · Config.swift", "Edit · Config.swift (+3 −1)",
/// "Fetch · example.com"); every other action with its `reason`, else its title. Pure.
public enum ActionHeadline {
    /// `title` is the card's title for a non-built-in action (the screen's own, a payload's for a tool the catalog does
    /// not know); nil reads the catalog's. `home` turns a path under it into `~/…` (nil on the phone).
    public static func headline(
        for action: ChatAgentAction,
        proposal: BuiltinCallProposal?,
        title: String? = nil,
        home: String? = BuiltinCallProposal.localHome
    ) -> String {
        if action.tool == BuiltinCallProposal.tool {
            if let proposal { return builtin(proposal, home: home) }
            guard let clipped = BuiltinCallProposal.clippedHeadline(action.argsJSON) else { return "Built-in call" }
            let parts = clipped.split(separator: ":", maxSplits: 1).map { $0.trimmingCharacters(in: .whitespaces) }
            guard let tool = parts.first else { return clipped }
            return call(tool: tool, summary: parts.count > 1 ? parts[1] : "", diff: nil, home: home)
        }
        if action.isBrowserCard { return BrowserCardProposal.headline(for: action) }
        let reason = firstLine(AskerReason(action.reason).reason)
        if !reason.isEmpty { return reason }
        let base = title ?? ActionToolCatalog.title(for: action.tool)
        if action.tool == "remind_me", let at = action.argString("remind_at"), !at.isEmpty {
            return "\(base) · \(ActionDates.short(at))"
        }
        return base
    }

    /// A non-built-in action's headline says its whole reason, the line of its asker aside: there is one, on one line.
    public static func reasonIsHeadline(_ action: ChatAgentAction) -> Bool {
        isOneLine(AskerReason(action.reason).reason)
    }

    /// A built-in call's headline says its whole description: there is one, on one line.
    public static func descriptionIsHeadline(_ proposal: BuiltinCallProposal) -> Bool {
        isOneLine(proposal.description)
    }

    /// `text` is non-empty and on one line, so a headline made of it (`firstLine`) loses nothing but a tail cut.
    static func isOneLine(_ text: String) -> Bool {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        return !trimmed.isEmpty && !trimmed.contains(where: \.isNewline)
    }

    /// The action is answered for good: not waiting for the owner, not approved or running (spec goal 1). A row with
    /// no status (a payload from an older engine) is not settled: it stays a card.
    public static func isSettled(_ action: ChatAgentAction) -> Bool {
        ["applied", "rejected", "failed"].contains(action.status)
    }

    /// A settled action whose failure matters (spec goal 6): it failed, or a built-in call was interrupted while it ran
    /// — not a call (built-in or connector) that ended or was stopped before it ran, and not a failure the owner has
    /// already dismissed.
    public static func isFailure(_ action: ChatAgentAction, proposal: BuiltinCallProposal?) -> Bool {
        guard action.status == "failed", action.dismissedAt.isEmpty else { return false }
        if action.tool == ConnectorCallProposal.tool {
            return ![ConnectorCallProposal.sessionEndedBeforeApproval, ConnectorCallProposal.stopped].contains(action.error)
        }
        guard action.tool == BuiltinCallProposal.tool else { return true }
        switch BuiltinCallProposal.state(of: action, proposal: proposal) {
        case .expired, .stopped: return false
        default: return true
        }
    }

    // MARK: - Built-in calls

    static func builtin(_ proposal: BuiltinCallProposal, home: String?) -> String {
        let explanation = firstLine(proposal.description)
        if !explanation.isEmpty { return explanation }
        return call(tool: proposal.tool, summary: proposal.summary, diff: proposal.diff, home: home)
    }

    /// "<verb> · <short object>", plus an edit's "(+3 −1)"; the kind's title when the call names no object.
    static func call(tool: String, summary: String, diff: EditDiff?, home: String?) -> String {
        let object = shortObject(tool: tool, summary: summary, home: home)
        let kind = BuiltinCallProposal(tool: tool, summary: "").kind
        guard !object.isEmpty else { return BuiltinCallProposal.title(kind: kind, tool: tool) }
        var line = "\(verb(tool)) · \(object)"
        if let diff { line += " \(diff.stat)" }
        return line
    }

    static func verb(_ tool: String) -> String {
        switch tool {
        case "Bash": "Run"
        case "BashOutput": "Read output"
        case "KillShell": "Stop"
        case "NotebookEdit": "Edit"
        case "Grep", "Glob": "Search"
        case "LS": "List"
        case "WebFetch": "Fetch"
        default: tool
        }
    }

    static func shortObject(tool: String, summary: String, home: String?) -> String {
        switch tool {
        case "Read", "Edit", "Write", "NotebookEdit", "LS":
            return shortPath(BuiltinCallProposal.tildePath(summary, home: home))
        case "WebFetch":
            return URL(string: summary)?.host ?? middleTruncated(summary, limit: objectLimit)
        default:
            return middleTruncated(firstLine(summary), limit: objectLimit)
        }
    }

    /// The longest object a headline names before it is cut in the middle.
    static let objectLimit = 80
    /// The longest path a headline names whole; a longer one keeps its file name and cuts its folders in the middle.
    static let pathLimit = 48

    /// A path as a headline names it: whole when short, else its head, "…" and its file name
    /// ("~/IdeaProjects/acm…/Config.swift").
    static func shortPath(_ path: String) -> String {
        guard path.count > pathLimit else { return path }
        let name = (path as NSString).lastPathComponent
        let headRoom = pathLimit - name.count - 2
        guard headRoom >= 4 else { return middleTruncated(name, limit: pathLimit) }
        return String(path.prefix(headRoom)) + "…/" + name
    }

    /// `text` cut to `limit` characters by an "…" in its middle.
    static func middleTruncated(_ text: String, limit: Int) -> String {
        guard text.count > limit, limit > 1 else { return text }
        let head = (limit - 1) / 2
        let tail = limit - 1 - head
        return String(text.prefix(head)) + "…" + String(text.suffix(tail))
    }

    /// The first line of `text`, trimmed; "…" added when more lines follow.
    static func firstLine(_ text: String) -> String {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let newline = trimmed.firstIndex(where: \.isNewline) else { return trimmed }
        return trimmed[..<newline].trimmingCharacters(in: .whitespaces) + " …"
    }
}
