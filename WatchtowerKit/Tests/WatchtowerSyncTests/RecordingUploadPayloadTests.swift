import XCTest
@testable import WatchtowerSync

/// Wire-format freeze + factory mapping for the phone recording upload
/// envelope. Fixture timestamps are frozen wire constants (like every other
/// relay fixture), never clock reads.
final class RecordingUploadPayloadTests: XCTestCase {
    func testPendingWireFormatIsFrozen() throws {
        let upload = RecordingUploadPayload(
            id: "R1",
            startedAt: Date(timeIntervalSince1970: 1_700_000_000),
            endedAt: Date(timeIntervalSince1970: 1_700_000_754),
            durationSec: 754,
            titleHint: "Standup",
            sampleFormat: "aac-64k-mono",
            eventID: "evt-1",
            deviceID: "D1"
        )
        let json = try XCTUnwrap(String(data: try RelayCoder.makeEncoder().encode(upload), encoding: .utf8))
        // swiftlint:disable:next line_length
        XCTAssertEqual(json, #"{"device_id":"D1","duration_sec":754,"ended_at":1700000754,"event_id":"evt-1","id":"R1","sample_format":"aac-64k-mono","started_at":1700000000,"status":"pending","title_hint":"Standup"}"#)
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(RecordingUploadPayload.self, from: Data(json.utf8)), upload)
        XCTAssertEqual(upload.recordName, "recupload-R1")
    }

