import ChatWire
import Foundation
import WatchtowerKit
import WatchtowerSync

// MARK: - AI chat (iPhone chat spec §6, mockups 1a–1j)

extension DemoSeed {
    /// The demo Mac's chats: the `chat_list` record the primary hub publishes (mockup 1a), and the lists and search
    /// the screenshot tour shows for the other states. Neutral samples only.
    enum Chat {
        static let projectID: Int64 = 7
        static let projectName = "acme-platform"
        static let searchQuery = "billing"

        /// The heartbeat's capabilities on a hub that hosts chat.
        static let capabilities = HeartbeatCapabilities(chat: "on")

        /// Older than the 7-day window: folded under "▸ 23 older".
        static let olderTitles = [
            "Vendor contracts", "Hiring plan for Q4", "Incident review: search outage", "Pricing page copy",
            "Onboarding checklist", "Release notes 1.3", "Board deck outline", "Support macros", "Data retention policy",
            "Offsite agenda", "API deprecation notice", "Customer interview notes", "Security questionnaire",
            "Team charter", "Roadmap themes", "Sprint retro", "Partner email", "Budget follow-up", "Analytics events",
            "Mobile beta feedback", "Docs migration", "Weekly update", "Holiday coverage"
        ]

        /// The list, each `last_line` as the hub builds it from the chat's newest complete answer (none in the first chat).
        /// As in mockup 1a: a pinned chat waiting for an approval, one answering, one unread in a project,
        /// two read, and the older ones.
        static func listPayload(now: Date) -> [String: Any] {
            let ago: (TimeInterval) -> Int = { JSON.stamp(now.addingTimeInterval(-$0)) }
            let project: [String: Any] = ["id": projectID, "name": projectName]
            var conversations: [[String: Any]] = [
                ["id": 1, "title": "Release checklist", "pinned": true, "updated_at": ago(120), "state": "waiting"],
                ["id": 2, "title": "Q3 roadmap summary", "updated_at": ago(10), "state": "answering", "lease_owner": "hub",
                 "last_line": DemoChatHub.lastLine(Feeds.roadmapAnswer)],
                ["id": Feeds.notes, "title": "Release notes", "updated_at": ago(5 * 60), "state": "read",
                 "last_line": DemoChatHub.lastLine(ReleaseNotes.signOff)],
                ["id": 3, "title": "Who owns the billing API?", "updated_at": ago(14 * 60), "state": "unread", "project": project,
                 "last_line": DemoChatHub.lastLine(Feeds.billingAnswer)],
                ["id": 4, "title": "Draft reply to the vendor", "updated_at": ago(3_600), "state": "read",
                 "last_line": DemoChatHub.lastLine(Feeds.vendorReply)],
                ["id": 5, "title": "Meeting prep for Thursday", "updated_at": ago(4 * 86_400), "state": "read",
                 "last_line": DemoChatHub.lastLine(Feeds.risksAnswer)]
            ]
            for (offset, title) in olderTitles.enumerated() {
                conversations.append([
                    "id": 100 + offset, "title": title, "updated_at": ago(Double(9 + offset * 3) * 86_400), "state": "read",
                    "last_line": "Done"
                ])
            }
            return [
                "conversations": conversations,
                "projects": [project],
                "models": [
                    model(primaryAgent, "opus"), model(primaryAgent, "sonnet"),
                    model(secondaryAgent, "gpt-5.6-sol"), model(secondaryAgent, "gpt-5.6-luna")
                ],
                "routing": routing
            ]
        }

        private static func model(_ agent: (id: String, label: String), _ model: String) -> [String: Any] {
            ["provider": agent.id, "model": model, "display_name": agent.label, "images": true, "pdf": true]
        }

        /// Both providers healthy and able to do everything the chat offers, so no line shows over the field.
        private static var routing: [String: Any] {
            let row = { (agent: (id: String, label: String), peer: String) -> [String: Any] in
                ["id": agent.id, "display_name": agent.label, "reserve_peer": peer, "images": true, "pdfs": true, "read_folder": true]
            }
            var primary = row(primaryAgent, secondaryAgent.id)
            primary["claude_ai_tools"] = true
            return [
                "providers": [primary, row(secondaryAgent, primaryAgent.id)],
                "status": [
                    "preferred_provider": primaryAgent.id, "enabled": true, "revision": "demo",
                    "providers": [primaryAgent.id, secondaryAgent.id].map { ["provider": $0, "state": "available"] }
                ] as [String: Any]
            ]
        }

        static func records(now: Date) throws -> [CloudRecord] {
            let payload = try JSONSerialization.data(withJSONObject: listPayload(now: now), options: [.sortedKeys])
            return [CloudRecordFactory.record(for: SliceRecord(kind: .chatList, id: ChatList.recordID, modifiedAt: now, payload: payload))]
        }

        /// Mockup 1a's list as the phone decodes it.
        static func list(now: Date) throws -> ChatList {
            try ChatList.decode(payload: try JSONSerialization.data(withJSONObject: listPayload(now: now)))
        }

        /// The last list the phone holds while the Mac sleeps (mockup 1d).
        static func asleepList(now: Date) -> ChatList {
            ChatList(conversations: [
                .init(id: 2, title: "Q3 roadmap summary", updatedAt: now.addingTimeInterval(-3 * 3_600), state: .read, lastLine: "Done"),
                .init(
                    id: 3, title: "Who owns the billing API?", updatedAt: now.addingTimeInterval(-5 * 3_600),
                    project: .init(id: projectID, name: projectName), state: .read
                )
            ])
        }

