import Foundation

/// The approval card's text lines for a proposal's args, per tool — the same
/// words on the Mac and the iPhone. A tool with no rendering here falls back
/// to the raw arguments.
public enum ActionSummaryLines {
    /// `workbenchName` names a workbench by id (the Mac's list): a chat's workbench-tool proposal shown as its raw
    /// args, which pin `workbench_id` (#2595), leads with "Workbench: <name>" — "#<id>" when the name is not known.
    public static func summaryLines(for action: ChatAgentAction, workbenchName: ((Int64) -> String?)?) -> [String] {
        let lines = summaryLines(for: action)
        guard lines == [action.argsJSON], !action.argsClipped, let id = workbenchID(of: action) else { return lines }
        return ["Workbench: \(workbenchName?(id) ?? "#\(id)")"] + lines
    }

    /// The lines a card or row draws: `summaryLines` with a `remind_me` time as a short local date-time
    /// (`ActionDates.short`, "Remind at: Mon 7 Dec 10:00") rather than its raw ISO value. `summaryLines` itself keeps the
    /// raw value: it is the text Go's Inbox feed pins (`internal/inboxfeed/testdata/approval_text_cases.json`).
    public static func displayLines(
        for action: ChatAgentAction,
        workbenchName: ((Int64) -> String?)? = nil,
        now: Date = Date(),
        calendar: Calendar = .current,
        locale: Locale = .current
    ) -> [String] {
        var lines = summaryLines(for: action, workbenchName: workbenchName)
        if action.tool == "remind_me", !action.argsClipped, let at = action.argString("remind_at"), !at.isEmpty,
           lines.first == remindAtPrefix + at {
            lines[0] = remindAtPrefix + ActionDates.short(at, now: now, calendar: calendar, locale: locale)
        }
        return lines
    }

    static let remindAtPrefix = "Remind at: "

    /// The `workbench_id` a proposal's args pin; nil when none.
    public static func workbenchID(of action: ChatAgentAction) -> Int64? {
        (action.args["workbench_id"] as? NSNumber)?.int64Value
    }

    /// The card's lines: the proposal's own, then, for a done Watchman write, what it replaced ("Was: …"), which the
    /// result carries whole even when the args reached this device clipped.
    public static func summaryLines(for action: ChatAgentAction) -> [String] {
        var lines = argLines(for: action)
        if action.surface == ChatAgentAction.watchmanSurface, lineTools.contains(action.tool), action.status == "applied",
           let line = action.result["line"] as? String, !line.isEmpty {
            lines.append(line)
        }
        guard watchmanWrites.contains(action.tool),
              let was = previousText(action.result["previous"]), !was.isEmpty else { return lines }
        return lines + ["Was: \(was)"]
    }

    /// The goal chat's session tools whose result carries `line` ("Closed #12: worktree removed"), shown under a
    /// done card (Go `chatengine.goalChatLineTools`).
    public static let lineTools: Set<String> = [
        "close_session", "stop_session", "restart_session", "start_project_session", "message_session", "answer_ask"
    ]

    /// The Watchman chat's writes whose result carries `previous` (Go `chatengine.previousTools`).
    private static let watchmanWrites: Set<String> = [
        "watchman_goal_set", "watchman_instruction_set", "watchman_criterion_tasks"
    ]

    private static func argLines(for action: ChatAgentAction) -> [String] {
        // Clipped args cannot be read: the tool's "too long" line, or the clipped text itself.
        if action.argsClipped {
            let line = ConnectorCallProposal.isConnectorCall(action) ? ConnectorCallProposal.clippedNote : clippedLine(for: action.tool)
            return [line ?? action.argsJSON]
        }
        switch action.tool {
        case "create_target":
            var lines = [action.argString("text") ?? ""]
            var meta: [String] = []
            if let due = action.argString("due"), !due.isEmpty { meta.append("Due: \(due)") }
            if let p = action.argString("priority"), !p.isEmpty { meta.append("Priority: \(p)") }
            // An Inbox card's target button may name a parent task (Inbox builder A).
            if let parent = action.argString("parent_id"), !parent.isEmpty { meta.append("Under task #\(parent)") }
            if !meta.isEmpty { lines.append(meta.joined(separator: " · ")) }
            if let intent = action.argString("intent"), !intent.isEmpty { lines.append("Why: \(intent)") }
            return lines
        case "create_jira_issue":
            var lines = ["Project: \(action.argString("project_key") ?? "?") · \(action.argString("issue_type") ?? "?")"]
            lines.append("Summary: \(action.argString("summary") ?? "")")
            if let d = action.argString("description"), !d.isEmpty { lines.append("Description: \(d)") }
            if let l = action.argString("labels"), !l.isEmpty { lines.append("Labels: \(l)") }
            if let p = action.argString("priority"), !p.isEmpty { lines.append("Priority: \(p)") }
            return lines
        case BrowserCardProposal.grantTool, BrowserCardProposal.signinTool:
            guard let browser = BrowserCardProposal(action: action) else { return [] }
            let reason = action.tool == BrowserCardProposal.grantTool ? browser.reason : ""
            return [browser.hosts.joined(separator: ", ")] + (reason.isEmpty ? [] : ["“\(reason)”"])
        default:
            // The Confluence edit first: its args carry the whole new page
            // storage, and every other branch would decode them per render.
            return BuiltinCallProposal.lines(for: action) ?? confluenceEditSummaryLines(for: action)
                ?? waveTwoSummaryLines(for: action)
                ?? jiraIssueWriteSummaryLines(for: action) ?? linearSummaryLines(for: action)
                ?? slackSummaryLines(for: action) ?? watchmanSummaryLines(for: action)
                ?? artifactEditSummaryLines(for: action) ?? personalTargetSummaryLines(for: action)
                ?? [action.argsJSON]
        }
    }

    /// The line for a proposal whose args reached this device clipped (`ChatAgentAction.argsClipped`): too long to
    /// show in full here, which is not unreadable. Nil for a tool with no such line (its clipped text is shown). A
    /// connector call's line goes by class (`summaryLines`), not by a tool name.
    public static func clippedLine(for tool: String) -> String? {
        switch tool {
        case SlackSendProposal.tool: SlackSendProposal.clippedNote
        case ConfluenceEdit.tool: ConfluenceEdit.clippedNote
        default: nil
        }
    }

    /// The `send_slack_message` text-only summary (cheat sheet, tests); the
    /// card itself shows the recipient with `SlackRecipientLine`. Nil for any
    /// other tool or unreadable args.
    public static func slackSummaryLines(for action: ChatAgentAction) -> [String]? {
        guard let proposal = SlackSendProposal(action: action) else { return nil }
        return [proposal.recipientLine, proposal.text]
    }

    /// The `edit_confluence_page` line; nil for any other tool.
    public static func confluenceEditSummaryLines(for action: ChatAgentAction) -> [String]? {
        guard action.tool == ConfluenceEdit.tool else { return nil }
        if action.argsClipped { return [ConfluenceEdit.clippedNote] }
        guard let edit = ConfluenceEdit.proposal(for: action) else { return ["Unreadable Confluence edit proposal"] }
        return ["Page: \(edit.title) · edits version \(edit.baseVersion)"]
    }

    /// The four existing-issue Jira writes (spec 2026-09-26 §8); nil for any
    /// other tool — decided on the tool name alone, before any args decode.
    private static func jiraIssueWriteSummaryLines(for action: ChatAgentAction) -> [String]? {
        switch action.tool {
        case "add_jira_comment":
            return ["Issue: \(issueKey(action))", action.argString("body") ?? ""]
        case "transition_jira_issue":
            return ["Issue: \(issueKey(action)) → \(action.argString("status") ?? "?")"]
        case "assign_jira_issue":
            return assignSummaryLines(for: action, key: issueKey(action))
        case "update_jira_issue":
            var lines = ["Issue: \(issueKey(action))"]
            let fields: [(String, String)] = [("summary", "Summary"), ("priority", "Priority"),
                                              ("labels_add", "Add labels"), ("labels_remove", "Remove labels"),
                                              ("due_date", "Due")]
            for (arg, title) in fields {
                if let value = action.argString(arg), !value.isEmpty { lines.append("\(title): \(value)") }
            }
            return lines
        default:
            return nil
        }
    }

    /// The Linear writes: only the owner-facing fields, never the pinned ids
    /// (`team_id`, `label_ids`, `issue_uuid`, …). Nil for any other tool.
    private static func linearSummaryLines(for action: ChatAgentAction) -> [String]? {
        func present(_ pairs: [(String, String)]) -> [String] {
            pairs.compactMap { arg, title in
                action.argString(arg).flatMap { $0.isEmpty ? nil : "\(title): \($0)" }
            }
        }
        func first(_ keys: [String]) -> String? {
            keys.lazy.compactMap { action.argString($0) }.first { !$0.isEmpty }
        }
        switch action.tool {
        case "create_linear_issue":
            return present([("team", "Team"), ("title", "Title"), ("description", "Description"), ("state", "State"),
                            ("assignee", "Assignee"), ("labels", "Labels"), ("priority", "Priority")])
        case "add_linear_comment":
            return ["Issue: \(issueKey(action))", action.argString("body") ?? ""]
        case "transition_linear_issue":
            return ["Issue: \(issueKey(action)) → \(first(["state_name", "state", "state_type"]) ?? "?")"]
        case "assign_linear_issue":
            return ["Issue: \(issueKey(action)) · Assignee: \(first(["assignee_name", "assignee"]) ?? "?")"]
        case "update_linear_issue":
            return ["Issue: \(issueKey(action))"] + present([
                ("title", "Title"), ("priority", "Priority"), ("labels_add", "Add labels"),
                ("labels_remove", "Remove labels"), ("due_date", "Due"), ("estimate", "Estimate")])
        default:
            return nil
        }
    }

    /// The Watchman chat's proposals word for word: the goal with every criterion, the instruction with what it is for,
    /// the line with its session, the post with its channel, the decision with the owner's words, the
    /// criterion with its tasks (a done write's "Was: …" is `summaryLines`'). Go's `inboxfeed.watchmanLines` is its twin.
    /// Nil for any other tool.
    private static func watchmanSummaryLines(for action: ChatAgentAction) -> [String]? {
        guard ChatAgentAction.watchmanTools.contains(action.tool) else { return nil }
        let args = action.args
        func value(_ key: String) -> String { ChatAgentAction.stringValue(args[key]) ?? "?" }
        switch action.tool {
        case "watchman_goal_set":
            let criteria = (args["criteria"] as? [Any])?.compactMap { ChatAgentAction.stringValue($0) } ?? []
            return ["Goal: \(value("goal"))", "Done when:"] + criteria.map { "• \($0)" }
        case "watchman_instruction_set":
            let place = "\(value("scope")) #\(value("ref_id"))"
            let rule = ChatAgentAction.stringValue(args["merge_cap"]) ?? ""
            var lines: [String] = []
            if let text = ChatAgentAction.stringValue(args["text"]), !text.isEmpty {
                lines = ["Instruction for \(place):", text]
            } else if rule.isEmpty { // with a merge rule, an empty text leaves the instruction
                lines = ["Remove the instruction for \(place)"]
            }
            switch rule {
            case "": break
            case "umbrella":
                lines.append("Merges for \(place): at most Watchman merges tasks and you merge into main; "
                    + "the project's setting still applies")
            case "off": lines.append("Merges for \(place): you merge everything")
            default: lines.append("Merges for \(place): \(rule)")
            }
            return lines
        case "watchman_agent_line":
            return ["To the agent of session #\(value("session_id")):", ChatAgentAction.stringValue(args["text"]) ?? ""]
        case "watchman_channel_post":
            return ["In channel \(value("channel")):", ChatAgentAction.stringValue(args["text"]) ?? ""]
        case "watchman_decision_record":
            // The decision only: `owner_quote` is the model's argument, and the
            // journal keeps it only when it is the owner's whole message.
            return [value("decision")]
        case "watchman_criterion_tasks":
            let tasks = (args["target_ids"] as? [Any])?.compactMap { ChatAgentAction.stringValue($0) } ?? []
            if tasks.isEmpty { return ["Criterion \(value("criterion")) waits for no task"] }
            return ["Criterion \(value("criterion")) waits for:", tasks.map { "#\($0)" }.joined(separator: ", ")]
        default:
            return nil
        }
    }

    /// A change of an artifact by passages (Go `inboxfeed.artifactEditLines`): each passage's old and new text, a new
    /// title, the attributes by name, all whole: the owner approves only what the card shows. A settled row keeps no text, only the count.
    private static func artifactEditSummaryLines(for action: ChatAgentAction) -> [String]? {
        guard action.tool == "artifact_edit" else { return nil }
        let args = action.args
        func value(_ key: String) -> String { ChatAgentAction.stringValue(args[key]) ?? "?" }
        let head = "\(value("key")), from v\(value("base_version"))"
        if let count = ChatAgentAction.stringValue(args["edit_count"]) {
            return [head + (count == "1" ? ", 1 passage" : ", \(count) passages")]
        }
        func line(_ label: String, _ value: Any?) -> String {
            let text = ChatAgentAction.stringValue(value) ?? ""
            return "\(label): \(text.isEmpty ? "(removed)" : text)"
        }
        let edits = args["edits"] as? [Any] ?? []
        guard let passages = edits as? [[String: Any]] else { return nil }
        var lines = [head]
        for passage in passages {
            lines += [line("Old", passage["old_text"]), line("New", passage["new_text"])]
        }
        if let title = ChatAgentAction.stringValue(args["title"]) { lines.append(line("Title", title)) }
        let attributes = args["attributes"] as? [String: Any] ?? [:]
        lines += attributes.keys.sorted().map { line($0, attributes[$0]) }
        return lines.count > 1 ? lines : nil
    }

    /// A Watchman write's `previous` as one line: the relay's text as is (Go's `chatengine.previousText` rendered
    /// it), or the Mac's stored value, a goal with its criteria or a list of tasks, rendered the same way.
    static func previousText(_ value: Any?) -> String? {
        switch value {
        case let text as String:
            return text
        case let goal as [String: Any]:
            let text = ChatAgentAction.stringValue(goal["goal"]) ?? ""
            let criteria = (goal["criteria"] as? [Any])?.compactMap { ChatAgentAction.stringValue($0) } ?? []
            if criteria.isEmpty { return text }
            return text + " — done when: " + criteria.joined(separator: "; ")
        case let tasks as [Any]:
            return tasks.compactMap { ChatAgentAction.stringValue($0) }.map { "#\($0)" }.joined(separator: ", ")
        default:
            return nil
        }
    }

    private static func issueKey(_ action: ChatAgentAction) -> String {
        action.argString("key") ?? "?"
    }

    /// Execute assigns the person pinned at propose time (`resolved_assignee_*`,
    /// `internal/tools/jira_write.go`), not whatever the raw `assignee` string
    /// would match now — so the card names that person, plus the words asked
    /// for when they differ and the Jira account id. A row without a pin (none
    /// is ever written without one) falls back to the raw string.
    private static func assignSummaryLines(for action: ChatAgentAction, key: String) -> [String] {
        let asked = action.argString("assignee") ?? "?"
        guard let name = action.argString("resolved_assignee_name"), !name.isEmpty else {
            return ["Issue: \(key) · Assignee: \(asked)"]
        }
        var detail: [String] = []
        if name != asked { detail.append("asked for \"\(asked)\"") }
        if let account = action.argString("resolved_assignee_account_id"), !account.isEmpty {
            detail.append("Jira account \(account)")
        }
        let head = "Issue: \(key) · Assignee: \(name)"
        return detail.isEmpty ? [head] : [head, detail.joined(separator: " · ")]
    }

    /// connect_jira_board + the Reaction Commands Wave 2 tools; nil for a tool
    /// this card has no rendering for (falls back to the raw arguments).
    private static func waveTwoSummaryLines(for action: ChatAgentAction) -> [String]? {
        switch action.tool {
        case "connect_jira_board":
            var lines = ["Project: \(action.argString("project_key") ?? "?")"]
            if let b = action.argString("board_name"), !b.isEmpty { lines.append("Board: \(b)") }
            return lines
        case "create_track":
            return [action.argString("text") ?? action.argsJSON]
        case "dismiss_tracks":
            return dismissTracksSummaryLines(for: action)
        case "create_idea":
            var lines = [action.argString("essence") ?? ""]
            if let t = action.argString("title"), !t.isEmpty { lines.insert(t, at: 0) }
            return lines
        case "remind_me":
            var lines = [remindAtPrefix + (action.argString("remind_at") ?? "?")]
            if let n = action.argString("note"), !n.isEmpty { lines.append(n) }
            return lines
        case "brief_context":
            // The applied result is what the tool echoed back for the card
            // (`internal/tools/brief.go`); the args are the proposal.
            return [action.resultString("summary") ?? action.argString("summary") ?? action.argsJSON]
        case "propose_inbox_route":
            return inboxRouteSummaryLines(for: action)
        default:
            return nil
        }
    }

    /// propose_inbox_route: the folder (new or existing) by its path, each title quoted (“Work” / “Release”: two
    /// folders of one title read apart, and a title holding " / " or curly quotes stays one; its title on a row
    /// without a path), the automation and how many of its open cards move, pinned by Go when it was proposed
    /// (`internal/inboxtune/tools_route.go`), and the reason. One args decode.
    private static func inboxRouteSummaryLines(for action: ChatAgentAction) -> [String] {
        let args = action.args
        func value(_ key: String) -> String? { ChatAgentAction.stringValue(args[key]) }
        var path = (args["folder_path"] as? [Any])?.compactMap { $0 as? String } ?? []
        if path.isEmpty { path = [value("folder_title") ?? "?"] }
        let title = path.map(quoteTitle).joined(separator: " / ")
        let isNew = !(value("new_folder_title") ?? "").isEmpty
        var move = "Move “\(value("automation_name") ?? "?")” here"
        switch value("past_cards") ?? "0" {
        case "0": break
        case "1": move += ", with its 1 past card"
        case let n: move += ", with its \(n) past cards"
        }
        var lines = [(isNew ? "New folder · " : "Folder · ") + title, move]
        if let reason = value("reason"), !reason.isEmpty { lines.append("Why: \(reason)") }
        return lines
    }

    /// A folder title as a path words it: in curly quotes, its own backslashes and straight quotes escaped (`\\`,
    /// `\"`), then its curly quotes made straight (`A” / “B` is one folder, and `Team “A”` and `Team "A"` stay apart).
    /// Go's `inboxfeed.QuoteTitle` is its twin.
    private static func quoteTitle(_ title: String) -> String {
        let escaped = title.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
        return "“" + escaped.replacingOccurrences(of: "“", with: "\"").replacingOccurrences(of: "”", with: "\"") + "”"
    }

    /// dismiss_tracks: the summary line and sample titles Go pinned at
    /// propose time (`internal/tools/tracks.go` normalizeDismissTracks), plus
    /// how many tracks the preview leaves out. One args decode.
    private static func dismissTracksSummaryLines(for action: ChatAgentAction) -> [String] {
        let args = action.args
        let titles = (args["sample_titles"] as? [Any])?.compactMap { ChatAgentAction.stringValue($0) } ?? []
        let total = (args["resolved_ids"] as? [Any])?.count ?? titles.count
        var lines = [ChatAgentAction.stringValue(args["summary"]) ?? "Dismiss tracks"]
        lines += titles.map { "• \($0)" }
        if total > titles.count { lines.append("…and \(total - titles.count) more") }
        return lines
    }

    // MARK: - Personal targets

    /// The fields an update or a created item may set besides its text and parent, in the order a card lists them;
    /// a quoted one is free text.
    private static let personalTargetFields: [(key: String, quoted: Bool)] = [
        ("status", false), ("priority", false), ("due", false), ("tags", false), ("intent", true)
    ]

    /// The personal-target tools of the full chats and `watchtower mcp --targets` (Go `inboxfeed.personalTargetLines`
    /// is the twin): one line per created item, the update's changes on one line, the delete with what happens to its
    /// sub-targets, then "Reason: …". Every target is "#id text" from the stored `titles` ("#id" alone when missing);
    /// `was` (an update's old values) and `children` are what Go pinned at propose time. `client` is the Approve all
    /// group's header, not a card line. Never clipped. Nil for any other tool.
    private static func personalTargetSummaryLines(for action: ChatAgentAction) -> [String]? {
        let tools = ["create_personal_targets", "update_personal_target", "delete_personal_target"]
        guard tools.contains(action.tool) else { return nil }
        let args = action.args
        let titles = args["titles"] as? [String: Any] ?? [:]
        func name(_ id: Any?) -> String {
            let key = ChatAgentAction.stringValue(id) ?? ""
            guard let title = ChatAgentAction.stringValue(titles[key]), !title.isEmpty else { return "#\(key)" }
            return "#\(key) \(title)"
        }
        var lines: [String]
        switch action.tool {
        case "create_personal_targets": lines = createTargetLines(args, name: name)
        case "update_personal_target": lines = [updateTargetLine(args, name: name)]
        default: lines = [deleteTargetLine(args, name: name)]
        }
        if let reason = ChatAgentAction.stringValue(args["reason"]), !reason.isEmpty { lines.append("Reason: \(reason)") }
        return lines
    }

    /// `Create "Hiring" at top level, with #12 Offer letter moved into it`, under `#40 Hiring` (parent_id) or
    /// `"Team"` (parent_key, an earlier item's text), then the item's other fields.
    private static func createTargetLines(_ args: [String: Any], name: (Any?) -> String) -> [String] {
        let items = args["items"] as? [Any] ?? []
        var byKey: [String: String] = [:]
        return items.map { value in
            let item = value as? [String: Any] ?? [:]
            let text = ChatAgentAction.stringValue(item["text"]) ?? ""
            if let key = ChatAgentAction.stringValue(item["key"]), !key.isEmpty { byKey[key] = text }
            var line = "Create " + quoted(text)
            let parentID = ChatAgentAction.stringValue(item["parent_id"]) ?? ""
            if !parentID.isEmpty, parentID != "0" {
                line += " under " + name(item["parent_id"])
            } else if let parentKey = ChatAgentAction.stringValue(item["parent_key"]) {
                line += " under " + quoted(byKey[parentKey] ?? parentKey)
            } else {
                line += " at top level"
            }
            if let moves = item["move_ids"] as? [Any], !moves.isEmpty {
                line += ", with " + moves.map(name).joined(separator: ", ") + " moved into it"
            }
            for field in personalTargetFields {
                if let value = item[field.key] { line += "; \(field.key) " + fieldValue(value, quoted: field.quoted) }
            }
            return line
        }
    }

    /// Only the fields the update changes, "; "-joined, each with its old value from `was` — `Rename #14 "Q1 stuff" →
    /// "Q1 planning"; status todo → done`, `Move #12 Offer letter under #40 Hiring`, or `Change #14 Q1 stuff:
    /// priority medium → high` when it neither renames nor moves. `was` holds every field the update names, so a field
    /// whose old value equals the new one is left out; with nothing left the line says "no change". A `parent_id` of 0
    /// (or null) is the top level.
    private static func updateTargetLine(_ args: [String: Any], name: (Any?) -> String) -> String {
        let was = args["was"] as? [String: Any] ?? [:]
        /// The new value of a field the update changes, and its old one when `was` carries it; nil when unchanged.
        func changed(_ key: String) -> (value: Any, old: Any?)? {
            guard let value = args[key] else { return nil }
            guard let old = was[key] else { return (value, nil) }
            if sameFieldValue(value, old) { return nil }
            return (value: value, old: old)
        }
        let target = name(args["target_id"])
        var parts: [String] = []
        let rename = changed("text")
        if let rename {
            let old = rename.old.map { " " + fieldValue($0, quoted: true) } ?? ""
            let id = ChatAgentAction.stringValue(args["target_id"]) ?? ""
            parts.append("Rename #\(id)\(old) → " + fieldValue(rename.value, quoted: true))
        }
        if let parent = changed("parent_id")?.value {
            var place = "to the top level"
            if let id = ChatAgentAction.stringValue(parent), id != "0" { place = "under " + name(parent) }
            parts.append(rename != nil ? "move \(place)" : "Move \(target) \(place)")
        }
        let changes = personalTargetFields.compactMap { field -> String? in
            guard let change = changed(field.key) else { return nil }
            let old = change.old.map { fieldValue($0, quoted: field.quoted) + " " } ?? ""
            return "\(field.key) \(old)→ " + fieldValue(change.value, quoted: field.quoted)
        }
        if !parts.isEmpty { return (parts + changes).joined(separator: "; ") }
        return "Change \(target): " + (changes.isEmpty ? "no change" : changes.joined(separator: "; "))
    }

    /// Whether a field's new and old values are one (Go `sameFieldValue`): two lists element by element (so
    /// ["a","b"] and ["a, b"] differ, though both read "a, b"), anything else by its text.
    private static func sameFieldValue(_ value: Any, _ old: Any) -> Bool {
        let newList = value as? [Any], oldList = old as? [Any]
        if newList != nil || oldList != nil {
            guard let newList, let oldList, newList.count == oldList.count else { return false }
            return zip(newList, oldList).allSatisfy { sameFieldValue($0, $1) }
        }
        return (ChatAgentAction.stringValue(value) ?? "") == (ChatAgentAction.stringValue(old) ?? "")
    }

    /// `Delete #15 Old idea and its 2 Watchman chats — its 2 sub-targets (#16, #17) move to the top level`, from the
    /// chats and children Go recorded.
    private static func deleteTargetLine(_ args: [String: Any], name: (Any?) -> String) -> String {
        var line = "Delete " + name(args["target_id"])
        switch ChatAgentAction.stringValue(args["chats"]) ?? "" {
        case "", "0": break
        case "1": line += " and its Watchman chat"
        case let count: line += " and its \(count) Watchman chats"
        }
        let children = (args["children"] as? [Any] ?? []).map { "#" + (ChatAgentAction.stringValue($0) ?? "") }
        switch children.count {
        case 0: return line
        case 1: return line + " — its 1 sub-target (\(children[0])) moves to the top level"
        default:
            return line + " — its \(children.count) sub-targets (\(children.joined(separator: ", "))) move to the top level"
        }
    }

    /// A field's value on a card: free text in straight quotes, any other value as is, an empty one as "none".
    private static func fieldValue(_ value: Any, quoted isText: Bool) -> String {
        let text = ChatAgentAction.stringValue(value) ?? ""
        if isText { return quoted(text) }
        return text.isEmpty ? "none" : text
    }

    private static func quoted(_ text: String) -> String { "\"" + text + "\"" }
}
