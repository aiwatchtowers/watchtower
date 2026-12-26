@testable import WatchtowerDesktop
import XCTest

/// Where the one mic stands, on plain rects: screen coordinates, y upwards.
@MainActor
final class DictationMicPlacementTests: XCTestCase {
    private let window = CGRect(x: 0, y: 0, width: 800, height: 600)

    func testInsideTheLowerRightCorner() {
        XCTAssertEqual(
            place(field(CGRect(x: 100, y: 100, width: 300, height: 80))),
            .init(frame: CGRect(x: 368, y: 106, width: 26, height: 26), isOutside: false)
        )
    }

    func testAOneLineFieldGetsASmallerCentredMic() throws {
        let anchor = CGRect(x: 100, y: 100, width: 300, height: 22)
        let mic = try XCTUnwrap(place(field(anchor)))
        XCTAssertFalse(mic.isOutside)
        XCTAssertEqual(mic.frame.size, CGSize(width: 18, height: 18))
        XCTAssertEqual(mic.frame.midY, anchor.midY)
        XCTAssertEqual(mic.frame.maxX, 394)
    }

    /// The mic is never under 16 pt, so a lower field cannot hold it.
    func testAFieldLowerThanTheSmallestMicPutsItOutside() throws {
        XCTAssertFalse(try XCTUnwrap(place(field(CGRect(x: 100, y: 100, width: 300, height: 16)))).isOutside)
        let low = try XCTUnwrap(place(field(CGRect(x: 100, y: 100, width: 300, height: 15))))
        XCTAssertTrue(low.isOutside)
        XCTAssertEqual(low.frame, CGRect(x: 404, y: 100, width: 16, height: 16))
    }

    func testASearchFieldKeepsItsClearButtonFree() throws {
        var search = field(CGRect(x: 100, y: 100, width: 300, height: 22))
        let clearButton = CGRect(x: 376, y: 100, width: 22, height: 22)
        search.clearButton = clearButton
        let mic = try XCTUnwrap(place(search))
        XCTAssertFalse(mic.isOutside)
        XCTAssertEqual(mic.frame.maxX, clearButton.minX - 2)
    }

    func testANarrowFieldPutsItOutside() throws {
        XCTAssertTrue(try XCTUnwrap(place(field(CGRect(x: 100, y: 100, width: 79, height: 22)))).isOutside)
        XCTAssertFalse(try XCTUnwrap(place(field(CGRect(x: 100, y: 100, width: 80, height: 22)))).isOutside)
    }

    func testTextAtTheMicMovesItOutside() throws {
        var full = field(CGRect(x: 100, y: 100, width: 300, height: 80))
        full.text = [CGRect(x: 105, y: 160, width: 290, height: 14), CGRect(x: 105, y: 110, width: 270, height: 14)]
        let mic = try XCTUnwrap(place(full))
        XCTAssertTrue(mic.isOutside)
        XCTAssertEqual(mic.frame.minX, 404, "4 pt right of the field")
        XCTAssertFalse(full.text.contains { $0.intersects(mic.frame) })
    }

    /// Text on the lines above the mic does not reach it.
    func testTextAboveTheMicLeavesItInside() throws {
        var half = field(CGRect(x: 100, y: 100, width: 300, height: 80))
        half.text = [CGRect(x: 105, y: 160, width: 290, height: 14)]
        XCTAssertFalse(try XCTUnwrap(place(half)).isOutside)
    }

    func testItReturnsOnlyWhenClearByOneMicWidth() throws {
        func isOutside(gap: CGFloat, wasOutside: Bool) throws -> Bool {
            var typed = field(CGRect(x: 100, y: 100, width: 300, height: 80))
            typed.text = [CGRect(x: 105, y: 110, width: 368 - gap - 105, height: 14)]
            return try XCTUnwrap(DictationMicPlacement.place(typed, wasOutside: wasOutside)).isOutside
        }
        XCTAssertTrue(try isOutside(gap: 10, wasOutside: true))
        XCTAssertFalse(try isOutside(gap: 27, wasOutside: true))
        XCTAssertFalse(try isOutside(gap: 10, wasOutside: false), "inside it stays until the text touches it")
    }

    func testNoRoomOnTheRightGoesAbove() {
        var narrow = field(CGRect(x: 740, y: 100, width: 50, height: 22))
        XCTAssertEqual(place(narrow), .init(frame: CGRect(x: 772, y: 126, width: 18, height: 18), isOutside: true))
        narrow.window = CGRect(x: 0, y: 0, width: 800, height: 130)
        XCTAssertEqual(
            place(narrow), .init(frame: CGRect(x: 772, y: 78, width: 18, height: 18), isOutside: true),
            "no room above either: below"
        )
    }

    func testNoRoomAnywhereHidesTheMic() {
        var full = field(window)
        full.text = [CGRect(x: 0, y: 0, width: 800, height: 600)]
        XCTAssertNil(place(full))
    }

    func testReservedRoomIsUsedAndTextNeverMovesIt() {
        var editor = field(CGRect(x: 100, y: 100, width: 300, height: 80))
        editor.room = 32
        editor.text = [CGRect(x: 100, y: 100, width: 300, height: 80)]
        let inRoom = DictationMicPlacement.Result(frame: CGRect(x: 400, y: 106, width: 26, height: 26), isOutside: false)
        XCTAssertEqual(place(editor), inRoom)
        XCTAssertEqual(DictationMicPlacement.place(editor, wasOutside: true), inRoom)
        editor.window.size.width = 420
        XCTAssertNil(place(editor), "the room is out of the window")
    }

