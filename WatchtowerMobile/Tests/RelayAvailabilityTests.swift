import Foundation
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Whether this phone may use the hosted relay (relay client Phase 3, R18), and the dark ship: with no origin
/// nothing relay-shaped is built.
final class RelayAvailabilityTests: XCTestCase {
    private let configured = RelayConfig.parse(RelaySpies.origin)

    func testAvailableNeedsBothOriginAndSupport() throws {
        let origin = try XCTUnwrap(configured.origin)
        XCTAssertEqual(RelayAvailability.evaluate(config: configured, attestSupported: true), .available(origin))
        XCTAssertEqual(RelayAvailability.evaluate(config: configured, attestSupported: false), .off(.unsupportedDevice))
        XCTAssertEqual(RelayAvailability.evaluate(config: RelayConfig.parse(""), attestSupported: true), .off(.notConfigured))
        XCTAssertEqual(RelayAvailability.evaluate(config: RelayConfig.parse(nil), attestSupported: false), .off(.notConfigured))
    }

    /// The relay's `attestUnsupportedStaysOnCloudKit` scenario (R18): a device without App Attest has no relay,
    /// a v4 code offering both transports links over iCloud, and its hub row builds a CloudKit transport.
    func testAttestUnsupportedStaysOnCloudKit() async throws {
        let spies = RelaySpies(attestSupported: false)
        let relay = spies.relay()
        XCTAssertEqual(relay.availability, .off(.unsupportedDevice))
        XCTAssertNil(try relay.session(), "no relay session on a device without App Attest")
        XCTAssertEqual(spies.keychain.operations, 0, "no relay identity in the Keychain")

        let code = LinkPayload(
            v: 4, hubID: TestHub.acme, macName: "Work Mac", ownerUser: "_owner-acme", nonce: "n",
            iat: 1_700_000_000, exp: 1_700_000_600, hubSigningKey: "sig", hubAgreementKey: "kx",
            transport: .cloudKit, transports: ["cloudkit", "relay"]
        )
        XCTAssertTrue(code.offersCloudKit)
        // The link the flow saves from that code with the relay off: no relay transport.
        let link = LinkRecord(
            hubID: code.hubID, macName: code.macName, scope: .private, ownerName: try XCTUnwrap(code.ownerUser),
            userRecordName: "_owner-acme", nonce: code.nonce, dataShareURL: nil, relayShareURL: nil,
            hubTransports: code.transports
        )
        XCTAssertEqual(link.route, .cloudKit(.private))

        let transports = TransportFactory.live(relay: relay)
        let transport = try transports.make(link.route, try TransportStore(path: ":memory:"), code.hubID, nil)
        XCTAssertTrue(transport is CloudKitTransport)
        let relayRoute = HubRoute.hostedRelay(macDeviceID: "mac-acme")
        XCTAssertThrowsError(try transports.make(relayRoute, try TransportStore(path: ":memory:"), code.hubID, nil)) {
            XCTAssertEqual($0 as? UnsupportedRouteError, UnsupportedRouteError(route: relayRoute))
        }
        XCTAssertEqual(spies.network.attempts, 0)
    }

    /// A configured origin whose live parts cannot be built (no Keychain group) leaves the relay off, never the
    /// app's launch failed.
    func testPartsThatCannotBeBuiltLeaveTheRelayOff() throws {
        struct NoParts: Error {}
        let relay = SharedRelaySession(config: configured) { throw NoParts() }
        XCTAssertEqual(relay.availability, .off(.notConfigured))
        XCTAssertNil(try relay.session())
    }

