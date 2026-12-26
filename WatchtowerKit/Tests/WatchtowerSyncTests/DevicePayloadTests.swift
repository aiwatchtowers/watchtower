import XCTest
@testable import WatchtowerSync

final class DevicePayloadTests: XCTestCase {
    private func payload(notificationsOff: Bool?) -> DevicePayload { // swiftlint:disable:this discouraged_optional_boolean
        DevicePayload(
            deviceID: "d1", name: "Phone", model: "iPhone", appVersion: "1", scope: .private, userRecordName: "u",
            typingRequested: false, startSessions: true, updatedAt: Date(timeIntervalSince1970: 1_700_000_000),
            notificationsOff: notificationsOff
        )
    }

    private func wire(_ payload: DevicePayload) throws -> String {
        try XCTUnwrap(String(bytes: try RelayCoder.makeEncoder().encode(payload), encoding: .utf8))
    }

    /// `notifications_off`: true and false are written, nil (unknown, not yet asked) is an absent key; an
    /// older record without it reads nil.
    func testNotificationsOffRoundTrip() throws {
        for value in [true, false] {
            let text = try wire(payload(notificationsOff: value))
            XCTAssertTrue(text.contains("\"notifications_off\":\(value)"), text)
            let read = try RelayCoder.makeDecoder().decode(DevicePayload.self, from: Data(text.utf8))
            XCTAssertEqual(read.notificationsOff, value)
        }
        let unknown = try wire(payload(notificationsOff: nil))
        XCTAssertFalse(unknown.contains("notifications_off"))
        let read = try RelayCoder.makeDecoder().decode(DevicePayload.self, from: Data(unknown.utf8))
        XCTAssertNil(read.notificationsOff)
    }

    /// The relay-identity copy keeps the value.
    func testWithRelayIDKeepsNotificationsOff() {
        let copy = payload(notificationsOff: true).withRelayID("x", authPub: "p", sig: "s")
        XCTAssertEqual(copy.notificationsOff, true)
    }
}
