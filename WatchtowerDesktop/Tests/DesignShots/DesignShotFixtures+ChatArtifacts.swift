import ChatUI
import ChatWire
import DesignKit
import GRDB
import SwiftUI
import WatchtowerChatText
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop
import XCTest

/// The right panel of the Chats tab: the list of the chat's artifacts, the empty list and one artifact open, with the
/// header button above (spec 2026-12-19-chat-finish §9). Its three tabs are in `AgentBrowserShotFixtures`.
@MainActor
enum ChatArtifactsShotFixtures {
    private static var poolPaths: [String] = []
    private static var chats: [ChatViewModel] = []

    static func cleanUp() {
        chats.forEach { $0.conversation.stop() }
        poolPaths.forEach(TestDatabase.cleanup(path:))
        (chats, poolPaths) = ([], [])
    }

    private static let panel = NSSize(width: 440, height: 560)
    /// Every action under the artifact is still there.
    private static let narrowest = NSSize(width: ArtifactPanelFooter.narrowestPanel, height: 420)

    static let shots: [DesignShot] = [
        DesignShot(name: "chat-artifacts-list", prepare: { try await list() }, size: panel),
        DesignShot(name: "chat-artifacts-list-empty", prepare: { try await empty() }, size: panel),
        DesignShot(name: "chat-artifacts-list-kept-edit", prepare: { try await keptEdit() }, size: panel),
        DesignShot(name: "chat-artifacts-open", prepare: { try await open(newer: false) }, size: panel),
        DesignShot(name: "chat-artifacts-open-narrow", prepare: { try await open("plan") }, size: narrowest),
        DesignShot(name: "chat-artifacts-page-narrow", prepare: { try await open("page") }, size: narrowest),
        DesignShot(name: "chat-artifacts-changes-document", prepare: { try await changes(to: "plan") }, size: panel),
        DesignShot(name: "chat-artifacts-changes-code", prepare: { try await changes(to: "job") }, size: panel),
        DesignShot(name: "chat-artifacts-changes-table", prepare: { try await changes(to: "costs") }, size: panel),
        DesignShot(name: "chat-artifacts-changes-narrow", prepare: { try await changes(to: "plan") }, size: narrowest),
        DesignShot(name: "chat-artifacts-version-ready", prepare: { try await open(newer: true) }, size: panel)
    ]

    private struct Sample {
        let key: String
        let kind: String
        let title: String
        let content: String
        var versions = 1
        /// The text of the versions before the last.
        var before: String?
        var edited = false
        let minutes: Int
    }

    private static let plan = """
        # Launch plan

        The launch moves to May. The billing export ships first, the new sign-in a week later.

        ## Steps

        1. Freeze the export format
        2. Invite the first ten customers
        3. Open it to everyone
        """

    private static let samples = [
        Sample(key: "mail", kind: "email", title: "Mail to the Acme team", content: "Hello", minutes: 3_000),
        Sample(key: "page", kind: "html", title: "Status page", content: "<p>Status</p>", versions: 2, edited: true, minutes: 190),
        Sample(key: "costs", kind: "table", title: "Costs by month", content: "Month,Cost\nMay,10\nJune,12",
               versions: 3, minutes: 25),
        Sample(key: "plan", kind: "document", title: "Launch plan", content: plan, versions: 4, minutes: 2)
    ]

    private static let job = """
        func export(_ rows: [Row]) throws -> URL {
            let file = folder.appending(path: "costs.csv")
            try rows.map(\\.line).joined(separator: "\\n").write(to: file)
            return file
        }
        """

    private static let changed = [
        Sample(key: "costs", kind: "table", title: "Costs by month", content: "Month,Owner,Cost\nMay,Ann,10\nJune,Ben,14\nJuly,Ann,9",
               versions: 2, before: "Month,Owner,Cost\nApril,Ann,8\nMay,Ann,10\nJune,Ben,12", minutes: 25),
        Sample(key: "job", kind: "code", title: "Export job", content: job, versions: 2,
               before: job.replacingOccurrences(of: " throws", with: "").replacingOccurrences(of: "costs.csv", with: "out.csv"), minutes: 20),
        Sample(key: "plan", kind: "document", title: "Launch plan", content: plan, versions: 2,
               before: plan.replacingOccurrences(of: "May", with: "June")
                   .replacingOccurrences(of: "first ten", with: "first")
                   .replacingOccurrences(of: "\n3. Open it to everyone", with: ""), minutes: 2)
    ]

