import CryptoKit
import Foundation
import WatchtowerHostedRelay
import WatchtowerHostedRelayTesting
import WatchtowerRelayProto
import WatchtowerSync
import XCTest

/// The relay's "Attestation scenarios for the Swift client" (`sim/README.md`),
/// one per row of the client failure-path table in `proto/README.md`, at the
/// client's level: what goes over the wire and what the caller sees.
final class HostedRelayAttestationTests: XCTestCase {
    private func json(_ data: Data) throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private enum Kind: Equatable {
        case none, appAttest, assertion
    }

    private func kinds(_ harness: RelayClientHarness) -> [Kind] {
        harness.http.requests("login").map { recorded in
            switch recorded.request.login.attestation.kind {
            case .appAttest: return .appAttest
            case .appAttestAssertion: return .assertion
            case nil: return .none
            }
        }
    }

    func testAttestUnsupportedRefusesBeforeAnyRequest() async throws {
        let harness = try RelayClientHarness()
        harness.fake.isSupported = false
        await assertRelayError(.attestation(.notSupported)) { _ = try await harness.client.register() }
        await assertRelayError(.attestation(.notSupported)) { try await harness.client.login() }
        await assertRelayError(.attestation(.notSupported)) {
            _ = try await harness.client.perform(RelayClientHarness.removeSlot)
        }
        XCTAssertEqual(harness.http.ops, [])
        XCTAssertEqual(harness.fake.calls, [])
    }

    func testGenerateKeyFailsBacksOff() async throws {
        let harness = try RelayClientHarness(storedKey: false)
        harness.fake.script(.generateKey, failures: [.other("dc_0"), .serverUnavailable])
        await assertRelayError(.attestation(.retryLater(after: .seconds(1)))) { _ = try await harness.client.register() }
        await assertRelayError(.attestation(.retryLater(after: .seconds(2)))) { _ = try await harness.client.register() }
        // No register goes out without an attestation; the caller owns the retry (CloudKit meanwhile).
        XCTAssertEqual(harness.http.ops, ["challenge", "challenge"])
        XCTAssertEqual(harness.clock.sleeps, [])

        _ = try await harness.client.register()
        XCTAssertEqual(harness.http.ops, ["challenge", "challenge", "challenge", "register"])
        XCTAssertEqual(harness.fake.calls, ["generateKey", "generateKey", "generateKey", "attestKey"])
    }

    func testAttestKeyServerUnavailableRetriesSameKey() async throws {
        let harness = try RelayClientHarness(storedKey: false)
        harness.fake.script(.attestKey, failures: [.serverUnavailable])
        await assertRelayError(.attestation(.retryLater(after: .seconds(1)))) { _ = try await harness.client.register() }
        let firstKeyStored = await harness.keys.keyID()
        let firstKey = try XCTUnwrap(firstKeyStored)

        _ = try await harness.client.register()
        XCTAssertEqual(harness.fake.calls, ["generateKey", "attestKey", "attestKey"])
        let register = try XCTUnwrap(harness.http.requests("register").last).request.register
        XCTAssertEqual(register.attestation.appAttest.keyID, Data(base64Encoded: firstKey))
    }

    func testInvalidKeyRegeneratesAndAttests() async throws {
        let harness = try RelayClientHarness()
        let oldKeyStored = await harness.keys.keyID()
        let oldKey = try XCTUnwrap(oldKeyStored)
        harness.fake.script(.generateAssertion, failures: [.invalidKey])
        try await harness.client.login()

        XCTAssertEqual(harness.fake.calls, ["generateAssertion", "generateKey", "attestKey"])
        XCTAssertEqual(kinds(harness), [.appAttest])
        let login = try XCTUnwrap(harness.http.requests("login").first).request.login
        XCTAssertNotEqual(login.attestation.appAttest.keyID, Data(base64Encoded: oldKey))
        let object = try json(login.attestation.appAttest.attestationObject)
        let hash = RelayAuthMessages.loginClientDataHash(nonce: ScriptedRelayHTTP.nonce, deviceID: harness.client.deviceID, origin: harness.origin)
        XCTAssertEqual(object["client_data_hash"] as? String, hash.base64EncodedString())
    }

