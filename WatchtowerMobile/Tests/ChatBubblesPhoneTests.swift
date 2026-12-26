import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerDesign
import XCTest
@testable import WatchtowerMobile

/// The chat's bubbles in the phone's look, over the real feed at 390 pt: where each one is drawn (read off the
/// screen's picture by its fill) and what stands outside it.
@MainActor
final class ChatBubblesPhoneTests: XCTestCase {
    private static let size = CGSize(width: 390, height: 844)
    /// The feed's own margins, passed in so a test can name the row's edges.
    private static let margin = Spacing.large
    private static let long = String(repeating: "A sentence of the conversation. ", count: 8)
    private var window: UIWindow!

    override func setUp() async throws {
        try await super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() async throws {
        window?.isHidden = true
        window?.rootViewController = nil
        window = nil
        HostedStack.setAccessibilityAutomation(false)
        try await super.tearDown()
    }

    func testStepsStandFirstAndOutsideTheBubble() async throws {
        let picture = try await open([reply(parts: [Self.text("Done."), Self.steps])])
        let bubble = try XCTUnwrap(picture.box(.reply), "the text has a bubble")
        let steps = try XCTUnwrap(frame("Worked · 1 step"))
        XCTAssertLessThanOrEqual(steps.maxY, bubble.minY + 1)
    }

    func testReplyPartsStayInSight() async throws {
        let parts = [Self.text("I looked."), Self.steps, Self.sources, Self.approval, Self.error]
        _ = try await open([reply(parts: parts, status: "partial", errorCode: "timeout")])
        for label in ["Worked · 1 step", "I looked.", "1 source, mostly #general. Show sources", "Create a target",
                      "Something went wrong while answering.", "Retry", "Continue"] {
            let frame = try XCTUnwrap(frame(label), label)
            XCTAssertFalse(frame.isEmpty, label)
            XCTAssertGreaterThanOrEqual(frame.minX, Self.margin, label)
            XCTAssertLessThanOrEqual(frame.maxX, Self.size.width - Self.margin, label)
            XCTAssertGreaterThanOrEqual(frame.minY, 0, label)
            XCTAssertLessThanOrEqual(frame.maxY, Self.size.height, label)
        }
    }

    func testWideTableAndCodeKeepTheBubbleInside() async throws {
        let row = "|" + String(repeating: " A wide cell |", count: 12)
        let table = [row, "|" + String(repeating: "---|", count: 12), row].joined(separator: "\n")
        let code = "```\n" + String(repeating: "code", count: 100) + "\n```"
        for text in [table, code] {
            let picture = try await open([reply(parts: [Self.text("Look:\n\n" + text)])])
            let bubble = try XCTUnwrap(picture.box(.reply))
            XCTAssertEqual(bubble.minX, Self.margin, accuracy: 1)
            XCTAssertLessThanOrEqual(bubble.maxX, Self.size.width - Self.margin)
        }
    }

    /// The reply's grey hugs a short answer: it does not run across the screen.
    func testShortReplyBubbleHugsItsText() async throws {
        let short = try await open([reply(parts: [Self.text("Done.")])])
        let bubble = try XCTUnwrap(short.box(.reply))
        XCTAssertEqual(bubble.minX, Self.margin, accuracy: 1)
        XCTAssertLessThan(bubble.width, Self.size.width / 3)
        let long = try await open([reply(parts: [Self.text(Self.long)])])
        XCTAssertGreaterThan(try XCTUnwrap(long.box(.reply)).width, Self.size.width / 2)
    }

    func testBubblesAtLargestTextSize() async throws {
        let messages = [ChatFixture.message(1, "user", "A short question"), reply(parts: [Self.text("A short answer")])]
        let usual = try await open(messages)
        let largest = try await open(messages, textSize: .accessibility5)
        for ink in [Picture.Ink.own, .reply] {
            let small = try XCTUnwrap(usual.box(ink), "\(ink)")
            let big = try XCTUnwrap(largest.box(ink), "\(ink)")
            XCTAssertGreaterThan(big.height, small.height, "\(ink)")
            XCTAssertGreaterThanOrEqual(big.minX, Self.margin - 1, "\(ink)")
            XCTAssertLessThanOrEqual(big.maxX, Self.size.width - Self.margin + 1, "\(ink)")
        }
    }

    func testOwnBubbleIsInsetFromTheLeft() async throws {
        let long = try await open([ChatFixture.message(1, "user", Self.long)])
        let wide = try XCTUnwrap(long.box(.own))
        XCTAssertGreaterThanOrEqual(wide.minX, Self.margin + Spacing.hero - 1)
        XCTAssertEqual(wide.maxX, Self.size.width - Self.margin, accuracy: 1)
        let short = try await open([ChatFixture.message(1, "user", "Hi")])
        let narrow = try XCTUnwrap(short.box(.own))
        XCTAssertEqual(narrow.maxX, Self.size.width - Self.margin, accuracy: 1)
        XCTAssertGreaterThan(narrow.minX, wide.minX, "a short bubble hugs its text")
    }

    /// The quiet words of a file and of a skill's chip are white too: a dimmed one is hard to read on the accent.
    func testChipsInTheOwnBubbleAreWhite() async throws {
        let message = ChatFeed.Message(
            id: 1, role: "user", text: "Use skill notes: load it with load_skill first.\n\nLook", status: "complete",
            errorCode: nil, createdAt: ChatFixture.now,
            attachments: [ChatFeed.Attachment(id: 1, name: "plan.pdf", mime: "application/pdf", size: 120_000)]
        )
        let picture = try await open([message])
        for label in ["plan.pdf", "120 KB", "/notes"] {
            XCTAssertGreaterThan(picture.lightest(in: try XCTUnwrap(frame(label), label)), 215, label)
        }
    }

    func testProvisionalBubbleLooksLikeOwn() async throws {
        let sentPicture = try await open([ChatFixture.message(1, "user", Self.long)])
        let sent = try XCTUnwrap(sentPicture.box(.own))
        let turn = ChatProvisionalTurn(clientKey: "k", text: Self.long, ownerMessageFloor: nil)
        let pendingPicture = try await open([], provisional: ChatFeedProvisional(turn: turn, caption: "Sending…"))
        let pending = try XCTUnwrap(pendingPicture.box(.own))
        XCTAssertEqual(pending.minX, sent.minX, accuracy: 1)
        XCTAssertEqual(pending.width, sent.width, accuracy: 1)
        XCTAssertEqual(pending.height, sent.height, accuracy: 1)
    }

    // MARK: - Helpers

    private static func text(_ text: String) -> ChatPart {
        ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(text)]), fallback: ChatPartFallback(text: text))
    }

    private static let steps = ChatPart(kind: ChatPartKind.steps, payload: .object(["steps": .array([
        .object(["name": .string("Read"), "ok": .bool(true)])
    ])]), fallback: ChatPartFallback(text: "1 step"))

    private static let sources = ChatPart(kind: ChatPartKind.sources, payload: .object(["sources": .array([
        .object(["kind": .string("slack"), "title": .string("#general"), "ref": .string("r1")])
    ])]), fallback: ChatPartFallback(text: "Sources"))

    private static let approval = ChatPart(kind: ChatPartKind.approval, payload: .object([
        "id": .integer(7), "tool": .string("create_target"), "status": .string("pending"),
        "args_display": .string(#"{"text":"Write the notes"}"#)
    ]), fallback: ChatPartFallback(text: "Create a target"))

    private static let error = ChatPart(kind: ChatPartKind.error, payload: .object(["code": .string("timeout")]),
                                        fallback: ChatPartFallback(text: "Failed"))

    private func reply(parts: [ChatPart], status: String = "complete", errorCode: String? = nil) -> ChatFeed.Message {
        ChatFeed.Message(id: 2, role: "assistant", text: "Text", status: status, errorCode: errorCode,
                         createdAt: ChatFixture.now, parts: parts)
    }

    /// By label: the row's identifier covers those of the parts inside it.
    private func frame(_ label: String) -> CGRect? {
        HostedStack.accessibilityFrames(in: window, labelled: label).first
    }

    /// The feed in the phone's look in a 390 pt window, at rest, and its picture.
    private func open(
        _ messages: [ChatFeed.Message], provisional: ChatFeedProvisional? = nil, textSize: DynamicTypeSize = .large
    ) async throws -> Picture {
        window?.isHidden = true
        var context = ChatFeedContext()
        context.margins = EdgeInsets(top: Self.margin, leading: Self.margin, bottom: Self.margin, trailing: Self.margin)
        context.provisional = provisional
        // The row's grey buttons are not a bubble.
        context.rowActions.allowsCopy = false
        context.rowActions.allowsEdit = false
        context.rowActions.allowsRegenerate = false
        let feed = ChatFeedView(messages: messages, context: context, reader: ChatReaderSignals(ownSends: 0) { 0 })
            .environment(\.chatUIStyle, PhoneChatStyle())
            .environment(\.dynamicTypeSize, textSize)
            .background(Color.white)
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        window = UIWindow(windowScene: scene)
        window.frame = CGRect(origin: .zero, size: Self.size)
        window.overrideUserInterfaceStyle = .light
        window.rootViewController = UIHostingController(rootView: feed)
        window.makeKeyAndVisible()
        for _ in 0..<60 {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
            await Task.yield()
        }
        return try Picture(window)
    }
}

