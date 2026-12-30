import ChatUI
import ChatWire
import SwiftUI
import ViewInspector
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import DesignKit
import WatchtowerTestSupport
import XCTest

/// The "?" on every tab (quiet start spec §4.1): its button, its card, its questions and what they do with and without
/// AI. The help chat behind it is `HelpChatTests`.
@MainActor
final class ScreenHelpTests: XCTestCase {
    private var manager: DatabaseManager!
    private var path: String!
    private var suite = ""
    private var defaults: UserDefaults!
    private var engine: HelpChatEngine!
    private var tool: ToolLookup!
    private var opened: [URL] = []
    private var app: AppState!

    override func setUp() async throws {
        _ = NSApplication.shared // ⌘/ asks it for the key window
        (manager, path) = try TestDatabase.createDatabaseManager()
        suite = "ScreenHelpTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        let engine = HelpChatEngine()
        let tool = ToolLookup()
        (self.engine, self.tool) = (engine, tool)
        app = AppState.isolated()
        app.databaseManager = manager
        app.chatEnvironment = ChatEnvironment(client: engine, clock: NoSleep(), defaults: defaults) { engine.now }
        app.helpChat.openURL = { [weak self] in self?.opened.append($0) }
        app.screenHelp.provider = { "claude" }
        app.screenHelp.locateTool = { await tool.locate($0) }
        app.selectedDestination = .targets
    }