    /// A chat with an answer for each version; the last one holds the plan.
    private static func chat(_ samples: [Sample]) async throws -> ChatViewModel {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let id = try await pool.write { db in
            let chat = try TestDatabase.insertChatConversation(db)
            for sample in samples { try store(db, sample, in: chat) }
            return chat
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = ChatViewModel(client: RecordingChatClient(), dbPool: pool, provider: .claude, cliRunner: FakeCLIRunner(), defaults: defaults)
        chats.append(vm)
        vm.select(conversationID: id)
        vm.showArtifactsList()
        for _ in 0..<1_000 where vm.artifactList.rows?.count != samples.count { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertEqual(vm.artifactList.rows?.count, samples.count)
        return vm
    }

    nonisolated private static func store(_ db: Database, _ sample: Sample, in chat: Int64) throws {
        for version in 1...sample.versions {
            let message = try answer(db, in: chat)
            let draft = ArtifactDraft(key: sample.key, kind: sample.kind, title: sample.title, meta: [:],
                                      content: version == sample.versions ? sample.content : sample.before ?? "v\(version)", isComplete: true)
            _ = try ChatArtifactQueries.saveVersion(db, conversationID: chat, messageID: message, draft: draft,
                                                    edited: sample.edited && version == sample.versions)
        }
        try db.execute(sql: """
            UPDATE chat_artifacts SET created_at = unixepoch('now', ?) WHERE conversation_id = ? AND artifact_key = ?
            """, arguments: ["-\(sample.minutes) minutes", chat, sample.key])
    }

    /// The next answer, at the end of the branch.
    nonisolated private static func answer(_ db: Database, in chat: Int64) throws -> Int64 {
        let last = try Int64.fetchOne(db, sql: "SELECT MAX(id) FROM chat_messages WHERE conversation_id = ?", arguments: [chat])
        let id = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "Done.", parentID: last)
        try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [id, chat])
        return id
    }

    private static func view(_ chat: ChatViewModel) -> AnyView {
        AnyView(VStack(spacing: 0) {
            HStack {
                Spacer()
                ChatArtifactsButton(count: chat.artifactList.count, isOpen: true) {}
            }
            .padding(Spacing.cozy)
            ChatInspectorContent(chatVM: chat)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
        .detailBackground())
    }

    private static func list() async throws -> AnyView { try await view(chat(samples)) }

    private static func empty() async throws -> AnyView { try await view(chat([])) }

    /// The plan is being edited, and the owner goes to an answer before it.
    private static func keptEdit() async throws -> AnyView {
        let chat = try await chat(samples)
        chat.openArtifact(key: "plan")
        chat.artifactPanel?.beginEdit()
        chat.artifactPanel?.editText = "Mine"
        let id = try XCTUnwrap(chat.conversationID)
        let leaf = try await XCTUnwrap(chat.dbPool).write { db -> Int64 in
            let leaf = try XCTUnwrap(Int64.fetchOne(db, sql: """
                SELECT MIN(message_id) - 1 FROM chat_artifacts WHERE conversation_id = ? AND artifact_key = 'plan'
                """, arguments: [id]))
            try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [leaf, id])
            return leaf
        }
        let message = ChatFeed.Message(id: leaf, role: "assistant", text: "Done.", status: ChatMessageStatus.complete,
                                       createdAt: .distantPast)
        chat.conversation.store.apply(.snapshot(ChatFeed(conversation: .init(id: id, title: "", lease: nil), messages: [message])))
        chat.feedChanged()
        for _ in 0..<1_000 where chat.artifactList.rows?.count != samples.count - 1 { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertNotNil(chat.keptEditLine)
        return view(chat)
    }

    private static func open(_ key: String) async throws -> AnyView {
        let chat = try await chat(samples)
        chat.openArtifact(key: key)
        return view(chat)
    }

    /// "Show changes" on the second version of `key`.
    private static func changes(to key: String) async throws -> AnyView {
        let chat = try await chat(changed)
        chat.openArtifact(key: key)
        let panel = try XCTUnwrap(chat.artifactPanel)
        panel.showsChanges = true
        await panel.changesTask?.value
        XCTAssertEqual(panel.changes?.isEmpty, false)
        return view(chat)
    }

    /// One artifact; `newer` — an older version is open and a newer one lands.
    private static func open(newer: Bool) async throws -> AnyView {
        let chat = try await chat(samples)
        chat.openArtifact(key: "plan")
        if newer {
            let panel = try XCTUnwrap(chat.artifactPanel)
            panel.choose(3)
            let pool = try XCTUnwrap(chat.dbPool)
            let id = try XCTUnwrap(chat.conversationID)
            let draft = ArtifactDraft(key: "plan", kind: "document", title: "Launch plan", meta: [:],
                                      content: plan + "\n4. Write it up", isComplete: true)
            try await pool.write {
                _ = try ChatArtifactQueries.saveVersion($0, conversationID: id, messageID: answer($0, in: id), draft: draft, edited: false)
            }
            panel.reload()
            XCTAssertNotNil(panel.readyVersion)
        }
        return view(chat)
    }
}
