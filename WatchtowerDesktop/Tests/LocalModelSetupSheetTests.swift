import AppKit
import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The setup window as the owner presses it, over a real `LocalModelSetup`.
@MainActor
final class LocalModelSetupSheetTests: XCTestCase {
    private typealias State = LocalModelSetupStage.State
    private var stages: [LocalModelSetupStage] = []

    override func tearDown() async throws {
        stages.forEach { $0.end() }
        stages = []
    }

    private func stage(_ state: State) async -> LocalModelSetupStage {
        let stage = LocalModelSetupStage()
        stages.append(stage)
        await stage.reach(state)
        return stage
    }

    private func button(
        _ title: String, _ stage: LocalModelSetupStage, by event: NSEvent? = nil
    ) throws -> InspectableView<ViewType.Button> {
        try LocalModelSetupSheet(setup: stage.setup) { event }.inspect().find(ViewType.Button.self) {
            try $0.labelView().text().string() == title && (try? $0.accessibilityHidden()) != true
        }
    }

    private func pressed(_ title: String, _ state: State) async throws -> LocalModelSetupStage {
        let stage = await stage(state)
        try button(title, stage).tap()
        return stage
    }

    private func verbs(_ stage: LocalModelSetupStage, _ verb: String) -> [[String]] { stage.cli.calls.filter { $0[4] == verb } }

    private func eventually(_ message: String, line: UInt = #line, _ condition: () -> Bool) async {
        let held = await settles(condition)
        XCTAssertTrue(held, message, line: line)
    }

    /// Every word and button of every screen is on it.
    func testTheSheetShowsAllOfItsScreen() async throws {
        for state in State.allCases {
            let stage = await stage(state)
            let screen = LocalModelSetupScreen(stage.setup)
            let sheet = try LocalModelSetupSheet(setup: stage.setup).inspect()
            var words = [screen.title].compactMap { $0 }
            for line in screen.lines {
                switch line {
                case .text(let text, _), .note(let text), .warning(let text), .success(let text), .waiting(let text, _): words.append(text)
                case .bar: XCTAssertNoThrow(try sheet.find(ViewType.ProgressView.self), state.rawValue)
                case .model(let card): words += [card.name] + card.details
                }
            }
            let shown = sheet.findAll(ViewType.Text.self).compactMap { try? $0.string() }
            for word in words { XCTAssertTrue(shown.contains(word), "\(state): \(word)") }
            for shownButton in [screen.leading].compactMap({ $0 }) + screen.buttons {
                XCTAssertEqual(try button(shownButton.title, stage).isDisabled(), !shownButton.isEnabled, "\(state): \(shownButton.title)")
            }
        }
    }

    func testStepOneButtons() async throws {
        let site = try await pressed("Open ollama.com", .notFound)
        XCTAssertEqual(site.ollama.siteCount, 1)
        let open = try await pressed("Open Ollama", .notRunning)
        await eventually("Ollama is opened") { open.ollama.openCount == 1 }
        let again = try await pressed("Try Again", .didNotStart)
        await eventually("Ollama is opened again") { again.ollama.openCount == 2 }
        let mac = try await pressed("Use This Mac", .otherComputer)
        await eventually("the default address is saved") { mac.cli.sets == [["--server="]] }
        for state in [State.otherProgram, .serverSlow, .serverInvalid, .settingsUnread] {
            let stage = try await pressed("Check Again", state)
            await eventually("\(state) is looked at again") { self.verbs(stage, "models").count == 2 }
        }
    }

