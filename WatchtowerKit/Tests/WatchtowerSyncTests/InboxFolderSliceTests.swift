import Foundation
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// The Inbox root's record carries the feed's own fields beside the folder (quiet start spec §1.4: `setup` and
/// `folded`). The replica stores a record's payload as the hub sealed it, so fields the Kit does not name reach the
/// phone's feed intact.
final class InboxFolderSliceTests: XCTestCase {
    func testSliceKeepsSetupFields() throws {
        let payload = Data("""
        {"id":1,"kind":"root","slug":"inbox","title":"Inbox","position":0,"count":2,"waiting":1,"card_ids":["o201","legacy:folded"],\
        "setup":{"state":"rules","fresh_start":"done","fresh_start_at":1798000000,"fresh_start_error":"","waiting":1},"folded":450}
        """.utf8)
        let name = SliceKind.inboxFolder.recordName(id: "1")
        let record = try TestE2E.sealedDataRecord(
            CloudRecordFactory.record(for: SliceRecord(kind: .inboxFolder, id: "1", modifiedAt: Date(), payload: payload)), seq: 1
        )
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())

        try store.apply(CloudChangeBatch(changed: [record], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        try store.indexPending()

        let stored = try store.reader.read { db in try store.payloads(of: .inboxFolder, from: db) }
        XCTAssertEqual(stored.count, 1, name)
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: try XCTUnwrap(stored.first)) as? [String: Any])
        XCTAssertEqual(object["folded"] as? Int, 450)
        let setup = try XCTUnwrap(object["setup"] as? [String: Any])
        XCTAssertEqual(setup["state"] as? String, "rules")
        XCTAssertEqual(setup["fresh_start"] as? String, "done")
        XCTAssertEqual(setup["fresh_start_at"] as? Int, 1_798_000_000)
        XCTAssertEqual(setup["fresh_start_error"] as? String, "")
        XCTAssertEqual(setup["waiting"] as? Int, 1)
        // The folder's own fields and its cards' order are untouched beside them.
        XCTAssertEqual(object["card_ids"] as? [String], ["o201", "legacy:folded"])
        XCTAssertEqual(object["waiting"] as? Int, 1)
    }
}
