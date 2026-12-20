import ChatWire
import XCTest

/// The feed's conversation on the wire (#1822 T17): `routing_reason` decodes when sent and defaults to "" from an older
/// daemon (D22).
final class ChatFeedTests: XCTestCase {
    private func conversation(_ json: String) throws -> ChatFeed.Conversation {
        try ChatWireCoder.makeDecoder().decode(ChatFeed.Conversation.self, from: Data(json.utf8))
    }

    func testConversationCarriesRoutingReason() throws {
        let decoded = try conversation("""
            {"id":3,"title":"Plan","routing":{"mode":"auto"},"actual_provider":"codex","actual_model":"m",
             "routing_reason":"quota_exhausted"}
            """)
        XCTAssertEqual(decoded.routingReason, "quota_exhausted")
    }

    func testConversationWithoutRoutingReasonDecodes() throws {
        let decoded = try conversation(#"{"id":3,"title":"Plan","routing":{"mode":"auto"},"actual_provider":"codex"}"#)
        XCTAssertEqual(decoded.routingReason, "")
        XCTAssertEqual(decoded.actualProvider, "codex")
    }

    private func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
        try ChatWireCoder.makeDecoder().decode(type, from: Data(json.utf8))
    }

    func testMessageCarriesEditedArtifacts() throws {
        let decoded = try decode(ChatFeed.Message.self, """
            {"id":7,"role":"assistant","text":"Done.","created_at":1777896000,
             "edited_artifacts":[{"key":"q4","kind":"document","title":"Q4 plan","version":4,"passages":2}]}
            """)
        XCTAssertEqual(decoded.editedArtifacts, [
            ChatFeed.EditedArtifact(key: "q4", kind: "document", title: "Q4 plan", version: 4, passages: 2)
        ])
    }

    func testActionCarriesInterrupted() throws {
        let decoded = try decode(ChatFeed.Action.self,
                                 #"{"id":9,"tool":"artifact_edit","status":"executing","interrupted":true}"#)
        XCTAssertTrue(decoded.interrupted)
    }

    func testMessageHelpers() throws {
        let message = try decode(ChatFeed.Message.self, #"""
        {"id":7,"role":"assistant","text":"Done.","created_at":1,"helpers_more":2,"helpers":[
        {"id":3,"tool_id":"t1","step":0,"type":"Explore","description":"Read the notes","status":"running","started_at":5,
        "action":"Read","steps":4,"rev":"4.3.0.0.running"},
        {"id":4,"tool_id":"t2","type":"Helper","description":"","status":"failed","started_at":5,"ended_at":6,"steps":0,
        "rev":"-1.0.0.0.failed","error":"it stopped"}]}
        """#)
        XCTAssertEqual(message.helpersMore, 2)
        XCTAssertEqual(message.helpers, [
            .init(id: 3, toolID: "t1", step: 0, type: "Explore", description: "Read the notes", status: "running",
                  startedAt: Date(timeIntervalSince1970: 5), action: "Read", steps: 4, rev: "4.3.0.0.running"),
            .init(id: 4, toolID: "t2", type: "Helper", status: "failed", startedAt: Date(timeIntervalSince1970: 5),
                  endedAt: Date(timeIntervalSince1970: 6), rev: "-1.0.0.0.failed", error: "it stopped")
        ])
    }

    func testAStepNamesItsBrowserVerb() throws {
        let decode = { try ChatWireCoder.makeDecoder().decode(ChatFeed.Step.self, from: Data($0.utf8)) } as (String) throws -> ChatFeed.Step
        XCTAssertEqual(try decode(#"{"name":"Bash","summary":"","sources":[],"browser":"read"}"#).browserVerb, "read")
        XCTAssertNil(try decode(#"{"name":"Bash","summary":"","sources":[]}"#).browserVerb)  // an older engine
    }

    /// An engine one version behind, and the phone's feed, send no helpers.
    func testOlderEngineDecodesWithoutHelpers() throws {
        let message = try decode(ChatFeed.Message.self, #"{"id":7,"role":"assistant","text":"Done.","created_at":1}"#)
        XCTAssertEqual(message.helpers, [])
        XCTAssertEqual(message.helpersMore, 0)
    }

    /// An engine one version behind sends neither field.
    func testOlderEngineDecodesWithoutEditFields() throws {
        let message = try decode(ChatFeed.Message.self,
                                 #"{"id":7,"role":"assistant","text":"Done.","created_at":1777896000}"#)
        XCTAssertEqual(message.editedArtifacts, [])
        let action = try decode(ChatFeed.Action.self, #"{"id":9,"tool":"artifact_edit","status":"executing"}"#)
        XCTAssertFalse(action.interrupted)
    }
}
