import ChatWire
import Foundation
import XCTest
@testable import ChatUI

/// What the menu on a chat's title offers (#3691), and that a choice made in an outdated menu changes nothing.
@MainActor
final class ChatTitleMenuTests: XCTestCase {
    private let projects = [ChatList.Project(id: 7, name: "acme-platform"), ChatList.Project(id: 8, name: "acme-site")]

    private let everything = ChatProviderCaps(images: true, pdfs: true, readFolder: true, assistantConnectors: true, chatGate: true)

    private struct Rig {
        let client: FakeChatClient
        let composer: ChatComposerModel
        let routing: ChatRoutingModel

        @MainActor
        func content(offersProject: Bool = true, listed: ChatList.Conversation? = nil) -> ChatTitleMenuContent {
            .make(routing: routing, composer: composer, offersProject: offersProject, listed: listed)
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

    /// The hub's read of the providers failed: a pick would pin a provider with no name, which the hub refuses.
    func testNoProviderToPinOffersTheProjectOnly() throws {
        let rig = rig()
        let automatic = try rig.item(.automatic)
        rig.routing.catalog = ChatRoutingCatalog(providers: [], status: nil, statusError: "Couldn't read provider availability")
        XCTAssertEqual(rig.content().models, [])
        XCTAssertEqual(rig.content().project, .choose(projects, current: nil))
        XCTAssertFalse(rig.content().isEmpty)
        XCTAssertTrue(rig.content(offersProject: false).isEmpty)
        for item in rig.routing.menu.flatMap(\.items) + [automatic] {
            XCTAssertFalse(rig.routing.pickIfOffered(item), item.label)
        }
        XCTAssertNil(rig.composer.routing, "no provider is pinned")
    }

    // MARK: - The present choice

    func testAPinnedModelNotInTheListIsNamed() throws {
        let rig = rig(5)
        show(rig, 5, routing: .init(mode: "pinned", provider: "claude", model: "opus-old"))
        let models = try XCTUnwrap(rig.content().models.last)
        XCTAssertEqual(models.title, "Model")
        XCTAssertEqual(models.items.map(\.label), ["Auto", "opus", "haiku", "opus-old"])
        XCTAssertEqual(models.items.filter(rig.routing.isCurrent).map(\.label), ["opus-old"])
        XCTAssertFalse(rig.routing.pickIfOffered(try XCTUnwrap(models.items.last)))
        XCTAssertNil(rig.composer.routing, "the chat keeps its own routing")
        XCTAssertFalse(rig.routing.menu.flatMap(\.items).contains { $0.label == "opus-old" }, "the Mac's menu is as it was")

        XCTAssertTrue(rig.routing.pickIfOffered(try rig.item(.model("opus"))))
        XCTAssertEqual(rig.content().models, rig.routing.menu, "no line for a model that is not picked")
    }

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

    /// A new list replaces the projects; a picked project it no longer has does not go with the send.
    func testANewListReplacesTheProjects() async throws {
        let client = FakeChatClient()
        let rig = rig(client: client)
        XCTAssertTrue(rig.composer.pickProjectIfOffered(7))
        let added = [projects[0], ChatList.Project(id: 9, name: "acme-docs")]
        rig.composer.offerProjects(added)
        XCTAssertEqual(rig.content().project, .choose(added, current: 7), "a pick the list still has stays")
        XCTAssertTrue(rig.composer.pickProjectIfOffered(9))

        rig.composer.offerProjects(projects)
        XCTAssertEqual(rig.content().project, .choose(projects, current: nil))
        rig.composer.draft = "New topic"
        let send = Task { await rig.composer.send() }
        guard case let .turn(request)? = await client.nextOp() else { return XCTFail("no chat_turn") }
        XCTAssertNil(request.projectID)
        _ = await send.value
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

    /// A saved chat without its feed: the project of its row in the list, and nothing where that is not known either.
    func testASavedChatWithoutItsFeedDoesNotGuessItsProject() {
        let saved = rig(5)
        XCTAssertNil(saved.content().project)
        XCTAssertFalse(saved.content().isEmpty, "the models are there")
        func row(_ project: ChatList.Project?) -> ChatList.Conversation {
            ChatList.Conversation(id: 5, title: "Plan", pinned: false, updatedAt: Date(timeIntervalSince1970: 0),
                                  project: project, state: .read, lastLine: "")
        }
        XCTAssertEqual(saved.content(listed: row(projects[1])).project, .fixed("acme-site"))
        XCTAssertEqual(saved.content(listed: row(nil)).project, .fixed("No project"))
        show(saved, 5, project: projects[0])
        XCTAssertEqual(saved.content(listed: row(projects[1])).project, .fixed("acme-platform"), "the feed is the newer word")
    }

    /// The first question on its way holds project 8 when a list without it comes: the locked line names what was sent.
    /// `echo` ends the send; what the request carried is returned.
    private func sendWhileTheProjectGoes(_ echo: ChatEcho) async throws -> (Rig, FakeChatClient) {
        let client = FakeChatClient()
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return echo
        }
        let rig = rig(client: client)
        XCTAssertTrue(rig.composer.pickProjectIfOffered(8))
        rig.composer.draft = "New topic"
        let send = Task { await rig.composer.send() }
        guard case let .turn(request)? = await client.nextOp() else {
            XCTFail("no chat_turn")
            return (rig, client)
        }
        XCTAssertEqual(request.projectID, 8)
        rig.composer.offerProjects([projects[0]])
        XCTAssertEqual(rig.content().project, .fixed("acme-site"), "the request carries it")
        await gate.release()
        _ = await send.value
        return (rig, client)
    }

    func testAListDuringTheFirstSendKeepsTheSentProject() async throws {
        let started = ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t1", conversationID: 12)
        let (rig, _) = try await sendWhileTheProjectGoes(.applied(.turn(started)))
        XCTAssertEqual(rig.content().project, .fixed("acme-site"))
    }

    /// The very first list comes while the chat is being made: it is not lost, and the chat keeps its project.
    func testTheFirstListDuringTheFirstSendIsKept() async throws {
        let client = FakeChatClient()
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.turn(ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t1", conversationID: 12)))
        }
        let rig = rig(client: client)
        rig.composer.newChatChoices = nil
        rig.composer.projectID = 8
        rig.composer.draft = "New topic"
        let send = Task { await rig.composer.send() }
        guard case .turn? = await client.nextOp() else { return XCTFail("no chat_turn") }
        rig.composer.offerProjects(projects)
        await gate.release()
        let sent = await send.value
        XCTAssertTrue(sent)
        XCTAssertEqual(rig.composer.conversation.conversationID, 12)
        XCTAssertEqual(rig.composer.newChatChoices, ChatNewChatChoices(projects: projects))
        XCTAssertEqual(rig.composer.projectID, 8)
        XCTAssertEqual(rig.content().project, .fixed("acme-site"))
    }

    func testARefusedFirstSendDropsAProjectThatIsGone() async throws {
        let (rig, client) = try await sendWhileTheProjectGoes(.refused(code: "invalid", message: "The hub refused it."))
        XCTAssertEqual(rig.content().project, .choose([projects[0]], current: nil))
        let again = Task { await rig.composer.send() }
        guard case let .turn(request)? = await client.nextOp() else { return XCTFail("no second chat_turn") }
        XCTAssertNil(request.projectID, "a gone project is not sent a second time")
        _ = await again.value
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
