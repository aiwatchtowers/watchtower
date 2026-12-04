import Foundation

/// The words of a chat's built-in call card (`builtin_tool_call`, #2595): the tool and what it acts on — the
/// command, the path, the host or the skill — so the card and an Inbox row show the call before Approve. A Skill
/// card adds the owner's warning (ask #2119). The card then shows the whole call: every input key, so two calls
/// that differ in any of them never look alike (AGENT-07).
public enum BuiltinCallSummary {
    /// The Skill card's warning, verbatim (Go `connectorpolicy.SkillCardWarning`).
    public static let skillWarning = "This skill can run its own allowed tools without asking again."

    /// One decode of a row's args.
    private struct Call {
        let tool: String
        let input: [String: Any]
        let cwd: String

        /// Nil for any other tool; a row whose args do not name a tool is `.unreadable`.
        static func of(_ action: ChatAgentAction) -> Self?? {
            guard action.tool == ChatAgentAction.builtinToolCallTool else { return nil }
            let args = action.args
            guard let tool = args["tool"] as? String, !tool.isEmpty else { return .some(nil) }
            return Self(tool: tool, input: args["input"] as? [String: Any] ?? [:], cwd: args["cwd"] as? String ?? "")
        }

        func str(_ key: String) -> String { (input[key] as? String) ?? "" }
    }

    /// The card's lines; nil for any other tool: the headline, then the whole call — Edit's old and new strings,
    /// Write's content, NotebookEdit's source, then every input key not shown yet (`key: value`, the value as
    /// compact JSON), then the folder it runs in. The card's long-text treatment clips, never drops. Unreadable
    /// args show the raw text. One decode of the args per call.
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
