import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import XCTest

/// How the lines and rows of "Show changes" are laid out.
@MainActor
final class ArtifactDiffViewTests: XCTestCase {
    private let view = ArtifactDiffView(changes: nil)

    func testABlankLineIsAsHighAsAnyOther() {
        func height(_ text: String) -> CGFloat {
            NSHostingView(rootView: view.line(ArtifactDiff.Line(kind: .added, text: text)).frame(width: 400)).fittingSize.height
        }
        XCTAssertGreaterThan(height("Text"), 10)
        XCTAssertEqual(height(""), height("Text"))
    }

    /// The tint goes to the edge of the panel; a table wider than the panel keeps the width of its columns.
    func testARowIsTintedToTheEdge() throws {
        let item = ArtifactDiff.Row(kind: .added, cells: [.init(text: "May"), .init(text: "10")])
        func tint(widths: [Int], room: CGFloat) throws -> (width: CGFloat, isTinted: Bool) {
            let row = view.tableRow(item, widths: widths, room: room)
            let width = NSHostingView(rootView: row).fittingSize.width
            let image = try XCTUnwrap(ImageRenderer(content: row.frame(width: max(width, room), alignment: .leading)).cgImage)
            let edge = try XCTUnwrap(NSBitmapImageRep(cgImage: image).colorAt(x: image.width - 2, y: image.height / 2))
            return (width, edge.alphaComponent > 0)
        }
        let narrow = try tint(widths: [5, 5], room: 400)
        XCTAssertEqual(narrow.width, 400)
        XCTAssertTrue(narrow.isTinted)
        let wide = try tint(widths: [40, 40], room: 400)
        XCTAssertGreaterThan(wide.width, 500)
        XCTAssertTrue(wide.isTinted)
    }
}
