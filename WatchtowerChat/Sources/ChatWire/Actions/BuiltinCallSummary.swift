import Foundation

/// The words of a chat's built-in call card (`builtin_tool_call`, #2595): the tool and what it acts on — the
/// command, the path, the host or the skill — so the card and an Inbox row show the call before Approve. A Skill
/// card adds the owner's warning (ask #2119).
public enum BuiltinCallSummary {
    /// The Skill card's warning, verbatim (Go `connectorpolicy.SkillCardWarning`).
    public static let skillWarning = "This skill can run its own allowed tools without asking again."

    /// The card's lines; nil for any other tool: the headline, then the whole call — Edit's old and new strings,
    /// Write's content, NotebookEdit's source, the folder it runs in; any other tool its raw args — so two calls that
    /// differ only in their payload never look alike before Approve. The card's long-text treatment clips, never
    /// drops. Unreadable args show the raw text.
    public static func lines(for action: ChatAgentAction) -> [String]? {
        guard let head = headline(for: action) else { return nil }
        let args = action.args
        guard let tool = args["tool"] as? String, !tool.isEmpty else { return head }
        let input = args["input"] as? [String: Any] ?? [:]
        func str(_ key: String) -> String { (input[key] as? String) ?? "" }
        var detail: [String]
        switch tool {
        case "Bash": detail = [] // the headline carries the whole command
        case "Edit":
            detail = ["Replace:\n\(str("old_string"))", "With:\n\(str("new_string"))"]
            if input["replace_all"] as? Bool == true { detail.append("Every occurrence") }
        case "Write": detail = ["Content:\n\(str("content"))"]
        case "NotebookEdit": detail = ["Source:\n\(str("new_source"))"]
        default: detail = ["Call: \(action.argsJSON)"]
        }
        if let cwd = args["cwd"] as? String, !cwd.isEmpty { detail.append("In: \(cwd)") }
        return head + detail
    }

    /// The card's and the row's headline: the tool and its target, and a Skill's warning; nil for any other tool.
    public static func headline(for action: ChatAgentAction) -> [String]? {
        guard action.tool == ChatAgentAction.builtinToolCallTool else { return nil }
        let args = action.args
        guard let tool = args["tool"] as? String, !tool.isEmpty else { return [action.argsJSON] }
        let input = args["input"] as? [String: Any] ?? [:]
        let target = Self.target(tool: tool, input: input)
        var lines = [target.isEmpty ? tool : "\(tool): \(target)"]
        if tool == "Skill" { lines.append(skillWarning) }
        return lines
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

    /// A row's one line: the headline joined, the target clipped to `limit` characters (the whole call is on the
    /// card, behind the row's **View full call**).
    public static func rowLine(for action: ChatAgentAction, limit: Int = 160) -> String? {
        guard var lines = headline(for: action) else { return nil }
        if lines[0].count > limit { lines[0] = String(lines[0].prefix(limit)) + "…" }
        return lines.joined(separator: " · ")
    }
}