    func testNilTitleHintAndEventIDOmitTheKeys() throws {
        // Absent-key discipline: a hint-less "No meeting" voice note must
        // carry NO title_hint and NO event_id key, so old and new builds
        // interoperate without a wire change.
        let upload = RecordingUploadPayload(
            id: "R2",
            startedAt: Date(timeIntervalSince1970: 1_700_000_000),
            endedAt: Date(timeIntervalSince1970: 1_700_000_060),
            durationSec: 60,
            titleHint: nil,
            sampleFormat: "aac-64k-mono",
            eventID: nil,
            deviceID: "D1"
        )
        let json = try XCTUnwrap(String(data: try RelayCoder.makeEncoder().encode(upload), encoding: .utf8))
        // swiftlint:disable:next line_length
        XCTAssertEqual(json, #"{"device_id":"D1","duration_sec":60,"ended_at":1700000060,"id":"R2","sample_format":"aac-64k-mono","started_at":1700000000,"status":"pending"}"#)
        let decoded = try RelayCoder.makeDecoder().decode(RecordingUploadPayload.self, from: Data(json.utf8))
        XCTAssertNil(decoded.titleHint)
        XCTAssertNil(decoded.eventID)
        XCTAssertEqual(decoded, upload)
    }

    func testFixtureWithoutEventIDDecodesToNil() throws {
        // An upload written before event_id existed (the old branch always
        // sent none) still decodes; its event link is nil.
        // swiftlint:disable:next line_length
        let json = #"{"device_id":"D1","duration_sec":754,"ended_at":1700000754,"id":"R1","sample_format":"aac-64k-mono","started_at":1700000000,"status":"pending","title_hint":"Standup"}"#
        let decoded = try RelayCoder.makeDecoder().decode(RecordingUploadPayload.self, from: Data(json.utf8))
        XCTAssertNil(decoded.eventID)
        XCTAssertEqual(decoded.deviceID, "D1")
        XCTAssertEqual(decoded.titleHint, "Standup")
    }

    func testAnUnknownStatusDecodesAsPending() throws {
        // A status from a newer Mac must not fail the whole echo (the row
        // would stay `uploading` forever): it reads as pending, which the
        // phone treats as inert until a verdict it knows arrives.
        // swiftlint:disable:next line_length
        let json = #"{"device_id":"D1","duration_sec":754,"ended_at":1700000754,"id":"R1","sample_format":"aac-64k-mono","started_at":1700000000,"status":"ingesting"}"#
        let decoded = try RelayCoder.makeDecoder().decode(RecordingUploadPayload.self, from: Data(json.utf8))
        XCTAssertEqual(decoded.status, .pending)
        XCTAssertEqual(decoded.id, "R1")
    }

    func testReceivedWriteBackWireFormatIsFrozen() throws {
        var upload = RecordingUploadPayload(
            id: "R1",
            startedAt: Date(timeIntervalSince1970: 1_700_000_000),
            endedAt: Date(timeIntervalSince1970: 1_700_000_754),
            durationSec: 754,
            titleHint: "Standup",
            sampleFormat: "aac-64k-mono",
            eventID: "evt-1",
            deviceID: "D1"
        )
        upload.status = .received
        let json = try XCTUnwrap(String(data: try RelayCoder.makeEncoder().encode(upload), encoding: .utf8))
        // swiftlint:disable:next line_length
        XCTAssertEqual(json, #"{"device_id":"D1","duration_sec":754,"ended_at":1700000754,"event_id":"evt-1","id":"R1","sample_format":"aac-64k-mono","started_at":1700000000,"status":"received","title_hint":"Standup"}"#)
    }

    func testFailedWriteBackWireFormatIsFrozen() throws {
        var upload = RecordingUploadPayload(
            id: "R1",
            startedAt: Date(timeIntervalSince1970: 1_700_000_000),
            endedAt: Date(timeIntervalSince1970: 1_700_000_010),
            durationSec: 10,
            titleHint: nil,
            sampleFormat: "aac-64k-mono",
            deviceID: "D1"
        )
        upload.status = .failed
        upload.errorMessage = "recording asset is missing"
        let json = try XCTUnwrap(String(data: try RelayCoder.makeEncoder().encode(upload), encoding: .utf8))
        // swiftlint:disable:next line_length
        XCTAssertEqual(json, #"{"device_id":"D1","duration_sec":10,"ended_at":1700000010,"error_message":"recording asset is missing","id":"R1","sample_format":"aac-64k-mono","started_at":1700000000,"status":"failed"}"#)
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(RecordingUploadPayload.self, from: Data(json.utf8)), upload)
    }

    func testRelayRecordKindIsStable() {
        XCTAssertEqual(RelayRecordKind.recordingUpload.rawValue, "recording_upload")
        XCTAssertEqual(
            RelayRecordKind.allCases.map(\.rawValue),
            [
                "action", "heartbeat", "recording_upload", "chat_attachment", "workbench_upload", "device", "hello",
                "control"
            ]
        )
    }

    func testFactoryAttachesAssetAndZone() throws {
        let upload = RecordingUploadPayload(
            id: "R9",
            startedAt: Date(timeIntervalSince1970: 1_700_000_000),
            endedAt: Date(timeIntervalSince1970: 1_700_000_120),
            durationSec: 120,
            titleHint: nil,
            sampleFormat: "aac-64k-mono"
        )
        let asset = URL(fileURLWithPath: "/tmp/r9.m4a")
        let record = try CloudRecordFactory.record(
            for: upload, modifiedAt: Date(timeIntervalSince1970: 1_700_000_200), assetFileURL: asset
        )
        XCTAssertEqual(record.recordName, "recupload-R9")
        XCTAssertEqual(record.zone, .relay)
        XCTAssertEqual(record.kind, "recording_upload")
        XCTAssertEqual(record.assetFileURL, asset)
        XCTAssertNil(record.notifyLevel)

        // The desktop's status write-back drops the asset.
        var ack = upload
        ack.status = .received
        let writeBack = try CloudRecordFactory.record(
            for: ack, modifiedAt: Date(timeIntervalSince1970: 1_700_000_300), assetFileURL: nil
        )
        XCTAssertNil(writeBack.assetFileURL)
        XCTAssertEqual(writeBack.recordName, record.recordName)
    }

    func testAssetURLSurvivesInMemoryTransportRoundTrip() async throws {
        let transport = InMemoryCloudTransport()
        let asset = URL(fileURLWithPath: "/tmp/roundtrip.m4a")
        let record = CloudRecord(
            recordName: "recupload-RT",
            zone: .relay,
            kind: "recording_upload",
            modifiedAt: Date(timeIntervalSince1970: 1_700_000_000),
            payload: Data("{}".utf8),
            assetFileURL: asset
        )
        try await transport.save([record])
        let batch = try await transport.changes(in: .relay, since: nil)
        XCTAssertEqual(batch.changed.first?.assetFileURL, asset)
    }

    func testHubIDRoundTripsAndNilIsAbsent() throws {
        let start = Date(timeIntervalSince1970: 1_700_000_000)
        let upload = RecordingUploadPayload(
            id: "R1", startedAt: start, endedAt: start + 60, durationSec: 60,
            sampleFormat: "aac-64k-mono", deviceID: "device-a", hubID: "hub-acme"
        )
        let data = try RelayCoder.makeEncoder().encode(upload)
        XCTAssertTrue(try XCTUnwrap(String(bytes: data, encoding: .utf8)).contains("\"hub_id\":\"hub-acme\""))
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(RecordingUploadPayload.self, from: data).hubID, "hub-acme")
        let plain = RecordingUploadPayload(
            id: "R2", startedAt: start, endedAt: start + 60, durationSec: 60, sampleFormat: "aac-64k-mono"
        )
        let plainData = try RelayCoder.makeEncoder().encode(plain)
        XCTAssertFalse(try XCTUnwrap(String(bytes: plainData, encoding: .utf8)).contains("hub_id"))
    }
}
