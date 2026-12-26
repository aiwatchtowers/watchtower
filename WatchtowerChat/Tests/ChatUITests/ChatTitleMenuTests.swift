import ChatWire
import Foundation
import XCTest
@testable import ChatUI

/// What the menu on a chat's title offers (#3691), and that a choice made in an outdated menu changes nothing.
@MainActor
final class ChatTitleMenuTests: XCTestCase {
    private let projects = [ChatList.Project(id: 7, name: "acme-platform"), ChatList.Project(id: 8, name: "acme-site")]

    private let everything = ChatProviderCaps(images: true, pdfs: true, readFolder: true, claudeAITools: true, chatGate: true)

    private struct Rig {
        let client: FakeChatClient
        let composer: ChatComposerModel
        let routing: ChatRoutingModel

        @MainActor
        func content(offersProject: Bool = true) -> ChatTitleMenuContent {
            .make(routing: routing, composer: composer, offersProject: offersProject)
        }

        @MainActor
        func item(_ pick: ChatRoutingMenuItem.Pick) throws -> ChatRoutingMenuItem {
            try XCTUnwrap(routing.menu.flatMap(\.items).first { $0.pick == pick })
        }
    }

    private func catalog(claude: [String] = ["opus", "haiku"], statusError: String? = nil) -> ChatRoutingCatalog {
        ChatRoutingCatalog(providers: [
            .init(id: "claude", displayName: "Claude", reservePeer: "codex", models: claude, caps: everything),
            .init(id: "codex", displayName: "Codex", reservePeer: "claude", models: ["gpt-5.6-sol"], caps: everything)
        ], status: nil, statusError: statusError)
    }

    /// The list came: its models, and the projects a new chat may be started in.
    private func rig(_ id: Int64? = nil, client: FakeChatClient = FakeChatClient()) -> Rig {
        let rig = bare(id, client: client)
        rig.routing.catalog = catalog()
        rig.composer.newChatChoices = ChatNewChatChoices(projects: projects)
        return rig
    }

    /// No list yet.
    private func bare(_ id: Int64? = nil, client: FakeChatClient = FakeChatClient()) -> Rig {
        client.createsOnTurn = true
        let composer = ChatComposerModel(conversation: ChatConversationModel(client: client, conversationID: id))
        return Rig(client: client, composer: composer, routing: ChatRoutingModel(client: client) { composer })
    }

    private func show(
        _ rig: Rig, _ id: Int64, routing: ChatFeed.Routing = .init(mode: "auto"), project: ChatList.Project? = nil, running: Bool = false
    ) {
        rig.composer.conversation.store.apply(.snapshot(ChatFeed(
            conversation: ChatFeed.Conversation(id: id, title: "Plan", project: project, routing: routing,
                                                lease: running ? ChatFeed.Lease(owner: "hub", turnID: "T") : nil),
            messages: [ChatUIFixtures.message(1, role: "user", text: "Hi")]
        )))
    }

    // MARK: - T12: what there is to choose

    func testNoListAndNoProjectIsEmpty() {
        for id in [nil, 5] as [Int64?] {
            let content = bare(id).content()
            XCTAssertTrue(content.isEmpty)
            XCTAssertEqual(content.models, [])
            XCTAssertNil(content.project)
        }
        XCTAssertTrue(ChatTitleMenuContent.make(routing: nil, composer: bare().composer, offersProject: true).isEmpty)
    }

    /// A line that cannot be pressed is not a choice.
    func testAFixedProjectAloneIsEmpty() {
        let saved = rig(5)
        saved.routing.catalog = nil
        show(saved, 5, project: .init(id: 7, name: "acme-platform"))
        XCTAssertEqual(saved.content().project, .fixed("acme-platform"))
        XCTAssertTrue(saved.content().isEmpty)
    }

    func testFailedStatusStillOffersModels() {
        let rig = rig()
        rig.routing.catalog = catalog(statusError: "Couldn't read provider availability")
        let content = rig.content()
        XCTAssertFalse(content.isEmpty)
        XCTAssertTrue(content.modelsEnabled)
        XCTAssertEqual(content.models, rig.routing.menu)
        XCTAssertEqual(content.models.map(\.title), [nil, "Provider", "Model"])
        XCTAssertEqual(rig.routing.phoneLines, [.statusError("Couldn't read provider availability")])
    }

    // MARK: - The present choice

    func testExactlyThePresentChoiceIsMarked() throws {
        let rig = rig()
        func marked() -> [ChatRoutingMenuItem.Pick] {
            rig.routing.menu.flatMap(\.items).filter(rig.routing.isCurrent).map(\.pick)
        }
        XCTAssertEqual(marked(), [.automatic], "an automatic chat is not pinned to the provider it guesses")
        XCTAssertTrue(rig.routing.pickIfOffered(try rig.item(.provider("codex"))))
        XCTAssertEqual(marked(), [.provider("codex"), .model("")])
        XCTAssertTrue(rig.routing.pickIfOffered(try rig.item(.model("gpt-5.6-sol"))))
        XCTAssertEqual(marked(), [.provider("codex"), .model("gpt-5.6-sol")])
        XCTAssertTrue(rig.routing.pickIfOffered(try rig.item(.automatic)))
        XCTAssertEqual(marked(), [.automatic])
    }

