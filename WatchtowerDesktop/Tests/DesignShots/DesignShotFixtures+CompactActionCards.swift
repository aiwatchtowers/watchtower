import ChatUI
import ChatWire
import DesignKit
import SwiftUI
@testable import WatchtowerDesktop

/// A finished reply's answered actions folded into its "Worked" list, and the waiting card at the bottom titled with
/// the agent's own words, its long command clipped behind Show all (spec 2026-12-06-chat-compact-action-cards).
/// Collapsed: every action went well. Expanded: one call failed, so the list and its row start open.
@MainActor
enum CompactActionCardsShotFixtures {
    static let shots: [DesignShot] = [
        DesignShot(name: "chat-compact-actions-collapsed", size: NSSize(width: 720, height: 0)) {
            AnyView(feed(failed: false).frame(maxWidth: .infinity, alignment: .topLeading).detailBackground())
        },
        DesignShot(name: "chat-compact-actions-expanded", size: NSSize(width: 720, height: 0)) {
            AnyView(feed(failed: true).frame(maxWidth: .infinity, alignment: .topLeading).detailBackground())
        }
    ]

    private static func approval(
        _ id: Int64, tool: String, title: String, args: String, status: String, reason: String? = nil, error: String = ""
    ) -> ChatPart {
        var payload: [String: ChatJSONValue] = [
            "id": .integer(id), "tool": .string(tool), "title": .string(title), "args_display": .string(args),
            "args_sha256": .string("0f3c"), "status": .string(status), "args_complete": .bool(true),
            "turn_id": .string("t1"), "error": .string(error)
        ]
        if let reason { payload["reason"] = .string(reason) }
        return ChatPart(kind: ChatPartKind.approval, payload: .object(payload), fallback: ChatPartFallback(text: title))
    }

    private static func bash(_ command: String, description: String?) -> String {
        let input: [String: Any] = description.map { ["command": command, "description": $0] } ?? ["command": command]
        let args: [String: Any] = ["tool": "Bash", "input": input, "cwd": "/Users/owner/IdeaProjects/acme"]
        let data = (try? JSONSerialization.data(withJSONObject: args, options: [.sortedKeys])) ?? Data()
        return String(data: data, encoding: .utf8) ?? "{}"
    }

    private static func feed(failed: Bool) -> some View {
        let builtin = BuiltinCallProposal.tool
        var parts: [ChatPart] = [
            ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(
                "The export now runs nightly. I added the two columns and checked the last five runs.")]),
                     fallback: ChatPartFallback(text: "")),
            ChatPart(kind: ChatPartKind.steps, payload: .object(["steps": .array([
                .object(["name": .string("search_knowledge"), "ok": .bool(true), "summary": .string("Searched knowledge")]),
                .object(["name": .string("list_targets"), "ok": .bool(true), "summary": .string("Listed tasks")])
            ])]), fallback: ChatPartFallback(text: "")),
            approval(1, tool: builtin, title: "Run a command",
                     args: bash("F=/tmp/acme/tool-results/run-5.json; jq '.runs[] | {id, status}' \"$F\"",
                                description: "Read the last five export runs"), status: "applied"),
            approval(2, tool: builtin, title: "Run a command", args: bash("git log --oneline -5", description: nil),
                     status: "rejected"),
            approval(3, tool: "remind_me", title: "Remind me",
                     args: #"{"remind_at":"2026-12-07T10:00:00+01:00","note":"Check the nightly export"}"#,
                     status: "applied", reason: "So you check the first nightly run"),
            approval(4, tool: "create_target", title: "Create task", args: #"{"text":"Document the new export columns"}"#,
                     status: "applied")
        ]
        if failed {
            parts.append(approval(5, tool: builtin, title: "Run a command",
                                  args: bash("make export-check", description: "Check the export schema"),
                                  status: "failed", error: "exit status 2: missing column paid_at"))
        }
        let long = (1...6).map { "./scripts/export.sh --account acme --day 2026-12-0\($0) --columns invoice_id,paid_at" }
            .joined(separator: " && \\\n  ")
        parts.append(approval(6, tool: builtin, title: "Run a command",
                              args: bash(long, description: "Re-run the export for the last six days"), status: "pending"))
        let message = ChatFeed.Message(id: 10, role: "assistant", text: "", status: "complete", createdAt: .distantPast,
                                       parts: parts)
        let owner = ChatFeed.Message(id: 9, role: "user", text: "Add invoice_id and paid_at to the acme export and check it.",
                                     createdAt: .distantPast)
        return VStack(alignment: .leading, spacing: Spacing.large) {
            ChatFeedRows(messages: [owner, message], context: ChatFeedContext())
        }
        .padding(Spacing.medium)
        .macChatStyle(hooks: ChatMacArtifactHooks())
    }
}