    func testAHalfScrolledFieldKeepsItInTheVisiblePart() throws {
        var long = field(CGRect(x: 100, y: 100, width: 300, height: 300))
        long.visible = CGRect(x: 100, y: 300, width: 300, height: 100)
        let mic = try XCTUnwrap(place(long))
        XCTAssertFalse(mic.isOutside)
        XCTAssertTrue(long.visible.contains(mic.frame))
        XCTAssertEqual(mic.frame, CGRect(x: 368, y: 306, width: 26, height: 26))
    }

    /// Under 16 pt of the editor in sight, the mic would stand over what is below it.
    func testReservedRoomHidesTheMicWhenTooLittleOfTheFieldShows() {
        var editor = field(CGRect(x: 100, y: 100, width: 300, height: 80))
        editor.room = 32
        editor.visible = CGRect(x: 100, y: 164, width: 300, height: 16)
        XCTAssertEqual(place(editor), .init(frame: CGRect(x: 410, y: 164, width: 16, height: 16), isOutside: false))
        editor.visible = CGRect(x: 100, y: 172, width: 300, height: 8)
        XCTAssertNil(place(editor))
    }

    /// The window hangs over the display's right edge, at x 500.
    func testAWindowPartlyOffTheDisplayKeepsTheMicOnIt() throws {
        let display = CGRect(x: 0, y: 0, width: 500, height: 600)
        var cut = field(CGRect(x: 300, y: 100, width: 300, height: 80))
        cut.displays = [display]
        XCTAssertEqual(place(cut), .init(frame: CGRect(x: 468, y: 106, width: 26, height: 26), isOutside: false))
        cut.text = [CGRect(x: 305, y: 110, width: 290, height: 14)]
        XCTAssertEqual(place(cut), .init(frame: CGRect(x: 474, y: 184, width: 26, height: 26), isOutside: true), "above")
        cut.room = 32
        XCTAssertNil(place(cut), "its room is off the display")
        cut.anchor.origin.x = 510
        cut.visible = cut.anchor
        XCTAssertNil(place(cut), "the field is off the display")
    }

    func testAWindowAcrossTwoDisplaysPutsTheMicWhereMostOfTheFieldIs() {
        var across = field(CGRect(x: 300, y: 100, width: 300, height: 80))
        across.displays = [CGRect(x: 0, y: 0, width: 400, height: 600), CGRect(x: 400, y: 0, width: 400, height: 600)]
        XCTAssertEqual(place(across), .init(frame: CGRect(x: 568, y: 106, width: 26, height: 26), isOutside: false))
        across.displays = [CGRect(x: 0, y: 0, width: 590, height: 600), CGRect(x: 590, y: 0, width: 400, height: 600)]
        XCTAssertEqual(
            place(across), .init(frame: CGRect(x: 558, y: 106, width: 26, height: 26), isOutside: false),
            "whole on one display, not across the edge"
        )
    }

    /// The field ends 6 pt before the display does; its room is on the next one.
    func testReservedRoomOnTheNextDisplayIsUsed() {
        var across = field(CGRect(x: 100, y: 100, width: 294, height: 80))
        across.room = 32
        across.displays = [CGRect(x: 0, y: 0, width: 394, height: 600), CGRect(x: 394, y: 0, width: 406, height: 600)]
        XCTAssertEqual(place(across), .init(frame: CGRect(x: 394, y: 106, width: 26, height: 26), isOutside: false))
        across.displays = [CGRect(x: 0, y: 0, width: 400, height: 600), CGRect(x: 400, y: 0, width: 400, height: 600)]
        XCTAssertNil(place(across), "the display's edge would cut it")
    }

    func testScrollersKeepTheCorner() {
        var scrolled = field(CGRect(x: 100, y: 100, width: 300, height: 80))
        scrolled.content = CGRect(x: 100, y: 115, width: 285, height: 65)
        XCTAssertEqual(place(scrolled), .init(frame: CGRect(x: 353, y: 121, width: 26, height: 26), isOutside: false))
    }

    /// With separate Spaces a window across two displays is drawn on the one
    /// that holds most of it; else on both.
    func testOnlyTheDisplaysThatDrawTheWindowCount() {
        let left = DictationMicDisplays.Display(
            frame: CGRect(x: 0, y: 0, width: 400, height: 600), usable: CGRect(x: 0, y: 50, width: 400, height: 520)
        )
        let right = DictationMicDisplays.Display(
            frame: CGRect(x: 400, y: 0, width: 400, height: 600), usable: CGRect(x: 400, y: 0, width: 400, height: 570)
        )
        var displays = DictationMicDisplays(all: [left, right], haveSeparateSpaces: true)
        let window = CGRect(x: 300, y: 100, width: 300, height: 200)
        XCTAssertEqual(displays.rects(for: window, isFullScreen: false), [right.usable])
        XCTAssertEqual(displays.rects(for: window.offsetBy(dx: -100, dy: 0), isFullScreen: true), [left.frame])
        displays.haveSeparateSpaces = false
        XCTAssertEqual(displays.rects(for: window, isFullScreen: false), [left.usable, right.usable])
        displays.all = []
        XCTAssertEqual(displays.rects(for: window, isFullScreen: false), [])
    }

    func testAScrolledOutFieldHidesIt() {
        var gone = field(CGRect(x: 100, y: 100, width: 300, height: 80))
        for visible in [CGRect.zero, .null, CGRect(x: 100, y: 300, width: 300, height: 100)] {
            gone.visible = visible
            XCTAssertNil(place(gone))
        }
    }

    private func field(_ anchor: CGRect) -> DictationMicPlacement.Field {
        .init(anchor: anchor, content: anchor, visible: anchor, window: window, displays: [window], room: 0, clearButton: nil, text: [])
    }

    private func place(_ field: DictationMicPlacement.Field) -> DictationMicPlacement.Result? {
        DictationMicPlacement.place(field, wasOutside: false)
    }
}