    func testAssertionFailsRetriesLogin() async throws {
        let harness = try RelayClientHarness()
        try await harness.client.login()
        let first = try XCTUnwrap(harness.http.requests("login").first).request.login
        let hash = RelayAuthMessages.loginClientDataHash(nonce: ScriptedRelayHTTP.nonce, deviceID: harness.client.deviceID, origin: harness.origin)
        let assertion = try json(first.attestation.appAttestAssertion.assertion)
        XCTAssertEqual(assertion["client_data_hash"] as? String, hash.base64EncodedString())
        let message = RelayAuthMessages.loginMessage(nonce: ScriptedRelayHTTP.nonce, deviceID: harness.client.deviceID, origin: harness.origin)
        let key = try Curve25519.Signing.PublicKey(rawRepresentation: harness.signer.publicKey)
        XCTAssertTrue(key.isValidSignature(first.signature, for: message))

        // A transient assertion failure: retry later, no login request sent.
        harness.fake.script(.generateAssertion, failures: [.other("dc_0"), .other("dc_0")])
        await assertRelayError(.attestation(.retryLater(after: .seconds(1)))) { try await harness.client.login() }
        XCTAssertEqual(harness.http.requests("login").count, 1)

        // The session in hand keeps serving ops ...
        _ = try await harness.client.perform(RelayClientHarness.removeSlot)
        XCTAssertEqual(harness.http.requests("removeSlot").last?.headers["Authorization"], "Bearer token-1")

        // ... until the relay refuses it: then the relogin's assertion failure is returned.
        harness.http.script("removeSlot", [.error(.unauthenticated, status: 401)])
        await assertRelayError(.attestation(.retryLater(after: .seconds(2)))) {
            _ = try await harness.client.perform(RelayClientHarness.removeSlot)
        }
        XCTAssertEqual(harness.http.requests("login").count, 1)
        XCTAssertEqual(harness.clock.sleeps, [])
    }

    func testAttestationFailedOnLoginReattestsOnce() async throws {
        // ATTESTATION_FAILED on an assertion: one login with a fresh app_attest, and it works.
        let recovering = try RelayClientHarness()
        recovering.http.script("login", [.error(.attestationFailed)])
        try await recovering.client.login()
        XCTAssertEqual(kinds(recovering), [.assertion, .appAttest])

        // Refused again: "update the app", never a loop.
        let harness = try RelayClientHarness()
        harness.http.script("login", Array(repeating: .error(.attestationFailed), count: 5))
        await assertRelayError(.attestation(.updateRequired)) { try await harness.client.login() }
        XCTAssertEqual(kinds(harness), [.assertion, .appAttest])

        // The next login asserts with the new key; serverRefusedAssertion() says no → update.
        await assertRelayError(.attestation(.updateRequired)) {
            _ = try await harness.client.perform(RelayClientHarness.removeSlot)
        }
        XCTAssertEqual(kinds(harness), [.assertion, .appAttest, .assertion])
        XCTAssertEqual(harness.http.requests("removeSlot").count, 0)
        XCTAssertEqual(harness.clock.sleeps, [])
    }

    func testAttestationRequiredShowsUpdate() async throws {
        let harness = try RelayClientHarness()
        harness.http.script("login", [.error(.attestationRequired)])
        await assertRelayError(.attestation(.updateRequired)) {
            _ = try await harness.client.perform(RelayClientHarness.removeSlot)
        }
        XCTAssertEqual(harness.http.ops, ["challenge", "login"])

        let registering = try RelayClientHarness(storedKey: false)
        registering.http.script("register", [.error(.attestationRequired)])
        await assertRelayError(.attestation(.updateRequired)) { _ = try await registering.client.register() }
        XCTAssertEqual(registering.http.ops, ["challenge", "register"])
        XCTAssertEqual(harness.clock.sleeps + registering.clock.sleeps, [])
    }

    func testRegisterSendsPurposeRegisterAndSignature() async throws {
        let harness = try RelayClientHarness(storedKey: false)
        _ = try await harness.client.register()

        XCTAssertEqual(harness.http.ops, ["challenge", "register"])
        XCTAssertEqual(try XCTUnwrap(harness.http.requests.first).request.challenge.purpose, .register)
        let register = try XCTUnwrap(harness.http.requests.last).request.register
        XCTAssertEqual(register.deviceKind, .phone)
        XCTAssertEqual(register.authPub, harness.signer.publicKey)
        XCTAssertEqual(register.nonce, ScriptedRelayHTTP.nonce)

        let hash = RelayAuthMessages.registerClientDataHash(nonce: ScriptedRelayHTTP.nonce, authPub: harness.signer.publicKey, origin: harness.origin)
        let storedKeyStored = await harness.keys.keyID()
        let storedKey = try XCTUnwrap(storedKeyStored)
        XCTAssertEqual(register.attestation.appAttest.keyID, Data(base64Encoded: storedKey))
        let object = try json(register.attestation.appAttest.attestationObject)
        XCTAssertEqual(object["client_data_hash"] as? String, hash.base64EncodedString())
        let key = try Curve25519.Signing.PublicKey(rawRepresentation: register.authPub)
        XCTAssertTrue(key.isValidSignature(register.signature, for: hash))
    }