        /// The Mac's hits for "billing" (mockup 1i), the matches between the hub's markers.
        static func search(now: Date, calendar: Calendar = .current) -> ChatSearch {
            let mark = { (text: String) in ChatSearch.markStart + text + ChatSearch.markEnd }
            let tuesday = calendar.nextDate(
                after: now.addingTimeInterval(-6 * 86_400), matching: DateComponents(weekday: 3), matchingPolicy: .nextTime
            ) ?? now.addingTimeInterval(-2 * 86_400)
            return ChatSearch(query: searchQuery, hits: [
                .init(conversationID: 3, title: "Who owns the billing API?", snippet: "Who owns the \(mark("billing")) API?", date: now),
                .init(
                    conversationID: 2, title: "Q3 roadmap summary", snippet: "…\(mark("Billing")) v2 is on track for August…",
                    messageID: 21, date: tuesday
                ),
                .init(
                    conversationID: 100, title: "Vendor contracts", snippet: "…the \(mark("billing")) clause renews in May…",
                    messageID: 1_004, date: now.addingTimeInterval(-44 * 86_400)
                )
            ])
        }
    }
}

extension DemoSeed.Chat {
    /// The texts of the "Release notes" demo chat.
    enum ReleaseNotes {
        static let notes = """
            # Release 1.4

            ## New
            - Offline reading of chats
            - A menu on every message

            ## Fixes
            - Sign-in no longer asks twice
            """

        private static let draftNotes = """
            :::artifact key="release-notes" kind="document" title="Release 1.4 notes"
            # Release 1.4

            ## New
            - Offline reading of chats
            - A menu on every message
            :::
            """

        static let draft = "Here is a short draft.\n\n" + draftNotes

        static let longDraft = """
            I went through the board and grouped the changes by who notices them: readers get offline chats, \
            writers get a menu on every message. Here is the fuller draft.
            """ + "\n\n" + draftNotes

        static let comparison = """
            The last three releases side by side:

            | Release | Date | New features | Fixes | Store review | Rollout | Open issues |
            | --- | --- | --- | --- | --- | --- | --- |
            | 1.2 | March | Search across chats | 14 | 2 days | Full | None |
            | 1.3 | May | Voice dictation | 9 | 1 day | Staged, 3 days | One minor |
            | 1.4 | July | Offline reading | 11 | In progress | Not started | Sign-off |

            The version is read from one place:

            ```swift
            enum Release {
                static let version = "1.4"
                static let notes = "release-notes"
            }
            ```
            """

        static let walkthrough: String = {
            let phases = ["Freeze", "Build", "Test", "Notes", "Store review", "Rollout", "After the release"]
            let steps = ["Name the owner", "Check the list", "Record the result", "Tell the team"]
            let lines = steps.map { "- \($0) for this phase" }.joined(separator: "\n")
            let sections = phases.map { "### \($0)\n\n" + lines }
            return "The whole release, phase by phase.\n\n" + sections.joined(separator: "\n\n")
        }()

        static let notPosted = "The summary was not posted."

        /// The reply whose Slack post failed, as the engine builds it (`chatengine.BuildParts`: the order, the payloads
        /// and the fallbacks). The phone's row folds the settled card into "Worked" above the text.
        static var failedPostParts: [[String: Any]] {
            let part = { (kind: String, payload: [String: Any], fallback: String) -> [String: Any] in
                ["kind": kind, "payload": payload, "fallback": ["text": fallback, "actions": [Any]()] as [String: Any]]
            }
            let reason = "You asked to post the release summary."
            // As `tools.ArgsDisplay` shows the stored call: the tool that pinned the target wrote its keys in order.
            let args = """
                {
                  "channel": "#release",
                  "reason": "\(reason)",
                  "target": {
                    "account_id": 1,
                    "workspace": "acme",
                    "channel_id": "C1",
                    "label": "#release"
                  },
                  "text": "Release 1.4 is ready for review."
                }
                """
            return [
                part("text", ["text": notPosted, "text_cut": false], notPosted),
                part("steps", ["steps": [["name": "send_slack_message", "ok": false, "summary": "Post to #release"]]],
                     "Steps:\n- Post to #release (failed)"),
                part("approval", [
                    "id": 61, "tool": "send_slack_message", "title": "Send slack message", "args_display": args,
                    "args_sha256": "demo-61", "status": "failed", "reason": reason, "external": true,
                    "error": "The demo posts nothing.", "turn_id": "demo", "args_complete": true
                ], "Send a Slack message to #release — failed")
            ]
        }

        static let signOff = """
            Two people have not confirmed yet.

            ```watchtower-question
            {"questions": [{"id": "signoff", "question": "Who should sign off the notes?", "multi": false, "options": [
            {"label": "Colleague A", "description": "Owns the release", "recommended": true},
            {"label": "Colleague B", "description": "Owns support"}]}]}
            ```
            """
    }
}

extension DemoSeed.Chat.Feeds {
    /// "Release notes": the chat that shows every piece of the phone's chat screen.
    static let notes: Int64 = 6
}