    /// The dark ship: with an empty origin no part of the relay is even built, so no Keychain item, DeviceCheck
    /// call or connection exists, whatever the app asks of the relay.
    func testAnEmptyOriginBuildsNoRelayObject() async throws {
        for origin in [nil, "", "$(WATCHTOWER_RELAY_ORIGIN)"] {
            let spies = RelaySpies()
            let relay = spies.relay(origin: origin)
            XCTAssertEqual(relay.availability, .off(.notConfigured))
            XCTAssertNil(try relay.session())
            XCTAssertFalse(relay.isBuilt)

            let transports = TransportFactory.live(relay: relay)
            let route = HubRoute.hostedRelay(macDeviceID: "mac-acme")
            XCTAssertThrowsError(try transports.make(route, try TransportStore(path: ":memory:"), TestHub.acme, nil))
            let record = CloudRecord(recordName: "wire-a", zone: .relay, kind: "wt", modifiedAt: Date(), payload: Data([1]))
            do {
                try await transports.sendDirectly(record, route, TestHub.acme)
                XCTFail("expected a refusal")
            } catch {
                XCTAssertEqual(error as? UnsupportedRouteError, UnsupportedRouteError(route: route))
            }

            XCTAssertEqual(spies.partsBuilt, 0, "no relay part built")
            XCTAssertEqual(spies.attest.calls, 0, "no DeviceCheck call")
            XCTAssertEqual(spies.keychain.operations, 0, "no Keychain item")
            XCTAssertEqual(spies.network.attempts, 0, "no relay connection")
            XCTAssertFalse(relay.isBuilt, "no relay session")
        }
    }

    // MARK: - Account deletion (#3349)

    private let marker = RelayDeletionMarker(pressedAt: Date(), origin: "https://relay.example.com", toldMacs: [])

    /// A reset leaves the identity's items as they are and builds a new session over a new identity object; a wipe
    /// then leaves a new key and a new account behind.
    @MainActor
    func testResetBuildsNewSessionAndIdentity() async throws {
        let bed = AccountBed()
        let first = try await bed.register()
        let key = bed.item("relay.auth")
        let old = try XCTUnwrap(try bed.relay.session())

        bed.relay.reset()
        XCTAssertFalse(bed.relay.isBuilt)
        let rebuilt = try XCTUnwrap(try bed.relay.session())
        XCTAssertFalse(rebuilt === old, "a new session")
        let again = try await bed.register()
        XCTAssertEqual(again, first, "the same account: nothing was removed")
        XCTAssertEqual(bed.item("relay.auth"), key)

        try bed.relay.wipe()
        XCTAssertFalse(bed.relay.isBuilt)
        let second = try await bed.register()
        XCTAssertNotEqual(second, first, "a new account")
        XCTAssertNotNil(bed.item("relay.auth"))
        XCTAssertNotEqual(bed.item("relay.auth"), key, "a new key")
        XCTAssertFalse(try XCTUnwrap(try bed.relay.session()) === rebuilt)
    }

    /// #3529: a transport's start in the next launch reuses the stored account id: no register, the same App Attest key.
    /// After a wipe there is no id, so it registers.
    @MainActor
    func testTheNextLaunchKeepsTheAppAttestKey() async throws {
        let bed = AccountBed()
        let id = try await bed.register()
        bed.relay.reset()
        let (ops, calls) = (bed.ops, bed.attest.calls)

        let next = try await XCTUnwrap(try bed.relay.session()).client.registerIfNeeded()

        XCTAssertEqual(UUID(uuidString: next.accountID), id)
        XCTAssertFalse(next.contacted)
        XCTAssertEqual(bed.ops, ops)
        XCTAssertEqual(bed.attest.calls, calls)

        try bed.relay.wipe()
        let afterWipe = try await XCTUnwrap(try bed.relay.session()).client.registerIfNeeded()
        XCTAssertTrue(afterWipe.contacted)
        XCTAssertNotEqual(UUID(uuidString: afterWipe.accountID), id)
    }