    /// #3529: the answer to a register is lost after Apple attested the key. Apple attests a key once, so the next register
    /// goes out with a new one instead of failing on the old key for good.
    func testARegisterLostAfterTheAttestationSucceedsWithANewKey() async throws {
        let harness = try RelayClientHarness(storedKey: false)
        harness.http.script("register", [.error(.unspecified)])
        await assertRelayError(.server(code: .unspecified, retryAfter: nil)) { _ = try await harness.client.register() }

        _ = try await harness.client.register()

        XCTAssertEqual(harness.fake.calls, ["generateKey", "attestKey", "attestKey", "generateKey", "attestKey"])
        let sent = harness.http.requests("register").map(\.request.register.attestation.appAttest.keyID)
        XCTAssertEqual(Set(sent).count, 2, "each register carries its own key")
        let stored = await harness.keys.keyID()
        XCTAssertEqual(sent.last, Data(base64Encoded: try XCTUnwrap(stored)))
    }

    /// A phone's identity with an account id an earlier process stored.
    private func storedIdentity() throws -> (identity: KeychainRelayIdentity, origin: RelayOrigin, id: UUID) {
        let identity = KeychainRelayIdentity(backend: InMemoryKeychainBackend(), group: nil)
        let origin = try RelayOrigin(RelayClientHarness.originString)
        return (identity, origin, try identity.keepAccountID(UUID(), origin: origin))
    }

    /// #3529: a relaunch with a stored account id registers nothing, so the working App Attest key stays.
    func testAStoredAccountIDRegistersNothingAndKeepsTheKey() async throws {
        let stored = try storedIdentity()
        let harness = try RelayClientHarness(storedAccountID: stored.identity.storedAccountID(origin: stored.origin))
        let key = await harness.keys.keyID()

        let first = try await harness.client.registerIfNeeded()

        XCTAssertEqual(first.accountID, stored.id.uuidString.lowercased())
        XCTAssertFalse(first.contacted)
        XCTAssertEqual(harness.http.ops, [])
        XCTAssertEqual(harness.fake.calls, [])
        let kept = await harness.keys.keyID()
        XCTAssertEqual(kept, key)
    }

