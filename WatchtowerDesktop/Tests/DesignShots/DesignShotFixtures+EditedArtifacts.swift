import ChatUI
import ChatWire
import DesignKit
import GRDB
import SwiftUI
import WatchtowerChatText
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// The card of an artifact an answer changed in passages, the action card of an edit nobody finished, and the panel's
/// editor when the artifact changed under it (spec 2026-12-19-chat-finish).
@MainActor
enum EditedArtifactShotFixtures {
    private static var poolPaths: [String] = []

    static func cleanUp() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
    }

    static let shots: [DesignShot] = [
        DesignShot(name: "chat-edited-artifact-cards", size: NSSize(width: 720, height: 0)) { cards() },
        DesignShot(name: "chat-artifact-edit-interrupted", size: NSSize(width: 720, height: 0)) { interrupted() },
        DesignShot(name: "chat-artifact-edit-conflict-new", size: NSSize(width: 460, height: 320)) { panel(.newVersion) },
        DesignShot(name: "chat-artifact-edit-conflict-in-place", size: NSSize(width: 460, height: 320)) { panel(.inPlace) },
        DesignShot(name: "chat-artifact-edit-conflict-viewing", size: NSSize(width: 460, height: 320)) { panel(.viewing) },
        DesignShot(name: "chat-artifact-edit-no-conflict", size: NSSize(width: 460, height: 320)) { panel(.none) }
    ]

    private static func text(_ text: String) -> ChatPart {
        ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(text)]), fallback: ChatPartFallback(text: ""))
    }

    private static func rows(_ messages: [ChatFeed.Message]) -> AnyView {
        AnyView(VStack(alignment: .leading, spacing: Spacing.large) {
            ChatFeedRows(messages: messages, context: ChatFeedContext())
        }
        .padding(Spacing.medium)
        .macChatStyle(hooks: ChatMacArtifactHooks())
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .detailBackground())
    }

    private static func reply(
        _ id: Int64, _ parts: [ChatPart], status: String = "complete", edits: [ChatFeed.EditedArtifact] = []
    ) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: "assistant", text: "", status: status, createdAt: .distantPast, parts: parts,
                         editedArtifacts: edits)
    }

    private static func cards() -> AnyView {
        rows([
            reply(1, [text("Here is the plan.\n\n:::artifact key=\"plan\" kind=\"document\" title=\"Q3 plan\"\n# Q3 plan\n:::")]),
            reply(2, [text("I moved the launch to May and fixed the total.")], edits: [
                ChatFeed.EditedArtifact(key: "plan", kind: "document", title: "Q3 plan", version: 4, passages: 2),
                ChatFeed.EditedArtifact(key: "mail", kind: "email", title: "Mail to the acme team about the new launch date",
                                        version: 2, passages: 1)
            ]),
            reply(3, [text("Now the risks")], status: "partial", edits: [
                ChatFeed.EditedArtifact(key: "plan", kind: "document", title: "Q3 plan", version: 5, passages: 1)
            ])
        ])
    }

    private static func interrupted() -> AnyView {
        rows([reply(1, [text("I am changing the plan."), ChatPart(kind: ChatPartKind.approval, payload: .object([
            "id": .integer(1), "tool": .string("artifact_edit"), "title": .string("Edit an artifact"),
            "args_display": .string(#"{"key":"plan","base_version":3,"edit_count":2}"#), "args_sha256": .string("0f3c"),
            "status": .string("executing"), "args_complete": .bool(true), "turn_id": .string("t1"), "error": .string(""),
            "interrupted": .bool(true)
        ]), fallback: ChatPartFallback(text: "Edit an artifact"))])])
    }

    private enum PanelState { case none, newVersion, inPlace, viewing }

    private static func panel(_ state: PanelState) -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let (chat, first, second) = try pool.write { db in
                let chat = try TestDatabase.insertChatConversation(db)
                return (chat, try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: ""),
                        try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: ""))
            }
            func save(_ content: String, _ message: Int64) throws {
                let draft = ArtifactDraft(key: "plan", kind: "document", title: "Q3 plan", meta: [:], content: content,
                                          isComplete: true)
                _ = try pool.write {
                    try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: message, draft: draft, edited: false)
                }
            }
            try save("# Q3 plan\n\nLaunch in April.", first)
            let model = ArtifactPanelModel(db: pool, writer: DatabaseArtifactWriter(db: pool), conversationID: chat, key: "plan")
            model.beginEdit()
            model.editText = "# Q3 plan\n\nLaunch in April, after the security review."
            switch state {
            case .none: break
            case .inPlace: try save("# Q3 plan\n\nLaunch in May.", first)
            case .newVersion, .viewing: try save("# Q3 plan\n\nLaunch in May.", second)
            }
            model.reload()
            if state == .viewing { model.viewNewVersion() }
            return AnyView(ArtifactPanelView(model: model, gmailConnected: false, slackLinks: nil, canSendComments: true,
                                             onSendComments: {}, onClose: {})
                .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }
}
