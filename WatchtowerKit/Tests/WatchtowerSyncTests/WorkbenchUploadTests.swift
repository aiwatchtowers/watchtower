import XCTest
@testable import WatchtowerSync

/// The `workbench_upload` record against `Tests/Fixtures/link/hub_contract_cases.json`'s `workbench_upload`
/// section, which the hub's `TestHubContractFixture_WorkbenchUpload` reads too.
final class WorkbenchUploadTests: XCTestCase {
    private func cases() throws -> [[String: Any]] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // WatchtowerSyncTests
            .deletingLastPathComponent() // Tests
            .appendingPathComponent("Fixtures/link/hub_contract_cases.json")
        let root = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        return try XCTUnwrap(root["workbench_upload"] as? [[String: Any]])
    }

    func testPayloadRoundTripsTheFixture() throws {
        let all = try cases()
        XCTAssertEqual(Set(all.compactMap { $0["name"] as? String }), ["pending", "applied", "failed_not_an_image"])
        for c in all {
            let name = try XCTUnwrap(c["name"] as? String)
            let json = try JSONSerialization.data(withJSONObject: try XCTUnwrap(c["json"]))
            let payload = try RelayCoder.makeDecoder().decode(WorkbenchUploadPayload.self, from: json)
            let kit = try XCTUnwrap(c["kit"] as? [String: Any])
            XCTAssertEqual(payload.status.rawValue, kit["status"] as? String, name)
            XCTAssertEqual(payload.reason?.rawValue, kit["reason"] as? String, name)
            let out = try JSONSerialization.jsonObject(with: RelayCoder.makeEncoder().encode(payload))
            XCTAssertEqual(out as? NSDictionary, c["expect"] as? NSDictionary, name)
        }
        // The phone's own pending descriptor is the fixture's bytes.
        let mine = WorkbenchUploadPayload(
            uploadID: "dddddddd-0000-4000-8000-000000000004", workbenchID: 7, name: "shot.png", mime: "image/png",
            size: 20480, deviceID: "BBBBBBBB-0000-4000-8000-000000000002",
            hubID: "AAAAAAAA-0000-4000-8000-000000000001")
        let pending = try XCTUnwrap(all.first { $0["name"] as? String == "pending" })
        XCTAssertEqual(
            try JSONSerialization.jsonObject(with: RelayCoder.makeEncoder().encode(mine)) as? NSDictionary,
            pending["expect"] as? NSDictionary)
    }

    func testRecordNameIsWbuploadPrefixed() throws {
        let payload = WorkbenchUploadPayload(uploadID: "u1", workbenchID: 7, name: "a.png", mime: "image/png", size: 1)
        XCTAssertEqual(payload.recordName, "wbupload-u1")
        let record = try CloudRecordFactory.record(for: payload, modifiedAt: Date(timeIntervalSince1970: 0),
                                                   assetFileURL: nil)
        XCTAssertEqual(record.recordName, "wbupload-u1")
        XCTAssertEqual(record.kind, "workbench_upload")
        XCTAssertEqual(record.zone, .relay)
    }

    func testAnUppercaseIDIsStoredLowercased() throws {
        let id = "8F1C2B3A-0000-4000-8000-0000000000AA"
        let payload = WorkbenchUploadPayload(uploadID: id, workbenchID: 7, name: "a.png", mime: "image/png", size: 1)
        XCTAssertEqual(payload.uploadID, id.lowercased())
        let record = try CloudRecordFactory.record(for: payload, modifiedAt: Date(timeIntervalSince1970: 0),
                                                   assetFileURL: nil)
        XCTAssertEqual(record.recordName, "wbupload-" + id.lowercased())
    }
}