    /// A stored id that cannot be read or removed (a locked Keychain) is not "none": no register goes out.
    func testALockedStoredAccountIDRegistersNothing() async throws {
        let locked = RelayStoredAccountID(read: { throw KeyStoreError.locked }, forget: { throw KeyStoreError.locked })
        let harness = try RelayClientHarness(storedAccountID: locked)
        do {
            _ = try await harness.client.registerIfNeeded()
            XCTFail("a locked Keychain must throw")
        } catch {
            XCTAssertEqual(error as? KeyStoreError, .locked)
        }
        XCTAssertEqual(harness.http.ops, [])

        harness.http.script("challenge", [.error(.unauthenticated)])
        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await harness.client.login() }
        XCTAssertEqual(harness.http.ops, ["challenge"])
        XCTAssertEqual(harness.fake.calls, [])
    }

    /// The relay lost a phone whose account id is stored: the login registers it and goes on, and the new account id
    /// replaces the old one, so a purchase is made for the account the relay knows.
    func testAnUnknownPhoneRegistersAndTakesTheNewAccountID() async throws {
        let stored = try storedIdentity()
        let harness = try RelayClientHarness(storedAccountID: stored.identity.storedAccountID(origin: stored.origin))
        let account = HostedRelayAccount(session: HostedRelaySession(client: harness.client), identity: stored.identity)
        _ = try await harness.client.registerIfNeeded()
        harness.http.script("challenge", [.error(.unauthenticated)])
        let fresh = UUID()
        var registered = Relay_V1_Response()
        registered.registered.deviceID = harness.client.deviceID
        registered.registered.accountID = fresh.uuidString.lowercased()
        harness.http.script("register", [.ok(registered)])

        try await harness.client.login()

        XCTAssertEqual(harness.http.ops, ["challenge", "challenge", "register", "challenge", "login"])
        let now = try await account.accountID()
        XCTAssertEqual(now, fresh)
        XCTAssertEqual(try stored.identity.accountID(origin: stored.origin), now)
        XCTAssertEqual(harness.http.requests("register").count, 1)
    }

    /// The register of an unknown phone fails half-way: the old id is gone, so the next use registers again, in this
    /// process or the next.
    func testAFailedRegisterOfAnUnknownPhoneIsTriedAgain() async throws {
        let stored = try storedIdentity()
        let harness = try RelayClientHarness(storedAccountID: stored.identity.storedAccountID(origin: stored.origin))
        harness.http.script("challenge", [.error(.unauthenticated)])
        harness.http.script("register", [.failure(HostedRelayError.unreachable)])

        await assertRelayError(.unreachable) { try await harness.client.login() }
        XCTAssertNil(try stored.identity.accountID(origin: stored.origin))

        let again = try await harness.client.registerIfNeeded()
        XCTAssertTrue(again.contacted)
        XCTAssertNotEqual(UUID(uuidString: again.accountID), stored.id)
        try await harness.client.login()
    }

    /// A relay that refuses the login right after the register is not asked in a loop.
    func testALoginRefusedAfterTheRegisterIsFinal() async throws {
        let stored = try storedIdentity()
        let harness = try RelayClientHarness(storedAccountID: stored.identity.storedAccountID(origin: stored.origin))
        var nonce = Relay_V1_Response()
        nonce.challenge.nonce = Data(repeating: 1, count: 32)
        harness.http.script("challenge", [.error(.unauthenticated), .ok(nonce), .error(.unauthenticated)])
        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await harness.client.login() }
        XCTAssertEqual(harness.http.ops, ["challenge", "challenge", "register", "challenge"])
    }

    /// The login's own refusal (a nonce that expired while the app was suspended) is no unknown phone: the id and the key stay.
    func testARefusedNonceRegistersNothing() async throws {
        let stored = try storedIdentity()
        let harness = try RelayClientHarness(storedAccountID: stored.identity.storedAccountID(origin: stored.origin))
        harness.http.script("login", [.error(.unauthenticated)])
        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await harness.client.login() }
        XCTAssertEqual(harness.http.ops, ["challenge", "login"])
        XCTAssertEqual(try stored.identity.accountID(origin: stored.origin), stored.id)
    }

    /// While a deletion blocks registering, the stored id opens no transport and an unknown phone stays unknown, its id
    /// kept: the deletion reads that answer.
    func testABlockedPhoneWithAStoredIDNeverRegisters() async throws {
        let stored = try storedIdentity()
        let harness = try RelayClientHarness(
            registrationBlocked: { true }, storedAccountID: stored.identity.storedAccountID(origin: stored.origin))
        do {
            _ = try await harness.client.registerIfNeeded()
            XCTFail("expected a refusal")
        } catch {
            XCTAssertEqual(error as? RelayRegistrationBlocked, RelayRegistrationBlocked())
        }
        harness.http.script("challenge", [.error(.unauthenticated)])
        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await harness.client.login() }
        XCTAssertEqual(harness.http.ops, ["challenge"])
        XCTAssertEqual(try stored.identity.accountID(origin: stored.origin), stored.id)
    }

    /// Another relay's id is not this relay's to remove, and a retired identity removes nothing.
    func testForgettingAnAccountIDKeepsWhatIsNotItsOwn() throws {
        let stored = try storedIdentity()
        try stored.identity.forgetAccountID(origin: RelayOrigin("https://other.example.com"))
        XCTAssertEqual(try stored.identity.accountID(origin: stored.origin), stored.id)
        stored.identity.retire()
        XCTAssertThrowsError(try stored.identity.forgetAccountID(origin: stored.origin))
        XCTAssertEqual(try stored.identity.accountID(origin: stored.origin), stored.id)
    }

    func testAttestationFailedOnRegisterShowsUpdate() async throws {
        // A register always carries a fresh attestation: a refusal is "update the app", no retry.
        let harness = try RelayClientHarness(storedKey: false)
        harness.http.script("register", [.error(.attestationFailed)])
        await assertRelayError(.attestation(.updateRequired)) { _ = try await harness.client.register() }
        XCTAssertEqual(harness.http.ops, ["challenge", "register"])
        XCTAssertEqual(harness.clock.sleeps, [])
    }
}
