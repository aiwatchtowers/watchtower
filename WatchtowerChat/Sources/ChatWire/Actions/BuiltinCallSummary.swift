import Foundation

/// The words of a chat's built-in call card (`builtin_tool_call`, #2595): the tool and what it acts on — the
/// command, the path, the host or the skill — so the card and an Inbox row show the call before Approve. A Skill
/// card adds the owner's warning (ask #2119).
public enum BuiltinCallSummary {
    /// The Skill card's warning, verbatim (Go `connectorpolicy.SkillCardWarning`).
    public static let skillWarning = "This skill can run its own allowed tools without asking again."

    /// The card's lines; nil for any other tool. Unreadable args show the raw text.
    public static func lines(for action: ChatAgentAction) -> [String]? {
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

    /// A row's one line: the card's lines joined, the target clipped to `limit` characters.
    public static func rowLine(for action: ChatAgentAction, limit: Int = 160) -> String? {
        guard var lines = lines(for: action) else { return nil }
        if lines[0].count > limit { lines[0] = String(lines[0].prefix(limit)) + "…" }
        return lines.joined(separator: " · ")
    }
}