    func testStepTwoButtons() async throws {
        let list = await stage(.choose)
        let sheet = try LocalModelSetupSheet(setup: list.setup).inspect()
        try sheet.find(text: "Qwen 4 35B").find(ViewType.Button.self, relation: .parent).tap()
        XCTAssertEqual(list.setup.chosen?.tag, LocalModelSetupStage.qwen)
        try button("Download 36 GB", list).tap()
        await eventually("the download starts") { list.puller.started == [LocalModelSetupStage.qwen] }

        let disk = try await pressed("Check Again", .littleDisk)
        await eventually("the disk is looked at again") { self.verbs(disk, "models").count == 2 }
        XCTAssertEqual(disk.puller.started, [])
        let installed = try await pressed("Use This Model", .installed)
        await eventually("no download, a test") { self.verbs(installed, "test").count == 1 }
        XCTAssertEqual(installed.puller.started, [])
        let update = try await pressed("Open ollama.com", .updateOllama)
        XCTAssertEqual(update.ollama.siteCount, 1)

        let cancelled = try await pressed("Cancel Download", .downloading)
        await eventually("the download ends") { self.verbs(cancelled, "pull").contains { $0.contains("--cancel") } }
        XCTAssertEqual(cancelled.puller.stops, 1)
        for (title, state) in [("Continue", State.stopped), ("Try Again", .offline), ("Try Again", .failed)] {
            let stage = try await pressed(title, state)
            await eventually("\(state) goes on") { stage.puller.started == [LocalModelSetupStage.muse] }
        }
        let repeated = try await pressed("Try Again", .cancelFailed)
        await eventually("the cancel is repeated") { self.verbs(repeated, "pull").count == 2 }
        for state in [State.updateOllama, .stopped, .offline, .failed, .timedOut, .contextTooSmall, .testFailed] {
            let stage = try await pressed("Choose Another Model", state)
            await eventually("\(state) goes to the list") { stage.setup.step == .choose }
        }
    }

    func testStepThreeButtons() async throws {
        for state in [State.timedOut, .onBattery, .contextTooSmall, .busy, .testFailed] {
            let stage = try await pressed("Try Again", state)
            await eventually("\(state) is tested again") { self.verbs(stage, "test").count == 2 }
        }
        let save = try await pressed("Try Again", .saveFailed)
        await eventually("saved again") { save.cli.sets.count == 2 }
        XCTAssertEqual(verbs(save, "test").count, 1, "without a new test")
        let done = try await pressed("Done", .ready)
        XCTAssertFalse(done.setup.isOpen)
        XCTAssertNil(done.setup.step)
    }

    /// Cancel closes every screen that has it and leaves nothing in Settings.
    func testCancel() async throws {
        for state in State.allCases {
            let stage = await stage(state)
            guard LocalModelSetupScreen(stage.setup).buttons.contains(where: { $0.action == .cancel && $0.isEnabled }) else { continue }
            try button("Cancel", stage).tap()
            XCTAssertFalse(stage.setup.isOpen, state.rawValue)
            XCTAssertNil(stage.setup.row, state.rawValue)
        }
    }

    /// Real key presses: what leaves the window never cancels a download.
    func testEscapeAndCloseLeaveADownload() async throws {
        for state in [State.downloading, .sizeUnknown] {
            let closed = try await pressed("Close", state)
            let escaped = await stage(state)
            try press("\u{1b}", keyCode: 53, on: escaped)
            for stage in [closed, escaped] {
                await eventually("the window closes") { !stage.setup.isOpen }
                XCTAssertEqual(stage.puller.stops, 0)
                XCTAssertEqual(verbs(stage, "pull"), [])
                XCTAssertEqual(stage.setup.step, .downloading)
            }
        }
        let failed = try await pressed("Close", .cancelFailed)
        XCTAssertFalse(failed.setup.isOpen)
        XCTAssertEqual(failed.setup.row, .cancelFailed)
    }

    /// What Settings says after Escape on each screen, and Show brings the
    /// same screen back.
    func testEscapeClosesEveryScreenAndKeepsItsRow() async throws {
        let rows: [State: LocalModelSetup.Row] = [
            .downloading: .downloading(percent: 43), .sizeUnknown: .downloading(percent: 0), .lastMinute: .downloading(percent: 99),
            .cancelling: .downloading(percent: 43), .stopped: .stopped, .offline: .stopped, .failed: .failed, .failedOwnWords: .failed,
            .longMessage: .failed, .scrollingMessage: .failed, .cancelFailed: .cancelFailed,
            .timedOut: .testFailed, .onBattery: .testFailed, .busy: .testFailed, .lockFile: .testFailed,
            .contextTooSmall: .testFailed, .testFailed: .testFailed, .saving: .testing, .saveFailed: .saveFailed,
            .saveFailedNoReason: .saveFailed, .serverNotSaved: .saveFailed
        ]
        for state in State.allCases {
            let stage = await stage(state)
            let step = stage.setup.step
            let chosen = stage.setup.chosen
            try press("\u{1b}", keyCode: 53, on: stage)
            await eventually("Escape closes \(state)") { !stage.setup.isOpen }
            XCTAssertEqual(stage.setup.row, rows[state], state.rawValue)
            guard rows[state] != nil else { continue }
            stage.setup.open()
            XCTAssertEqual(stage.setup.step, step, state.rawValue)
            XCTAssertEqual(stage.setup.chosen, chosen, state.rawValue)
        }
    }

