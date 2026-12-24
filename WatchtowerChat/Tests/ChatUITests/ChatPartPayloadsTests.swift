import ChatWire
import XCTest
@testable import ChatUI

/// The part payloads ChatUI reads, against Go's `internal/chatengine/testdata/parts.json`.
final class ChatPartPayloadsTests: XCTestCase {
    private struct FixtureEntry: Decodable {
        let kind: String
        let part: ChatPart
    }

    /// The approval sample carries the card's fields beyond the args (ask #1409); each one decodes.
    func testApprovalPayloadDecodesCardFields() throws {
        let data = try Data(contentsOf: ChatUIFixtures.goFixture("chatengine/testdata/parts.json"))
        let entries = try ChatWireCoder.makeDecoder().decode([FixtureEntry].self, from: data)
        let approval = try XCTUnwrap(entries.first { $0.kind == ChatPartKind.approval })
        let payload = try XCTUnwrap(try approval.part.decodePayload(ChatApprovalPayload.self))
        XCTAssertEqual(payload.id, 9)
        XCTAssertEqual(payload.tool, "send_slack_message")
        XCTAssertEqual(payload.argsSHA256, "abc123")
        XCTAssertTrue(payload.external)
        XCTAssertEqual(payload.error, "Slack refused the first try")
        XCTAssertEqual(payload.result, ["url": "https://example.com/acme-1", "label": "ACME-1", "warning": "mirror failed"])
        XCTAssertEqual(payload.turnID, "t1")
        XCTAssertTrue(payload.argsComplete)
    }

    /// The text payload read off directly is what the wire's coders read, for the usual shape and for every other.
    func testTextPayloadReadsAsTheWireCodersDo() {
        let payloads: [ChatJSONValue?] = [
            nil,
            .object(["text": .string("Plan"), "text_cut": .bool(false)]),
            .object(["text": .string("e\u{301} \u{1FEF}``"), "text_cut": .bool(false)]),
            .object(["text": .string("Plan"), "text_cut": .bool(true), "still_writing": .bool(true)]),
            .object(["text": .string("Plan")]),
            .object([:]),
            .object(["text": .string("Plan"), "textCut": .bool(true)]),
            .object(["text": .string("Plan"), "text_cut": .integer(1)]),
            .object(["text": .null, "text_cut": .bool(true)]),
            .object(["text": .string("Plan"), "other": .string("x")]),
            .object(["text": .integer(3)]),
            .string("Plan"),
            .array([.string("Plan")])
        ]
        for payload in payloads {
            let part = ChatPart(kind: ChatPartKind.text, payload: payload, fallback: ChatPartFallback(text: "Plan"))
            let decoded = try? part.decodePayload(ChatTextPayload.self)
            XCTAssertEqual(ChatTextPayload.read(part), decoded, "\(String(describing: payload))")
            // String equality is canonical; the scalars are not.
            XCTAssertEqual(ChatTextPayload.read(part).map { Array($0.text.unicodeScalars) },
                           decoded.map { Array($0.text.unicodeScalars) }, "\(String(describing: payload))")
        }
        // The usual shapes take the direct way, not the coders.
        for object: [String: ChatJSONValue] in [
            ["text": .string("Plan"), "text_cut": .bool(false)],
            ["text": .string("Plan"), "text_cut": .bool(true), "still_writing": .bool(true)],
            ["text": .string("e\u{301} \u{1FEF}``"), "text_cut": .bool(false)]
        ] {
            let direct = ChatTextPayload.direct(object)
            XCTAssertNotNil(direct, "\(object)")
            if case .string(let text)? = object["text"] {
                XCTAssertEqual(direct.map { Array($0.text.unicodeScalars) }, Array(text.unicodeScalars))
            }
        }
    }
}