/// A window's pixels, one per point, and where a bubble's fill lies in them.
@MainActor
private struct Picture {
    enum Ink { case own, reply }

    /// The shortest run of one fill that counts: a letter's soft edge is a pixel or two.
    private static let shortestRun = 8
    /// `Fill.rest` over white.
    private static let grey = 245

    private let width: Int
    private let height: Int
    private let pixels: [UInt8]

    init(_ window: UIWindow) throws {
        let format = UIGraphicsImageRendererFormat()
        format.scale = 1
        format.preferredRange = .standard
        let image = UIGraphicsImageRenderer(bounds: window.bounds, format: format).image { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
        let drawn = try XCTUnwrap(image.cgImage)
        width = drawn.width
        height = drawn.height
        var buffer = [UInt8](repeating: 0, count: width * height * 4)
        let context = try XCTUnwrap(CGContext(
            data: &buffer, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width * 4,
            space: try XCTUnwrap(CGColorSpace(name: CGColorSpace.sRGB)), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        context.draw(drawn, in: CGRect(x: 0, y: 0, width: width, height: height))
        pixels = buffer
    }

    /// The smallest rectangle around every run of this fill; nil when the picture has none.
    func box(_ ink: Ink) -> CGRect? {
        var box: CGRect?
        for y in 0..<height {
            var start = 0
            for x in 0...width {
                if x < width, has(ink, x, y) { continue }
                if x - start >= Self.shortestRun {
                    let run = CGRect(x: start, y: y, width: x - start, height: 1)
                    box = box?.union(run) ?? run
                }
                start = x + 1
            }
        }
        return box
    }

    /// The most red a pixel of `frame` has: 255 in white letters, far less in dimmed ones over the accent.
    func lightest(in frame: CGRect) -> Int {
        let inside = frame.integral.intersection(CGRect(x: 0, y: 0, width: width, height: height))
        guard !inside.isEmpty else { return 0 }
        return (Int(inside.minY)..<Int(inside.maxY)).flatMap { y in
            (Int(inside.minX)..<Int(inside.maxX)).map { x in Int(pixels[(y * width + x) * 4]) }
        }.max() ?? 0
    }

    /// The accent is blue, also dimmed as a pending bubble; the reply's fill is the exact grey.
    private func has(_ ink: Ink, _ x: Int, _ y: Int) -> Bool {
        let at = (y * width + x) * 4
        let (red, green, blue) = (Int(pixels[at]), Int(pixels[at + 1]), Int(pixels[at + 2]))
        switch ink {
        case .own: return blue - red > 90
        case .reply: return [red, green, blue].allSatisfy { abs($0 - Self.grey) <= 1 }
        }
    }
}