    /// Escape right after a step changed is no second click.
    func testEscapeWorksAtOnceAfterAChange() async throws {
        let stage = await stage(.busy)
        stage.cli.hold("test")
        try button("Try Again", stage).tap()
        XCTAssertEqual(stage.setup.step, .testing)
        try press("\u{1b}", keyCode: 53, on: stage)
        await eventually("the test ends") { !stage.setup.isOpen }
        XCTAssertNil(stage.setup.step)
    }

    // MARK: The double click

    private func click(_ count: Int) throws -> NSEvent {
        try XCTUnwrap(NSEvent.mouseEvent(with: .leftMouseUp, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: 0,
                                         context: nil, eventNumber: 0, clickCount: count, pressure: 0))
    }

    /// Its second click lands on the next screen, where Cancel may be now.
    func testTheSecondClickOfADoubleClickIsIgnored() async throws {
        for state in [State.onBattery, .busy, .timedOut] {
            let stage = await stage(state)
            stage.cli.hold("test")
            try button("Try Again", stage, by: click(1)).tap()
            try button("Cancel", stage, by: click(2)).tap()
            XCTAssertEqual(stage.setup.step, .testing, state.rawValue)
            XCTAssertTrue(stage.setup.isOpen, state.rawValue)
        }
    }

    /// Also where the screen stays the same, and on the cards.
    func testADoubleClickIsOnePressOnTheSameScreen() async throws {
        let site = await stage(.notFound)
        for count in 1...3 { try button("Open ollama.com", site, by: click(count)).tap() }
        XCTAssertEqual(site.ollama.siteCount, 1)

        let list = await stage(.choose)
        let second = try click(2)
        let sheet = try LocalModelSetupSheet(setup: list.setup) { second }.inspect()
        try sheet.find(text: "Qwen 4 35B").find(ViewType.Button.self, relation: .parent).tap()
        XCTAssertEqual(list.setup.chosen?.tag, LocalModelSetupStage.muse)
    }