    // MARK: - T13: the list changed while the menu was up

    func testChoiceNoLongerOfferedChangesNothing() throws {
        let rig = rig()
        let old = try rig.item(.model("haiku"))
        rig.routing.pick(try rig.item(.model("opus")))
        let before = rig.routing.request
        rig.routing.catalog = catalog(claude: ["opus"])
        XCTAssertFalse(rig.routing.pickIfOffered(old))
        XCTAssertEqual(rig.routing.request, before)

        let provider = try rig.item(.provider("codex"))
        rig.routing.catalog = nil
        XCTAssertFalse(rig.routing.pickIfOffered(provider), "the list is gone")
        XCTAssertEqual(rig.routing.request, before)
    }

    func testAProjectNoLongerOfferedChangesNothing() {
        let rig = rig()
        XCTAssertTrue(rig.composer.pickProjectIfOffered(7))
        rig.composer.newChatChoices = ChatNewChatChoices(projects: [projects[0]])
        XCTAssertFalse(rig.composer.pickProjectIfOffered(8))
        XCTAssertEqual(rig.composer.projectID, 7)
        XCTAssertTrue(rig.composer.pickProjectIfOffered(nil), "No project is always offered")
        XCTAssertNil(rig.composer.projectID)
    }

    // MARK: - T14: the chat is made meanwhile

    func testFirstSendFixesTheProject() async throws {
        let client = FakeChatClient()
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.turn(ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t1", conversationID: 12)))
        }
        let rig = rig(client: client)
        XCTAssertEqual(rig.content().project, .choose(projects, current: nil))
        XCTAssertTrue(rig.composer.pickProjectIfOffered(7))
        XCTAssertEqual(rig.content().project, .choose(projects, current: 7))

        rig.composer.draft = "New topic"
        let send = Task { await rig.composer.send() }
        guard case let .turn(request)? = await client.nextOp() else { return XCTFail("no chat_turn") }
        XCTAssertEqual(request.projectID, 7)
        XCTAssertEqual(rig.content().project, .fixed("acme-platform"), "the first question is on its way with it")
        XCTAssertFalse(rig.composer.pickProjectIfOffered(8), "too late for the send on its way")
        await gate.release()
        let sent = await send.value
        XCTAssertTrue(sent)

        XCTAssertEqual(rig.content().project, .fixed("acme-platform"))
        XCTAssertFalse(rig.composer.pickProjectIfOffered(8))
        XCTAssertEqual(rig.composer.projectID, 7)
        show(rig, 12, project: .init(id: 7, name: "acme-platform"))
        XCTAssertFalse(rig.composer.pickProjectIfOffered(nil))
        XCTAssertEqual(rig.content().project, .fixed("acme-platform"))
    }

    func testARefusedFirstSendOffersTheProjectAgain() async {
        let client = FakeChatClient()
        client.respond { _ in .refused(code: "invalid", message: "The hub refused it.") }
        let rig = rig(client: client)
        XCTAssertTrue(rig.composer.pickProjectIfOffered(7))
        rig.composer.draft = "New topic"
        let sent = await rig.composer.send()
        XCTAssertFalse(sent)
        XCTAssertEqual(rig.content().project, .choose(projects, current: 7))
    }

    // MARK: - T15: a choice belongs to its composer

    func testNewComposerLosesTheChoice() throws {
        let left = rig()
        XCTAssertTrue(left.routing.pickIfOffered(try left.item(.provider("codex"))))
        XCTAssertTrue(left.composer.pickProjectIfOffered(7))
        left.composer.draft = "Half a question"

        let next = rig()
        next.composer.absorb(left.composer.keptDraft)
        XCTAssertEqual(next.composer.draft, "Half a question")
        XCTAssertTrue(next.routing.automatic)
        XCTAssertNil(next.composer.routing)
        XCTAssertEqual(next.content().project, .choose(projects, current: nil))

        let saved = rig(5)
        show(saved, 5, routing: .init(mode: "pinned", provider: "claude", model: "opus"))
        XCTAssertEqual(saved.routing.request, ChatRouting(mode: "pinned", provider: "claude", model: "opus"))
        XCTAssertTrue(saved.routing.isCurrent(try saved.item(.model("opus"))))
    }

    // MARK: - What is off

    func testRunningTurnTurnsModelsOff() throws {
        let rig = rig(5)
        show(rig, 5, project: .init(id: 7, name: "acme-platform"), running: true)
        XCTAssertFalse(rig.content().modelsEnabled)
        XCTAssertFalse(rig.content().isEmpty, "the menu stays")
        XCTAssertEqual(rig.content().models, rig.routing.menu)
        XCTAssertEqual(rig.content().project, .fixed("acme-platform"))
        let before = rig.routing.request
        XCTAssertFalse(rig.routing.pickIfOffered(try rig.item(.model("opus"))))
        XCTAssertEqual(rig.routing.request, before)

        show(rig, 5, project: .init(id: 7, name: "acme-platform"))
        XCTAssertTrue(rig.content().modelsEnabled)
    }

    func testWatchmanOffersModelOnly() {
        let content = rig().content(offersProject: false)
        XCTAssertNil(content.project)
        XCTAssertFalse(content.isEmpty)
    }
}
