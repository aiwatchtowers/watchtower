import SwiftUI
import WatchtowerDesign
import XCTest
@testable import ChatUI

/// Where the lifted bubble and its menu stand, as a pure function of the free area.
final class ChatMenuPlacementTests: XCTestCase {
    private let area = CGRect(x: 0, y: 0, width: 390, height: 700)
    private let menu = CGSize(width: 200, height: 180)
    private let gap = Spacing.compact
    /// The menu never touches the end of the area.
    private let edge = Spacing.regular

    private func place(_ bubble: CGRect, in area: CGRect? = nil, trailing: Bool = false) -> (bubble: CGRect, menu: CGRect) {
        let area = area ?? self.area
        let placed = ChatMenuPlacement.place(bubble: bubble, menu: menu, area: area, trailing: trailing)
        XCTAssertTrue(area.contains(placed.bubble), "\(placed.bubble)")
        XCTAssertTrue(area.contains(placed.menu), "\(placed.menu)")
        XCTAssertEqual(placed.menu.size, menu, "the menu is always whole")
        XCTAssertEqual(placed.menu.minY, placed.bubble.maxY + gap)
        XCTAssertGreaterThanOrEqual(area.maxY - placed.menu.maxY, edge)
        return placed
    }

    func testPlacementShort() {
        let bubble = CGRect(x: 16, y: 200, width: 240, height: 60)
        let placed = place(bubble)
        XCTAssertEqual(placed.bubble, bubble)
        XCTAssertEqual(placed.menu.origin, CGPoint(x: 16, y: 260 + gap))
    }

    func testPlacementNearBottom() {
        let placed = place(CGRect(x: 16, y: 620, width: 240, height: 60))
        XCTAssertEqual(placed.bubble, CGRect(x: 16, y: 700 - edge - 180 - gap - 60, width: 240, height: 60))
        XCTAssertEqual(placed.menu.maxY, 700 - edge)
    }

    func testPlacementNearTop() {
        let area = CGRect(x: 0, y: 50, width: 390, height: 650)
        let placed = place(CGRect(x: 16, y: 20, width: 240, height: 60), in: area)
        XCTAssertEqual(placed.bubble, CGRect(x: 16, y: 50, width: 240, height: 60))
    }

    func testPlacementTallIsCut() {
        let area = CGRect(x: 0, y: 50, width: 390, height: 650)
        let placed = place(CGRect(x: 16, y: -300, width: 340, height: 1_500), in: area)
        XCTAssertEqual(placed.bubble, CGRect(x: 16, y: 50, width: 340, height: 650 - edge - 180 - gap))
        XCTAssertEqual(placed.menu.maxY, 700 - edge)
    }

    func testPlacementKeyboardUp() {
        let area = CGRect(x: 0, y: 0, width: 390, height: 350)
        let placed = place(CGRect(x: 16, y: 280, width: 240, height: 60), in: area)
        XCTAssertEqual(placed.bubble, CGRect(x: 16, y: 350 - edge - 180 - gap - 60, width: 240, height: 60))
    }

    func testPlacementLandscape() {
        let area = CGRect(x: 0, y: 0, width: 844, height: 300)
        let placed = place(CGRect(x: 60, y: 100, width: 600, height: 240), in: area)
        XCTAssertEqual(placed.bubble, CGRect(x: 60, y: 0, width: 600, height: 300 - edge - 180 - gap))
    }

    func testPlacementTrailing() {
        let bubble = CGRect(x: 294, y: 200, width: 80, height: 40)
        let placed = place(bubble, trailing: true)
        XCTAssertEqual(placed.bubble, bubble)
        XCTAssertEqual(placed.menu.maxX, bubble.maxX)
    }

    /// A small piece near the other edge: the menu gives way sideways, the bubble stays.
    func testPlacementKeepsTheMenuInsideSideways() {
        let right = place(CGRect(x: 300, y: 200, width: 80, height: 40))
        XCTAssertEqual(right.bubble.minX, 300)
        XCTAssertEqual(right.menu.maxX, 390)
        let left = place(CGRect(x: 10, y: 200, width: 80, height: 40), trailing: true)
        XCTAssertEqual(left.menu.minX, 0)
    }

    /// No room beside the menu: the bubble gives way, the menu does not.
    func testPlacementWithNoRoomForTheBubble() {
        let area = CGRect(x: 0, y: 0, width: 844, height: 182)
        let placed = ChatMenuPlacement.place(bubble: CGRect(x: 60, y: 90, width: 600, height: 60), menu: menu, area: area,
                                             trailing: false)
        XCTAssertEqual(placed.bubble.height, 0)
        XCTAssertTrue(area.contains(placed.menu))
    }

    /// A menu higher than the free area (the largest text, landscape with the keyboard) is cut to it, the gap under it too, and
    /// scrolls.
    func testPlacementCutsAMenuHigherThanTheArea() {
        let area = CGRect(x: 0, y: 40, width: 844, height: 120)
        let placed = ChatMenuPlacement.place(bubble: CGRect(x: 60, y: 90, width: 600, height: 60), menu: menu, area: area,
                                             trailing: false)
        XCTAssertEqual(placed.menu, CGRect(x: 60, y: 40, width: 200, height: 120 - edge))
        XCTAssertEqual(placed.bubble.height, 0)
        XCTAssertTrue(area.contains(placed.bubble))
    }

    // MARK: - The end of a cut piece

    private let copy = CGRect(x: 0, y: 0, width: 300, height: 400)

    func testAWholePieceIsNotRounded() {
        let whole = ChatLiftedShape(isCut: false, isOwner: false, inset: 40).path(in: copy)
        XCTAssertEqual(whole, Rectangle().path(in: copy))
    }

    /// The bubble ends before the copy does, on the side away from its own edge.
    func testACutPieceHasTheBubblesCorners() {
        for isOwner in [false, true] {
            let cut = ChatLiftedShape(isCut: true, isOwner: isOwner, inset: 40).path(in: copy)
            let bubble = CGRect(x: isOwner ? 40 : 0, y: 0, width: 260, height: 400)
            XCTAssertEqual(cut.boundingRect.minX, bubble.minX, accuracy: 0.5)
            XCTAssertEqual(cut.boundingRect.maxX, bubble.maxX, accuracy: 0.5)
            XCTAssertTrue(cut.contains(CGPoint(x: bubble.midX, y: 399)))
            for x in [bubble.minX + 1, bubble.maxX - 1] {
                XCTAssertFalse(cut.contains(CGPoint(x: x, y: 399)), "a square corner at \(x)")
            }
        }
    }
}
