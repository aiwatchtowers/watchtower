import AppKit
import SwiftUI
import ViewInspector
import XCTest
@testable import DesignKit
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// A pulsing symbol is animated by the render server (a Core Animation on its
/// own layer), not by SwiftUI's `symbolEffect`, which lays the window out on
/// the main thread on every frame for as long as it runs.
@MainActor
final class PulsingSymbolTests: XCTestCase {
    private var windows: [NSWindow] = []

    override func tearDown() async throws {
        for window in windows { window.contentView = nil }
        windows = []
    }

    private func host(_ view: some View, reduceMotion: Bool = false) -> NSHostingView<AnyView> {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 80), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        let host = NSHostingView(rootView: AnyView(view.environment(\.pulseReduceMotion, reduceMotion)))
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        windows.append(window)
        return host
    }

    private func symbols(in view: NSView) -> [PulsingSymbolView] {
        ((view as? PulsingSymbolView).map { [$0] } ?? []) + view.subviews.flatMap { symbols(in: $0) }
    }

    private func pulse(of view: PulsingSymbolView) -> CABasicAnimation? {
        view.layer?.animation(forKey: PulsingSymbolView.animationKey) as? CABasicAnimation
    }

    private func symbol(_ name: String = "circle.fill", active: Bool) -> PulsingSymbol {
        PulsingSymbol(name, font: .system(size: IconSize.stateDot), color: .blue, isActive: active)
    }

    func testAnActiveSymbolPulsesOnItsLayer() throws {
        let view = try XCTUnwrap(symbols(in: host(symbol(active: true))).first)
        let animation = try XCTUnwrap(pulse(of: view))
        XCTAssertEqual(animation.keyPath, "opacity")
        XCTAssertEqual(animation.repeatCount, .infinity)
        XCTAssertTrue(animation.autoreverses)
        XCTAssertFalse(animation.isRemovedOnCompletion, "hiding the app must not end the pulse")
        XCTAssertEqual(view.rootView.systemName, "circle.fill")
    }

    func testAStillSymbolHasNoLayerAnimation() {
        XCTAssertEqual(symbols(in: host(symbol(active: false))).count, 0)
    }

    func testTurningItOffAndOnFollowsTheState() {
        let host = host(symbol(active: true))
        XCTAssertEqual(symbols(in: host).count, 1)
        host.rootView = AnyView(symbol(active: false))
        host.layoutSubtreeIfNeeded()
        XCTAssertEqual(symbols(in: host).count, 0)
        host.rootView = AnyView(symbol(active: true).environment(\.pulseReduceMotion, false))
        host.layoutSubtreeIfNeeded()
        XCTAssertNotNil(symbols(in: host).first.flatMap(pulse))
    }

    /// The still symbol showing under the fade would hide the pulse.
    func testTheStillSymbolIsHiddenUnderThePulse() throws {
        func opacity(_ active: Bool) throws -> Double {
            let view = symbol(active: active).environment(\.pulseReduceMotion, false)
            return try view.inspect().find(PulsingSymbolImage.self).opacity()
        }
        XCTAssertEqual(try opacity(true), 0)
        XCTAssertEqual(try opacity(false), 1)
    }

    /// The preview is a picture: a pulsing dot would be missing from it.
    func testADraggedSessionRowShowsTheDotStill() {
        let preview = SessionRowDragPreview(size: nil) { self.symbol(active: true) }
        XCTAssertEqual(symbols(in: host(preview)).count, 0)
    }

    func testReduceMotionKeepsItStill() {
        XCTAssertEqual(symbols(in: host(symbol(active: true), reduceMotion: true)).count, 0)
    }

    /// The live line's symbol changes with the agent's tool while it pulses.
    func testAnotherSymbolReplacesTheOldOneAndKeepsPulsing() throws {
        let host = host(symbol("circle.fill", active: true))
        host.rootView = AnyView(symbol("hammer", active: true).environment(\.pulseReduceMotion, false))
        host.layoutSubtreeIfNeeded()
        let view = try XCTUnwrap(symbols(in: host).first)
        XCTAssertEqual(view.rootView.systemName, "hammer")
        XCTAssertNotNil(pulse(of: view))
    }

    /// A tab switch takes the view out of its window and back; Core Animation
    /// may drop the layer's animations meanwhile.
    func testItPulsesAgainAfterLeavingTheWindow() throws {
        let host = host(symbol(active: true))
        let view = try XCTUnwrap(symbols(in: host).first)
        let window = try XCTUnwrap(host.window)
        window.contentView = nil
        view.layer?.removeAllAnimations()
        window.contentView = host
        XCTAssertNotNil(pulse(of: view))
    }

    /// The dot sits in a row whose whole surface opens the session.
    func testItLetsClicksThrough() throws {
        let view = try XCTUnwrap(symbols(in: host(symbol(active: true))).first)
        XCTAssertNil(view.hitTest(NSPoint(x: view.frame.midX, y: view.frame.midY)))
    }

    func testPulsingAndStillTakeTheSameSpace() {
        for font in [Font.system(size: IconSize.stateDot), .caption] {
            let still = NSHostingView(rootView: PulsingSymbol("circle.fill", font: font, color: .blue, isActive: false))
            let pulsing = NSHostingView(rootView: PulsingSymbol("circle.fill", font: font, color: .blue, isActive: true)
                .environment(\.pulseReduceMotion, false))
            XCTAssertEqual(pulsing.fittingSize, still.fittingSize)
        }
    }

    // MARK: - The places that pulse

    func testTheSessionDotPulsesForBackgroundAgentsOnly() {
        XCTAssertEqual(symbols(in: host(SessionLiveDot(state: .live(.background, backgroundAgents: 2)))).count, 1)
        XCTAssertEqual(symbols(in: host(SessionLiveDot(state: .live(.working)))).count, 0)
    }

    func testTheAnsweringChatDotPulses() {
        XCTAssertEqual(symbols(in: host(ChatSidebarStateDot(state: .answering))).count, 1)
        XCTAssertEqual(symbols(in: host(ChatSidebarStateDot(state: .unread))).count, 0)
    }

    func testTheWorkchatActivityLinePulses() {
        let line = WorkchatActivityPresenter.Line(symbol: "hammer", text: "Bash", since: nil)
        XCTAssertEqual(symbols(in: host(WorkchatActivityLine(line: line))).count, 1)
        XCTAssertEqual(symbols(in: host(WorkchatActivityLine(line: nil))).count, 0)
    }

    func testTheLiveLinePulsesWhileAToolRuns() {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let busy = LiveWorkSnapshot(observedAt: now, current: SessionLiveAction(tool: "Bash", summary: "go test", startedAt: now - 2))
        func line(working: Bool) -> LiveWorkLine {
            LiveWorkLine(snapshot: busy, error: nil, loaded: true, working: working, stateAt: nil,
                         paneKey: "session-1", memory: WorkchatPaneMemory(), onRetry: {}, onOpenAgent: { _ in },
                         referenceDate: now)
        }
        XCTAssertEqual(symbols(in: host(line(working: true))).count, 1)
        XCTAssertEqual(symbols(in: host(line(working: false))).count, 0)
    }
}