    override func tearDown() async throws {
        tool.release()
        for chat in [app.chatViewModel, app.helpViewModel].compactMap({ $0 }) {
            chat.conversation.stop()
            chat.list.stop()
        }
        app = nil
        UserDefaults.standard.removePersistentDomain(forName: suite)
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Helpers

    private func until(_ what: String, line: UInt = #line, _ condition: () -> Bool) async {
        let holds = await settles(condition)
        XCTAssertTrue(holds, what, line: line)
    }

    /// `until` for what is read off the screen: each look costs a layout, so there are few.
    private func drawn(_ text: String, in hosted: Hosted, line: UInt = #line) async {
        let holds = await settles(turns: 20, rests: 100) { hosted.labels().contains(text) }
        XCTAssertTrue(holds, "\(text) in \(hosted.labels())", line: line)
    }

    /// Gives what should not happen the turns to happen.
    private func rest() async { _ = await settles(turns: 300) { false } }

    private func card(typed: String = "") throws -> InspectableView<ViewType.ClassifiedView> {
        try ScreenHelpCard(destination: app.screenHelp.destination, text: typed).environment(app).inspect()
    }

    private func topRow(folded: Bool = false) throws -> InspectableView<ViewType.ClassifiedView> {
        try SidebarTopRow(showMenu: .constant(!folded)).environment(app).inspect()
    }

    /// Opens the card on `destination` through its button.
    private func open(on destination: SidebarDestination = .targets) throws {
        app.selectedDestination = destination
        try topRow().find(ScreenHelpButton.self).find(ViewType.Button.self).tap()
    }

    /// The card of a Mac without the provider's tool.
    private func openWithoutATool(on destination: SidebarDestination = .targets) async throws {
        tool.answer = .notFound
        try open(on: destination)
        await until("the check is over") { self.app.screenHelp.isToolMissing }
    }

    private func question(_ index: Int, of destination: SidebarDestination = .targets) -> ScreenQuestion {
        ScreenHelpTable.help(for: destination).questions[index]
    }

    // MARK: - Table

    func testEveryDestinationHasOneToThreeQuestions() {
        for destination in SidebarDestination.allCases {
            let help = ScreenHelpTable.help(for: destination)
            XCTAssertEqual(help.title, "About \(destination.title)")
            let texts = help.questions.map(\.text)
            XCTAssertTrue((1...3).contains(texts.count), destination.title)
            XCTAssertEqual(Set(texts).count, texts.count, destination.title)
            XCTAssertFalse(texts.contains { $0.trimmingCharacters(in: .whitespaces).isEmpty }, destination.title)
        }
        let all = SidebarDestination.allCases.flatMap { ScreenHelpTable.help(for: $0).questions }
        let direct = all.filter { $0.action != .ask }
        XCTAssertEqual(direct.map(\.text), ["Which reactions are commands?"])
    }

    func testEveryQuestionNamesAnExistingGuideSection() throws {
        let guide = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent()
            .appendingPathComponent("docs/guide")
        var checked = 0
        for destination in SidebarDestination.allCases {
            for question in ScreenHelpTable.help(for: destination).questions {
                let page = try String(contentsOf: guide.appendingPathComponent(question.guide.path), encoding: .utf8)
                checked += 1
                guard let anchor = question.guide.anchor else { continue }
                XCTAssertTrue(Self.anchors(of: page).contains(anchor), "\(question.guide.path)#\(anchor)")
            }
        }
        XCTAssertGreaterThanOrEqual(checked, SidebarDestination.allCases.count)
    }

    /// The anchors of a page's `##` and `###` headings, outside code fences, as `guide.go`'s `Slug` makes them.
    private static func anchors(of page: String) -> Set<String> {
        var seen: [String: Int] = [:]
        var anchors: Set<String> = []
        var fence: String?
        for line in page.components(separatedBy: "\n") {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            if let open = fence {
                if trimmed.hasPrefix(open) { fence = nil }
                continue
            }
            if trimmed.hasPrefix("```") || trimmed.hasPrefix("~~~") {
                fence = String(trimmed.prefix(3))
                continue
            }
            guard let mark = ["## ", "### "].first(where: line.hasPrefix) else { continue }
            let heading = line.dropFirst(mark.count).trimmingCharacters(in: .whitespaces).lowercased()
            let slug = String(heading.compactMap { char -> Character? in
                if char == " " { return "-" }
                return char == "-" || char == "_" || char.isLetter || char.isNumber ? char : nil
            })
            let repeats = seen[slug, default: 0]
            seen[slug] = repeats + 1
            anchors.insert(repeats == 0 ? slug : "\(slug)-\(repeats)")
        }
        return anchors
    }

    // MARK: - Button

    func testTheButtonIsInTheMenuRowOpenAndFolded() throws {
        for destination in SidebarDestination.allCases {
            app.selectedDestination = destination
            for folded in [false, true] {
                let buttons = try topRow(folded: folded).findAll(ScreenHelpButton.self)
                XCTAssertEqual(buttons.count, 1, "\(destination.title), folded: \(folded)")
                try buttons.first?.find(ViewType.Button.self).tap()
                XCTAssertTrue(app.isScreenHelpShown)
                XCTAssertEqual(app.screenHelp.destination, destination)
                let shown = try topRow(folded: folded).find(ScreenHelpButton.self).find(ViewType.Button.self)
                XCTAssertTrue(try shown.accessibilityTraits().contains(.isSelected), "VoiceOver hears that the card is open")
                try topRow(folded: folded).find(ScreenHelpButton.self).find(ViewType.Button.self).tap()
                XCTAssertFalse(app.isScreenHelpShown, "\"?\" again closes it")
                let closed = try topRow(folded: folded).find(ScreenHelpButton.self).find(ViewType.Button.self)
                XCTAssertFalse((try? closed.accessibilityTraits().contains(.isSelected)) ?? false)
            }
        }
    }

    /// Beside the fold button, and under it in the rail; both stay in the window's menu column.
    func testTheButtonStandsBesideTheFoldButtonAndUnderItWhenFolded() throws {
        func frames(folded: Bool) throws -> (fold: NSRect, help: NSRect) {
            let row = SidebarTopRow(showMenu: .constant(!folded)).environment(app).frame(width: folded ? 52 : 180)
            let hosted = Hosted(row, size: NSSize(width: folded ? 52 : 180, height: 90))
            defer { hosted.close() }
            return (try hosted.frame(ofButton: folded ? "Expand Menu (⌘B)" : "Collapse Menu (⌘B)"),
                    try hosted.frame(ofButton: "Help with this screen"))
        }
        let open = try frames(folded: false)
        XCTAssertEqual(open.fold.midY, open.help.midY, accuracy: 2)
        XCTAssertGreaterThan(open.help.minX, open.fold.maxX)
        let folded = try frames(folded: true)
        XCTAssertEqual(folded.fold.midX, folded.help.midX, accuracy: 2)
        XCTAssertLessThan(folded.help.maxY, folded.fold.minY + 1, "under it (screen coordinates go up)")
    }

    func testInboxHasOneQuestionMark() async throws {
        let vm = ActionStripViewModel(dbPool: manager.dbPool, cliRunner: FakeCLIRunner(), defaults: defaults)
        await vm.refresh()
        let header = try InboxListSwitcher(vm: vm).inspect()
        let icons = header.findAll(ViewType.Image.self).compactMap { try? $0.actualImage().name() }
        XCTAssertTrue(icons.contains("plus"), "the header is read: \(icons)")
        XCTAssertFalse(icons.contains { $0.hasPrefix("questionmark") }, "\(icons)")
        app.selectedDestination = .inbox
        XCTAssertEqual(try topRow().findAll(ScreenHelpButton.self).count, 1)
    }

    func testTheTourKeepsTheCardClosed() throws {
        app.mainWindowHasSheet = { false }
        try open()
        XCTAssertTrue(app.isScreenHelpShown)
        app.openWelcomeTour()
        XCTAssertTrue(app.isWelcomeTourShown)
        XCTAssertFalse(app.isScreenHelpShown, "the tour closes it")
        app.toggleScreenHelp()
        XCTAssertFalse(app.isScreenHelpShown, "and keeps it closed")
        app.closeWelcomeTour(dontShowAgain: false)
        XCTAssertFalse(app.isScreenHelpShown)
        app.toggleScreenHelp()
        XCTAssertTrue(app.isScreenHelpShown)
    }

    func testCardClosesOnEscTabChangeAndCommandSlash() throws {
        try open()
        try card().find(ViewType.VStack.self).callOnExitCommand()
        XCTAssertFalse(app.isScreenHelpShown, "Esc")

        try open()
        app.selectedDestination = .targets
        XCTAssertTrue(app.isScreenHelpShown, "the same tab")
        app.selectedDestination = .usage
        XCTAssertFalse(app.isScreenHelpShown, "another tab")
        app.selectedDestination = .targets
        XCTAssertFalse(app.isScreenHelpShown, "and back")

        try open()
        app.isScreenHelpShown = false // what the popover sets on a click outside
        XCTAssertFalse(app.isScreenHelpShown)

        try open()
        app.askWatchtower()
        XCTAssertFalse(app.isScreenHelpShown)
        XCTAssertEqual(app.chatPanel, .ask, "⌘/ does what it does today")
    }

    // MARK: - Card

    func testTheFieldSendsTheTypedWordsWithTheScreen() async throws {
        for blank in ["", " \n "] {
            try open(on: .usage)
            try card(typed: blank).find(ViewType.TextField.self).callOnSubmit()
            await rest()
            XCTAssertTrue(app.isScreenHelpShown, "nothing to send")
            XCTAssertTrue(engine.turns.isEmpty)
            app.closeScreenHelp()
        }
        try open(on: .usage)
        try card(typed: " What is this number? ").find(ViewType.TextField.self).callOnSubmit()
        await until("it is sent") { !self.engine.turns.isEmpty }
        XCTAssertFalse(app.isScreenHelpShown)
        XCTAssertEqual(engine.turns.map(\.text), ["What is this number?"])
        XCTAssertEqual(engine.turns.last?.screenContext, app.currentScreenContext().block)
        XCTAssertEqual(app.chatPanel, .help)
        XCTAssertTrue(opened.isEmpty)
    }

    func testAReadyQuestionClosesTheCardAndIsSent() async throws {
        try open()
        XCTAssertNoThrow(try card().find(text: "About Targets"))
        try card().find(button: "What is a target for?").tap()
        await until("it is sent") { !self.engine.turns.isEmpty }
        XCTAssertFalse(app.isScreenHelpShown)
        XCTAssertEqual(engine.turns.map(\.text), ["What is a target for?"])
        XCTAssertEqual(app.chatPanel, .help)
        XCTAssertTrue(opened.isEmpty)

        // Its section is offered when the provider is not signed in.
        let help = try XCTUnwrap(app.helpViewModel)
        await until("the answer runs") { help.conversation.isTurnRunning }
        engine.finish(try XCTUnwrap(help.conversationID), code: "auth")
        await until("the error is read") { help.messages.last?.errorCode == "auth" }
        XCTAssertEqual(help.guideSection(under: try XCTUnwrap(help.messages.last)), question(0).guide)
    }

    /// A second click or Return before the card is gone asks nothing.
    func testADoublePressAsksOnce() async throws {
        try open()
        let ready = try card().find(button: "What is a target for?")
        try ready.tap()
        try ready.tap()
        await until("it is answered") { self.engine.turns.last.map { self.engine.isAnswering($0.conversationID) } == true }
        engine.finish(try XCTUnwrap(engine.turns.last?.conversationID))
        await rest()
        XCTAssertEqual(engine.turns.map(\.text), ["What is a target for?"])

        try open()
        let field = try card(typed: "And this?").find(ViewType.TextField.self)
        try field.callOnSubmit()
        try field.callOnSubmit()
        await until("the typed one is answered") {
            self.engine.turns.count == 2 && self.engine.turns.last.map { self.engine.isAnswering($0.conversationID) } == true
        }
        engine.finish(try XCTUnwrap(engine.turns.last?.conversationID))
        await rest()
        XCTAssertEqual(engine.turns.map(\.text), ["What is a target for?", "And this?"])

        try open(on: .inbox)
        let sheet = try card().find(button: "Which reactions are commands?")
        try sheet.tap()
        try sheet.tap()
        await rest()
        XCTAssertEqual(app.screenHelp.cheatSheetRequests, 1)
    }

    func testReadTheGuideOpensTheGuide() async throws {
        try open()
        try card().find(button: "Read the guide").tap()
        XCTAssertEqual(opened, [GuideLinks.readme])
        XCTAssertFalse(app.isScreenHelpShown)

        try await openWithoutATool()
        try card().find(button: "Read the guide").tap()
        XCTAssertEqual(opened, [GuideLinks.readme, GuideLinks.readme])
    }

    func testNoToolReplacesTheFieldWithSetUpAI() async throws {
        try open()
        XCTAssertNoThrow(try card().find(ViewType.TextField.self))
        XCTAssertThrowsError(try card().find(button: "Set Up AI"))
        XCTAssertTrue(try arrows().isEmpty, "with AI no question has one")
        app.closeScreenHelp()

        try await openWithoutATool()
        XCTAssertThrowsError(try card().find(ViewType.TextField.self))
        XCTAssertNoThrow(try card().find(text: "AI isn't set up. Questions open the guide."))
        XCTAssertEqual(try arrows(), ScreenHelpTable.help(for: .targets).questions.map(\.text))
        var settings = 0
        app.openSettingsWindow = { settings += 1 }
        app.settingsTab = .general
        try card().find(button: "Set Up AI").tap()
        XCTAssertEqual(settings, 1)
        XCTAssertEqual(app.settingsTab, .system, "Settings → AI is on System")
        XCTAssertFalse(app.isScreenHelpShown)

        try await openWithoutATool(on: .inbox)
        XCTAssertEqual(try arrows(), [question(0, of: .inbox).text, question(1, of: .inbox).text],
                       "the cheat sheet does not open the guide")
    }

    /// The questions marked with an arrow.
    private func arrows() throws -> [String] {
        try card().findAll(ScreenQuestionRow.self).compactMap { row in
            let icons = row.findAll(ViewType.Image.self).compactMap { try? $0.actualImage().name() }
            return icons.contains("arrow.up.right") ? try row.actualView().question.text : nil
        }
    }

    // MARK: - No AI

    func testNoToolOpensTheGuideAndMakesNoChatCall() async throws {
        // New chats an earlier run left behind: a starting model discards them.
        let stale = [(ChatViewModel.Role.work, 7), (.help, 8)].map {
            (key: ChatViewModel.savedKey("landingDraft.engine", role: $0.0, manager.dbPool), chat: SavedChat(id: $0.1, createdAt: 1))
        }
        try await manager.dbPool.write { db in
            for draft in stale { try TestDatabase.insertMainChat(db, id: draft.chat.id, createdAt: draft.chat.createdAt) }
        }
        for draft in stale { defaults.set(draft.chat.defaultsValue, forKey: draft.key) }
        try await openWithoutATool()
        try card().find(button: "How do I split a target into steps?").tap()
        await until("the guide opens") { !self.opened.isEmpty }
        await rest()
        XCTAssertEqual(opened, [GuideLinks.url(path: "features/targets.md", anchor: "how-it-works")])
        XCTAssertTrue(engine.ops.isEmpty, "\(engine.ops)")
        XCTAssertNil(app.chatPanel)
        XCTAssertFalse(app.isScreenHelpShown)
        XCTAssertEqual(tool.asked, ["claude"], "the preferred provider's tool")
        XCTAssertEqual(stale.map { SavedChat(defaultsValue: defaults.object(forKey: $0.key))?.id }, [7, 8], "left for the first real use")
    }

    /// The models are there by the press when the tool is; a late answer about a card that is gone makes none.
    func testTheChatIsMadeOnceTheToolIsFound() async throws {
        tool.hold()
        try open()
        await until("the check runs") { self.tool.asked.count == 1 }
        app.closeScreenHelp()
        tool.release()
        await rest()
        XCTAssertNil(app.helpViewModel)
        try open()
        XCTAssertNil(app.helpViewModel, "not before the check answers")
        await until("the chat is made") { self.app.helpViewModel != nil }
    }

    /// Pressed before the check answers, the question makes the models itself. With the chat out of reach its chat cannot
    /// be made, so it stays in the box and is not sent later.
    func testAPressAheadOfTheCheckKeepsAnUnsentQuestionInTheBox() async throws {
        tool.hold()
        engine.report(.unavailable)
        try open()
        await app.press(question(0))
        XCTAssertEqual(app.helpViewModel?.composer.draft, "What is a target for?")
        XCTAssertTrue(engine.turns.isEmpty)
        engine.report(.connected)
        await rest()
        XCTAssertTrue(engine.turns.isEmpty, "never sent later by itself")
        XCTAssertEqual(app.chatPanel, .help)
    }

    func testAPendingOrFailedCheckCountsAsAvailable() async throws {
        tool.hold()
        tool.answer = .notFound
        try open()
        await until("the check runs") { self.tool.asked.count == 1 }
        XCTAssertNoThrow(try card().find(ViewType.TextField.self))
        try card().find(button: "What is a target for?").tap()
        await until("it is sent") { self.engine.turns.count == 1 }
        XCTAssertTrue(opened.isEmpty)

        // The late answer is about a card that is gone.
        tool.answer = .failed("no such command")
        try open()
        tool.release()
        await until("both checks ran") { self.tool.asked.count == 2 }
        await rest()
        XCTAssertFalse(app.screenHelp.isToolMissing)
        XCTAssertNoThrow(try card().find(ViewType.TextField.self))
        app.closeScreenHelp()

        // A tool installed since the last look: each opening looks again.
        try await openWithoutATool()
        app.closeScreenHelp()
        tool.answer = .found("/opt/acme/claude")
        try open()
        XCTAssertFalse(app.screenHelp.isToolMissing)
        await until("it looked") { self.tool.asked.count == 4 }
        await rest()
        XCTAssertFalse(app.screenHelp.isToolMissing)
    }

    func testAProviderWithoutAToolCountsAsAvailable() async throws {
        tool.answer = .notFound
        for provider in ["ollama", "no-such-provider"] {
            app.screenHelp.provider = { provider }
            try open()
            await rest()
            XCTAssertFalse(app.screenHelp.isToolMissing, provider)
            XCTAssertNoThrow(try card().find(ViewType.TextField.self))
            app.closeScreenHelp()
        }
        XCTAssertTrue(tool.asked.isEmpty, "there is nothing to look for")
    }

    func testCheatSheetOpensWithoutAProvider() async throws {
        for isToolMissing in [true, false] {
            if isToolMissing { try await openWithoutATool(on: .inbox) } else {
                tool.answer = .found("/opt/acme/claude")
                try open(on: .inbox)
            }
            let before = app.screenHelp.cheatSheetRequests
            try card().find(button: "Which reactions are commands?").tap()
            await until("it is asked for") { self.app.screenHelp.cheatSheetRequests == before + 1 }
            XCTAssertFalse(app.isScreenHelpShown)
        }
        await rest()
        XCTAssertTrue(engine.ops.isEmpty, "no chat call: \(engine.ops)")
        XCTAssertTrue(opened.isEmpty)
        XCTAssertNil(app.chatPanel)
    }

    /// The Inbox opens the sheet in its card pane, in place of what was there.
    func testTheInboxShowsTheCheatSheetItIsAskedFor() async throws {
        let vm = ActionStripViewModel(dbPool: manager.dbPool, cliRunner: FakeCLIRunner(), defaults: defaults)
        await vm.refresh()
        vm.openLegacy(.messages)
        let requests = Requests()
        let hosted = Hosted(InboxHost(vm: vm, requests: requests), size: NSSize(width: 900, height: 600))
        defer { hosted.close() }
        await drawn("New Automation", in: hosted)
        XCTAssertFalse(hosted.labels().contains(ReactionCheatSheetView.editLabel))
        requests.count += 1
        await drawn(ReactionCheatSheetView.editLabel, in: hosted)
    }

    @Observable
    final class Requests { var count = 0 }

    private struct InboxHost: View {
        let vm: ActionStripViewModel
        let requests: Requests

        var body: some View {
            ActionStripActionsView(
                vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
                onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, cheatSheetRequests: requests.count)
        }
    }
}

/// Where the provider's tool is, as the test says; held back until `release()` after a `hold()`.
private final class ToolLookup: @unchecked Sendable {
    private let lock = NSLock()
    private var recorded: [String] = []
    private var current = AgentLookup.found("/opt/acme/claude")
    private var isHeld = false
    private var waiting: [CheckedContinuation<Void, Never>] = []

