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

    private func button(_ title: String, _ stage: LocalModelSetupStage) throws -> InspectableView<ViewType.Button> {
        try LocalModelSetupSheet(setup: stage.setup).inspect().find(ViewType.Button.self) {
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
            guard LocalModelSetupScreen(stage.setup).buttons.contains(where: { $0.action == .cancel }) else { continue }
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

    func testEscapeClosesEveryScreen() async throws {
        for state in State.allCases {
            let stage = await stage(state)
            try press("\u{1b}", keyCode: 53, on: stage)
            await eventually("Escape closes \(state)") { !stage.setup.isOpen }
        }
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
        for (state, isOff) in [(State.choose, false), (.choose48, true)] {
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