    /// A register that was in flight when the wipe ran lands after it: it stores no account id, key or attest key id
    /// on the wiped phone, and builds no session.
    @MainActor
    func testCallInFlightAtResetDoesNotReviveSession() async throws {
        let bed = AccountBed()
        bed.http.holdRegisterAnswers()
        let account = try XCTUnwrap(try bed.relay.account())
        let call = Task { try await account.accountID() }
        try await bed.until("the register is in flight") { bed.http.isHoldingRegister }

        try bed.relay.wipe()
        bed.http.releaseRegisters()
        let result = await call.result

        XCTAssertThrowsError(try result.get())
        for item in ["relay.account", "relay.auth", "relay.attestkey"] {
            XCTAssertNil(bed.item(item), item)
        }
        XCTAssertFalse(bed.relay.isBuilt, "the late answer built no session")
    }

    /// A marker blocks registration, and so does a marker the Keychain cannot read: it never reads as "no deletion".
    @MainActor
    func testUnreadableMarkerBlocksRegistration() async throws {
        struct Locked: Error {}
        XCTAssertFalse(SharedRelaySession.registrationBlocked { nil })
        XCTAssertTrue(SharedRelaySession.registrationBlocked { self.marker })
        XCTAssertTrue(SharedRelaySession.registrationBlocked { throw Locked() })

        let bed = AccountBed()
        bed.markerLocked = true
        let center = bed.makeCenter()
        center.start()
        await center.foreground()?.value
        await center.buy()

        XCTAssertFalse(bed.ops.contains("register"), "\(bed.ops)")
        XCTAssertNil(bed.item("relay.account"))
        XCTAssertEqual(bed.store.accountTokens, [], "no purchase without an account")
    }

    /// With a marker and no key, nothing creates one: the session is not built and a Mac link registers nothing, so
    /// "a marker with no key" still says to finish the wipe.
    @MainActor
    func testAMarkerWithNoKeyBuildsNothing() async throws {
        let bed = AccountBed()
        try bed.relay.setDeletionMarker(marker)

        XCTAssertThrowsError(try bed.relay.session()) { XCTAssertEqual($0 as? RelayRegistrationBlocked, RelayRegistrationBlocked()) }
        do {
            _ = try await HostedRelayLinkOps(relay: bed.relay).accountState()
            XCTFail("expected a refusal")
        } catch {
            XCTAssertNotNil(error as? RelayRegistrationFailed, "\(error)")
        }

        XCTAssertEqual(bed.ops, [])
        XCTAssertNil(bed.item("relay.auth"))
        XCTAssertNil(bed.item("relay.account"))
        XCTAssertNotNil(bed.item("relay.deletePending"))
    }

    /// A key with no account id registers first: the relay's `ACCOUNT_DELETED` to that is still its word on the account.
    @MainActor
    func testARegistrationOfADeletedAccountKeepsItsCause() async {
        let bed = AccountBed()
        bed.fake.failNext("register", with: .accountDeleted)

        do {
            _ = try await HostedRelayLinkOps(relay: bed.relay).accountState()
            XCTFail("expected a refusal")
        } catch {
            XCTAssertNotNil(error as? RelayRegistrationFailed, "\(error)")
            XCTAssertTrue(RelayAccountDeletion.meansDeleted(error), "\(error)")
        }
        XCTAssertTrue(bed.ops.contains("register"), "\(bed.ops)")
    }

    /// With a marker and a key, the session is built over that key (the deletion call logs in with it), but no client
    /// registers: not a new session's (a transport's start), nor a retired one's.
    @MainActor
    func testAMarkerWithAKeyBuildsButNeverRegisters() async throws {
        let bed = AccountBed()
        _ = try await bed.register()
        let key = bed.item("relay.auth")
        let old = try XCTUnwrap(try bed.relay.session()).client
        try bed.relay.setDeletionMarker(marker)
        bed.relay.reset()
        let before = bed.ops.count

        let client = try XCTUnwrap(try bed.relay.session()).client
        for registering in [client, old] {
            do {
                _ = try await registering.register()
                XCTFail("expected a refusal")
            } catch {
                XCTAssertEqual(error as? RelayRegistrationBlocked, RelayRegistrationBlocked())
            }
        }

        XCTAssertEqual(Array(bed.ops.dropFirst(before)), [])
        XCTAssertEqual(bed.item("relay.auth"), key)
    }
}