    /// Whatever else presses right after the step changed means it.
    func testADeliberatePressRightAfterAChangeCounts() async throws {
        let returnKey = try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: 0, context: nil,
            characters: "\r", charactersIgnoringModifiers: "\r", isARepeat: false, keyCode: 36
        ))
        for (name, event) in [("a single click", try click(1)), ("Return", returnKey), ("VoiceOver", nil)] {
            let stage = await stage(.busy)
            stage.cli.hold("test")
            try button("Try Again", stage, by: event).tap()
            XCTAssertEqual(stage.setup.step, .testing, name)
            try button("Cancel", stage, by: event).tap()
            XCTAssertFalse(stage.setup.isOpen, name)
        }
    }

    // MARK: What is drawn

    func testTheStepAndTheCardsAreMarked() async throws {
        let stage = await stage(.installed)
        let sheet = try LocalModelSetupSheet(setup: stage.setup).inspect()
        XCTAssertNoThrow(try sheet.find(text: "Step 2 of 3"))
        XCTAssertNoThrow(try sheet.find(text: "Recommended"))
        XCTAssertNoThrow(try sheet.find(text: "Installed"))
        for (name, symbol) in [("Muse Glimmer 1.5", "largecircle.fill.circle"), ("Qwen 4 35B", "circle")] {
            let card = try sheet.find(text: name).find(ViewType.Button.self, relation: .parent)
            XCTAssertEqual(try card.find(ViewType.Image.self).actualImage().name(), symbol)
            XCTAssertEqual(try card.accessibilityTraits().contains(.isSelected), name == "Muse Glimmer 1.5", name)
        }
        let end = await self.stage(.forbidden)
        XCTAssertThrowsError(try LocalModelSetupSheet(setup: end.setup).inspect().find(ViewType.Text.self) {
            try $0.string().hasPrefix("Step")
        })
    }

    func testTheBoldPartOfAText() async throws {
        for (state, bold) in [(State.otherComputer, "http://192.0.2.10:11434"), (.ready, LocalOnlyCopy.mainSwitch)] {
            let sheet = try LocalModelSetupSheet(setup: await stage(state).setup).inspect()
            let text = try sheet.find(ViewType.Text.self) { try $0.string().contains(bold) }.attributedString()
            let parts = text.runs.filter { $0.inlinePresentationIntent == .stronglyEmphasized }.map { String(text[$0.range].characters) }
            XCTAssertEqual(parts, [bold], state.rawValue)
        }
    }

    /// Just over the limit it scrolls, in no more room than it needs.
    func testAScrollingMessageLeavesNoEmptySpace() async throws {
        let long = NSHostingView(rootView: LocalModelSetupSheet(setup: await stage(.longMessage).setup)).fittingSize.height
        let setup = await stage(.scrollingMessage).setup
        XCTAssertNoThrow(try LocalModelSetupSheet(setup: setup).inspect().find(ViewType.ScrollView.self))
        XCTAssertLessThan(NSHostingView(rootView: LocalModelSetupSheet(setup: setup)).fittingSize.height, long - 15)
    }

    func testALongMessageIsThereWhole() async throws {
        let stage = await stage(.longMessage)
        let sheet = try LocalModelSetupSheet(setup: stage.setup).inspect()
        let message = try sheet.find(ViewType.Text.self) { try $0.string().hasPrefix("Ollama's message:") }
        XCTAssertTrue(try message.string().hasSuffix("max retries exceeded, "))
        XCTAssertNil(try? message.lineLimit(), "nothing is cut")
        XCTAssertNoThrow(try message.find(ViewType.ScrollView.self, relation: .parent))
        XCTAssertLessThan(NSHostingView(rootView: LocalModelSetupSheet(setup: stage.setup)).fittingSize.height, 400)
        let short = await self.stage(.failed)
        XCTAssertThrowsError(try LocalModelSetupSheet(setup: short.setup).inspect().find(ViewType.ScrollView.self))
    }

    /// While the window goes away it keeps its last screen, not the spinner.
    func testTheLastScreenStaysWhileTheWindowCloses() async throws {
        let stage = await stage(.choose)
        let host = NSHostingView(rootView: LocalModelSetupSheet(setup: stage.setup))
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 470, height: 400), styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        let height = host.fittingSize.height
        XCTAssertGreaterThan(height, 200)
        stage.setup.cancel()
        XCTAssertNil(stage.setup.step)
        for _ in 0..<20 {
            await Task.yield()
            host.layoutSubtreeIfNeeded()
        }
        XCTAssertEqual(host.fittingSize.height, height)
    }

    func testReturnPressesTheProminentButton() async throws {
        let stage = await stage(.choose)
        try press("\r", keyCode: 36, on: stage)
        await eventually("the download starts") { stage.puller.started == [LocalModelSetupStage.muse] }
    }

    private func press(_ key: String, keyCode: UInt16, on stage: LocalModelSetupStage) throws {
        let host = NSHostingView(rootView: LocalModelSetupSheet(setup: stage.setup))
        host.frame = NSRect(origin: .zero, size: host.fittingSize)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        let event = try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: window.windowNumber, context: nil,
            characters: key, charactersIgnoringModifiers: key, isARepeat: false, keyCode: keyCode
        ))
        XCTAssertTrue(window.performKeyEquivalent(with: event), "nothing takes the key")
    }

    func testAModelThatDoesNotFitCannotBePressed() async throws {
        for (state, isOff) in [(State.choose, false), (.oneFits, true)] {
            let sheet = try LocalModelSetupSheet(setup: await stage(state).setup).inspect()
            let name = try sheet.find(text: "Qwen 4 35B")
            XCTAssertEqual(try name.find(ViewType.Button.self, relation: .parent).isDisabled(), isOff, state.rawValue)
        }
    }

    func testVoiceOverHearsTheFirstSpinner() async throws {
        let first = await stage(.first)
        let spinner = try LocalModelSetupSheet(setup: first.setup).inspect().find(ViewType.ProgressView.self)
        XCTAssertEqual(try spinner.accessibilityLabel().string(), LocalOnlyCopy.checking)
    }
}