    var asked: [String] { lock.withLock { recorded } }
    var answer: AgentLookup {
        get { lock.withLock { current } }
        set { lock.withLock { current = newValue } }
    }

    func hold() { lock.withLock { isHeld = true } }

    func release() {
        let held = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
            isHeld = false
            defer { waiting = [] }
            return waiting
        }
        held.forEach { $0.resume() }
    }

    func locate(_ provider: String) async -> AgentLookup {
        let answer = lock.withLock { recorded.append(provider); return current }
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let goes = lock.withLock { () -> Bool in
                if isHeld { waiting.append(continuation) }
                return !isHeld
            }
            if goes { continuation.resume() }
        }
        return answer
    }
}

/// A view in a window that is never ordered in, read through accessibility.
@MainActor
private final class Hosted {
    private let window: NSWindow
    private let view: NSView

    init(_ root: some View, size: NSSize) {
        view = NSHostingView(rootView: root.frame(width: size.width, height: size.height, alignment: .top))
        view.frame = NSRect(origin: .zero, size: size)
        window = NSWindow(contentRect: view.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        view.layoutSubtreeIfNeeded()
    }

    func close() { window.close() }

    /// The labels of what is drawn (buttons; a plain text has none).
    func labels() -> [String] { elements().compactMap { $0.accessibilityLabel?() } }

    func frame(ofButton label: String) throws -> NSRect {
        let button = try XCTUnwrap(elements().first {
            $0.accessibilityRole?() == .button && ($0.accessibilityLabel?() == label || $0.accessibilityHelp?() == label)
        }, label)
        return try XCTUnwrap(button.accessibilityFrame?(), label)
    }

    private func elements() -> [AnyObject] {
        func collect(_ element: AnyObject) -> [AnyObject] {
            [element] + (element.accessibilityChildren?() ?? []).flatMap { collect($0 as AnyObject) }
        }
        view.layoutSubtreeIfNeeded()
        assistiveClient(true)
        defer { assistiveClient(false) }
        return collect(view)
    }

    private func assistiveClient(_ isOn: Bool) {
        (NSApplication.shared as AnyObject).accessibilitySetValue?(
            isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
    }
}

/// A chat clock whose sleeps never end by themselves.
private struct NoSleep: ChatUIClock {
    func sleep(for duration: Duration) async throws { try await Task.sleep(for: .seconds(1_000_000)) }
}
