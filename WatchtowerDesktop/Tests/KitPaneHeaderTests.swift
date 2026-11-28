import AppKit
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop

/// The pane chrome the Workbench and the Inbox share (`KitPaneHeader`,
/// `KitPaneStrip`, `KitStripToggle`): the toggle follows its binding, and a
/// narrow header truncates the title before any control.
@MainActor
final class KitPaneHeaderTests: XCTestCase {
    private static func title(_ toggle: InspectableView<ViewType.Toggle>) throws -> String {
        try toggle.labelView().label().title().text().string()
    }

    func testStripToggleReflectsBinding() throws {
        var isOn = false
        let binding = Binding(get: { isOn }, set: { isOn = $0 })
        let sut = KitStripToggle("Report", isOn: binding, help: "Show the report")
        let toggle = try sut.inspect().find(ViewType.Toggle.self)
        XCTAssertEqual(try Self.title(toggle), "Report")
        XCTAssertEqual(try toggle.help().string(), "Show the report")
        XCTAssertFalse(try toggle.isOn())
        try toggle.tap()
        XCTAssertTrue(isOn)
        XCTAssertTrue(try KitStripToggle("Report", isOn: binding, help: "").inspect().find(ViewType.Toggle.self).isOn())
        try KitStripToggle("Report", isOn: binding, help: "").inspect().find(ViewType.Toggle.self).tap()
        XCTAssertFalse(isOn)
    }

    /// A toggle with an image draws it before the title; one without draws
    /// the title alone (no icon copy, so no gap before it).
    func testStripToggleDrawsItsImageOnlyWhenGiven() throws {
        let withImage = try KitStripToggle("Board", systemImage: "rectangle.split.3x1", isOn: .constant(true), help: "")
            .inspect().find(ViewType.Toggle.self)
        XCTAssertNoThrow(try withImage.find(ViewType.Image.self))
        let plain = try KitStripToggle("Board", isOn: .constant(true), help: "")
            .inspect().find(ViewType.Toggle.self)
        XCTAssertThrowsError(try plain.find(ViewType.Image.self))
    }

    /// In a wide pane the title takes its whole width before the controls
    /// spread (the center slot's flexible frame never halves it); at 400 pt
    /// it truncates while the tabs and the trailing icon keep their size.
    func testHeaderTruncatesTitleBeforeControls() throws {
        let ideal = NSHostingView(rootView: Self.title).fittingSize.width
        let wide = try measure(width: 1_100)
        let narrow = try measure(width: 400)
        XCTAssertEqual(try XCTUnwrap(wide["title"]), ideal, accuracy: 1, "the name takes what it needs first")
        XCTAssertEqual(narrow["tabs"], wide["tabs"], "a tab never truncates")
        XCTAssertEqual(narrow["icon"], wide["icon"], "the trailing icon keeps its size")
        let narrowTitle = try XCTUnwrap(narrow["title"])
        XCTAssertLessThan(narrowTitle, ideal - 1, "the title gives way first")
        XCTAssertGreaterThan(narrowTitle, 0)
    }

    /// About 650 pt of headline: more than half of the wide pane.
    private static var title: some View {
        Text(String(repeating: "A long workbench name ", count: 4)).font(.headline).lineLimit(1)
    }

    // MARK: - Layout probe

    private final class Widths {
        var values: [String: CGFloat] = [:]
    }

    private struct WidthKey: PreferenceKey {
        static let defaultValue: [String: CGFloat] = [:]
        static func reduce(value: inout [String: CGFloat], nextValue: () -> [String: CGFloat]) {
            value.merge(nextValue()) { $1 }
        }
    }

    /// The width each named piece of a sample header gets at `width`.
    private func measure(width: CGFloat) throws -> [String: CGFloat] {
        let widths = Widths()
        func named(_ name: String) -> some View {
            GeometryReader { proxy in
                Color.clear.preference(key: WidthKey.self, value: [name: proxy.size.width])
            }
        }
        let header = KitPaneHeader {
            Self.title.background(named("title"))
        } center: {
            HStack(spacing: Spacing.tight) {
                KitStripToggle("Session", systemImage: "terminal", isOn: .constant(true), help: "")
                KitStripToggle("Board", systemImage: "rectangle.split.3x1", isOn: .constant(false), help: "")
            }
            .segmentCapsule()
            .fixedSize()
            .layoutPriority(1)
            .background(named("tabs"))
        } trailing: {
            Button {} label: { Image(systemName: "ellipsis") }
                .buttonStyle(.kitIcon(isOn: false))
                .fixedSize()
                .background(named("icon"))
        }
        .onPreferenceChange(WidthKey.self) { widths.values = $0 }
        .frame(width: width)

        let host = NSHostingView(rootView: header)
        host.frame = NSRect(x: 0, y: 0, width: width, height: 44)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        // Preferences arrive on a later run-loop turn; turns, not time.
        for _ in 0 ..< 1_000 where widths.values.count < 3 {
            RunLoop.main.run(mode: .default, before: .distantPast)
            host.layoutSubtreeIfNeeded()
        }
        XCTAssertEqual(widths.values.count, 3, "every piece reported its width")
        return widths.values
    }
}
