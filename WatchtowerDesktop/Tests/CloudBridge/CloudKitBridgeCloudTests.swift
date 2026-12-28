@testable import CloudBridgeCore
import CloudKit
import XCTest

/// `CloudKitBridgeCloud` over a fake `BridgeDatabase`: preconditions and save policies, the signal and
/// empty-envelope guard, zone names and zone creation, batched delete checks, the change feed (order, no
/// asset download, a failed record failing the page) and the entitlement gate.
final class CloudKitBridgeCloudTests: XCTestCase {
    private let hub = "hub-acme"
    private var data: String { "DataZone-\(hub)" }
    private var relay: String { "RelayZone-\(hub)" }
    private let env = Data("WTE1-sealed".utf8)
    private var db: FakeDatabase!
    private var cloud: CloudKitBridgeCloud!

    override func setUp() {
        db = FakeDatabase()
        cloud = CloudKitBridgeCloud(hubID: hub, database: db) { true }
    }

    private func zoneID(_ name: String) -> CKRecordZone.ID {
        CKRecordZone.ID(zoneName: name, ownerName: CKCurrentUserDefaultName)
    }

    private func envelope(_ result: CloudWriteResult) -> Data? {
        switch result {
        case .done(let item?), .conflict(let item?): return item.envelope
        default: return nil
        }
    }

    func testPreconditionsAndSavePolicies() async throws {
        db.put(name: "taken", zone: zoneID(relay), payload: Data("phone".utf8), tag: "t-1")
        let results = try await cloud.save(zone: relay, [
            CloudWrite(name: "plain", envelope: env),
            CloudWrite(name: "fresh", envelope: env, precondition: .absent),
            CloudWrite(name: "taken", envelope: env, precondition: .absent),
            CloudWrite(name: "taken", envelope: env, precondition: .unchanged(changeTag: "t-0", systemFields: Data()))
        ])
        guard case .done(let plain) = results[0], case .done(let fresh) = results[1] else { return XCTFail("\(results)") }
        XCTAssertEqual(plain?.envelope, env)
        XCTAssertEqual(fresh?.envelope, env)
        guard case .conflict(let existing) = results[2], case .conflict(let stale) = results[3] else { return XCTFail("\(results)") }
        XCTAssertEqual(existing?.envelope, Data("phone".utf8), "expect absent conflicts with the server copy")
        XCTAssertEqual(stale?.changeTag, "t-1", "an old tag conflicts with the current copy")
        XCTAssertEqual(db.policies, [.ifServerRecordUnchanged, .allKeys], "conditional saves compare tags, unconditional ones overwrite")

        let retried = try await cloud.save(zone: relay, [
            CloudWrite(name: "taken", envelope: env, precondition: .unchanged(changeTag: "t-1", systemFields: Data()))
        ])
        guard case .done(let saved?) = retried[0] else { return XCTFail("\(retried)") }
        XCTAssertNotEqual(saved.changeTag, "t-1")
        XCTAssertEqual(db.payload(name: "taken", zone: zoneID(relay)), env)
    }

    func testSignalsAreTheOnlyEmptyRecords() async throws {
        let results = try await cloud.save(zone: data, [
            CloudWrite(name: "sig-k1", envelope: Data()),
            CloudWrite(name: "k1", envelope: Data())
        ])
        guard case .done = results[0] else { return XCTFail("\(results)") }
        XCTAssertEqual(results[1], .refused("bad_request"))
        XCTAssertEqual(db.recordType(name: "sig-k1", zone: zoneID(data)), "WatchtowerSignal")
        XCTAssertNil(db.record(name: "sig-k1", zone: zoneID(data))?.encryptedValues["payload"] as? Data, "a signal carries no payload")
        XCTAssertNil(db.record(name: "k1", zone: zoneID(data)), "an empty envelope is never saved")
    }

    func testZoneNamesAndZoneCreation() async throws {
        let recreated = Counter()
        cloud = CloudKitBridgeCloud(hubID: hub, database: db, zonesRecreated: { recreated.add() }, entitlementPresent: { true })
        do {
            _ = try await cloud.save(zone: "DataZone-other", [CloudWrite(name: "x", envelope: env)])
            XCTFail("another hub's zone was accepted")
        } catch let failure as BridgeCloudFailure {
            XCTAssertEqual(failure, .unsupportedZone)
        }
        _ = try await cloud.save(zone: data, [CloudWrite(name: "k1", envelope: env)])
        XCTAssertEqual(recreated.value, 0, "zones that exist are not news")
        db.zonesMissing = true
        _ = try await cloud.save(zone: data, [CloudWrite(name: "k2", envelope: env)])
        XCTAssertEqual(Set(db.createdZones.map(\.zoneName)), ["DataZone-\(hub)", "RelayZone-\(hub)"])
        XCTAssertNotNil(db.record(name: "k2", zone: zoneID(data)), "the save ran again once the zones existed")
        XCTAssertEqual(recreated.value, 1, "the hub hears its zones were created again (it republishes)")
        db.zonesMissing = true
        _ = try await cloud.changes(zone: relay, since: nil)
        XCTAssertEqual(recreated.value, 2, "a change feed that found the zones gone says so too")
    }

    func testConditionalDeletesReadOnceAndCompareTags() async throws {
        db.put(name: "same", zone: zoneID(relay), payload: env, tag: "t-5")
        db.put(name: "moved", zone: zoneID(relay), payload: Data("newer".utf8), tag: "t-9")
        let results = try await cloud.delete(zone: relay, [
            CloudDeletion(name: "same", precondition: .unchanged(changeTag: "t-5", systemFields: Data())),
            CloudDeletion(name: "moved", precondition: .unchanged(changeTag: "t-8", systemFields: Data())),
            CloudDeletion(name: "gone", precondition: .unchanged(changeTag: "t-1", systemFields: Data())),
            CloudDeletion(name: "whatever")
        ])
        XCTAssertEqual(db.fetches.count, 1, "one read for the whole batch")
        XCTAssertEqual(db.fetches.first?.count, 3)
        XCTAssertEqual(results[0], .done(nil))
        XCTAssertEqual(envelope(results[1]), Data("newer".utf8))
        XCTAssertEqual(results[2], .conflict(nil))
        XCTAssertEqual(results[3], .done(nil))
        XCTAssertNil(db.record(name: "same", zone: zoneID(relay)))
        XCTAssertNotNil(db.record(name: "moved", zone: zoneID(relay)), "a record rewritten since is kept")
    }

    func testChangesOrderNoAssetsAndAssetIDs() async throws {
        for name in ["c", "a", "b"] {
            db.put(name: name, zone: zoneID(relay), payload: env, tag: "t-\(name)")
        }
        db.page = FakeDatabase.Page(names: ["c", "a", "b"], failing: [], deletions: ["old"], token: Data([7]), more: true)
        let page = try await cloud.changes(zone: relay, since: nil)
        XCTAssertEqual(page.changed.map(\.name), ["a", "b", "c"], "same server time: name order")
        XCTAssertTrue(page.changed.allSatisfy(\.hasAsset), "relay records can be downloaded by name")
        XCTAssertEqual(page.deleted, ["old"])
        XCTAssertEqual(page.token, Data([7]))
        XCTAssertTrue(page.more)
        XCTAssertFalse(db.feedKeys.contains("asset"), "a change feed never downloads an asset")

        db.put(name: "s1", zone: zoneID(data), payload: env, tag: "t")
        db.page = FakeDatabase.Page(names: ["s1"], failing: [], deletions: [], token: Data([8]), more: false)
        let dataPage = try await cloud.changes(zone: data, since: Data([7]))
        XCTAssertFalse(dataPage.changed[0].hasAsset, "the hub's own data records are never downloaded")
    }

    func testAFailedRecordFailsThePage() async throws {
        db.put(name: "a", zone: zoneID(relay), payload: env, tag: "t")
        db.page = FakeDatabase.Page(names: ["a"], failing: ["b"], deletions: [], token: Data([1]), more: false)
        do {
            _ = try await cloud.changes(zone: relay, since: nil)
            XCTFail("the page passed a record that failed")
        } catch let failure as BridgeCloudFailure {
            XCTAssertEqual(failure.failureClass, "unavailable")
        }
    }

    func testDownloadFetchesTheAssetAlone() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("bt-dl-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let source = dir.appendingPathComponent("audio.sealed")
        try Data("sealed-audio".utf8).write(to: source)
        db.put(name: "recupload-u1", zone: zoneID(relay), payload: env, tag: "t", asset: source)
        let dst = dir.appendingPathComponent("out.part")
        try await cloud.downloadAsset(zone: relay, name: "recupload-u1", to: dst)
        XCTAssertEqual(try Data(contentsOf: dst), Data("sealed-audio".utf8))
        XCTAssertEqual(db.fetchKeys.last, ["asset"])
        do {
            try await cloud.downloadAsset(zone: relay, name: "missing", to: dir.appendingPathComponent("x"))
            XCTFail("a record without an asset downloaded")
        } catch let failure as BridgeCloudFailure {
            XCTAssertEqual(failure, .badRequest)
        }
    }

    func testCreatorsComeFromCloudKitAsReported() async throws {
        db.put(name: "mine", zone: zoneID(relay), payload: env, tag: "t1", creator: CKCurrentUserDefaultName)
        db.put(name: "theirs", zone: zoneID(relay), payload: env, tag: "t2", creator: "_user-b")
        db.put(name: "unknown", zone: zoneID(relay), payload: env, tag: "t3", creator: nil)
        db.page = FakeDatabase.Page(names: ["mine", "theirs", "unknown"], failing: [], deletions: [], token: Data([1]), more: false)
        let page = try await cloud.changes(zone: relay, since: nil)
        let creators = Dictionary(uniqueKeysWithValues: page.changed.map { ($0.name, $0.creator) })
        XCTAssertEqual(creators["mine"], .some("__defaultOwner__"))
        XCTAssertEqual(creators["theirs"], .some("_user-b"))
        XCTAssertEqual(creators["unknown"], .some(nil))
        let conflict = try await cloud.save(zone: relay, [CloudWrite(name: "theirs", envelope: env, precondition: .absent)])
        guard case .conflict(let copy?) = conflict[0] else { return XCTFail("\(conflict)") }
        XCTAssertEqual(copy.creator, "_user-b", "a conflict's server copy carries its creator")
    }

    func testOwnerUserFromTheContainer() async throws {
        db.owner = "_owner-acme"
        let named = try await cloud.ownerUser()
        XCTAssertEqual(named, "_owner-acme")
        db.owner = nil
        let none = try await cloud.ownerUser()
        XCTAssertEqual(none, "", "no signed-in account: empty")
    }

    func testWithoutTheEntitlementNothingIsTouched() async {
        let unsigned = CloudKitBridgeCloud(hubID: hub, database: db) { false }
        do {
            _ = try await unsigned.changes(zone: relay, since: nil)
            XCTFail("an unsigned bridge reached CloudKit")
        } catch {
            XCTAssertEqual(error as? BridgeCloudFailure, .forbidden)
        }
        XCTAssertEqual(db.calls, 0)
    }

    func testFailureClasses() {
        XCTAssertEqual(bridgeFailureClass(CKError(.requestRateLimited)), "rate_limited")
        XCTAssertEqual(bridgeFailureClass(CKError(.changeTokenExpired)), "token_expired")
        XCTAssertEqual(bridgeFailureClass(CKError(.limitExceeded)), "record_too_large")
        XCTAssertEqual(bridgeFailureClass(CKError(.quotaExceeded)), "quota")
        XCTAssertEqual(bridgeFailureClass(CKError(.permissionFailure)), "forbidden")
        XCTAssertEqual(bridgeFailureClass(CKError(.networkFailure)), "unavailable")
    }

    /// The codes that say CloudKit does not answer (and the ones the mapping does not list) keep the
    /// `unavailable` class.
    func testUnlistedCKErrorCodesStayUnavailable() {
        for code in [
            CKError.Code.internalError, .serverRejectedRequest, .partialFailure, .networkUnavailable, .networkFailure,
            .serviceUnavailable, .serverResponseLost, .accountTemporarilyUnavailable, .operationCancelled,
            .incompatibleVersion
        ] {
            XCTAssertEqual(bridgeFailureClass(CKError(code)), "unavailable", "\(code.rawValue)")
        }
    }

    /// #3866: a code about one record's asset, as that record's own result, refuses it alone (the hub stops its
    /// publish cycle at a write refused `unavailable` whole), and the log still names the code.
    func testCodesThatRefuseARecordAreBadRequest() async throws {
        for code in [CKError.Code.assetFileNotFound, .assetFileModified, .assetNotAvailable] {
            db.saveAnswers = ["k1": .failed(CKError(code))]
            db.deleteFailures = ["k1": CKError(code)]
            let saved = try await cloud.save(zone: data, [CloudWrite(name: "k1", envelope: env)])
            let deleted = try await cloud.delete(zone: data, [CloudDeletion(name: "k1")])
            XCTAssertEqual(saved, [.refused("bad_request")], "\(code.rawValue)")
            XCTAssertEqual(deleted, [.refused("bad_request")], "\(code.rawValue)")
            XCTAssertEqual(UnlistedErrors.key(CKError(code)), "\(CKError.errorDomain)/\(code.rawValue)")
        }
    }

    /// The same code as the failure of the request says nothing about a record: `unavailable`, which stops the
    /// hub's cycle, for the whole call and for the items left when an earlier request went through.
    func testAWholeCallFailureKeepsUnavailableWhateverItsCode() async throws {
        for code in [CKError.Code.assetFileNotFound, .assetFileModified, .assetNotAvailable] {
            db.saveFailure = CKError(code)
            do {
                _ = try await cloud.save(zone: data, [CloudWrite(name: "k1", envelope: env)])
                XCTFail("a failed request was answered")
            } catch {
                XCTAssertEqual(bridgeFailureClass(error), "unavailable", "\(code.rawValue)")
            }
            XCTAssertEqual(
                CloudKitBridgeCloud.partial([.done(nil), nil], after: CKError(code)), [.done(nil), .refused("unavailable")],
                "\(code.rawValue)"
            )
        }
    }

    /// The save's answers about one record: a refusal of it, a reply that is no record of the hub's, no answer.
    func testARecordRefusedAloneIsBadRequestAndAMissingAnswerIsUnavailable() async throws {
        let stray = CKRecord(recordType: "Other", recordID: CKRecord.ID(recordName: "stray", zoneID: zoneID(data)))
        db.saveAnswers = [
            "refused": .failed(CKError(.assetNotAvailable)),
            "rejected": .failed(CKError(.serverRejectedRequest)),
            "stray": .saved(DatabaseRecord(record: stray, changeTag: "t-1")),
            "silent": DatabaseSaveResult?.none
        ]
        let results = try await cloud.save(zone: data, ["refused", "stray", "rejected", "silent", "good"].map { CloudWrite(name: $0, envelope: env) })
        XCTAssertEqual(Array(results.prefix(4)), [
            .refused("bad_request"), .refused("bad_request"), .refused("unavailable"), .refused("unavailable")
        ])
        guard case .done = results[4] else { return XCTFail("\(results)") }
    }

    func testUnlistedErrorsAreCountedByDomainAndCode() {
        var unlisted = UnlistedErrors()
        for _ in 0..<3 { unlisted.add(CKError(.serverRejectedRequest)) }
        unlisted.add(CKError(.internalError))
        unlisted.add(CKError(.quotaExceeded))
        unlisted.add(BridgeCloudFailure.unavailable)
        XCTAssertEqual(unlisted.counts, [
            "\(CKError.errorDomain)/\(CKError.Code.serverRejectedRequest.rawValue)": 3,
            "\(CKError.errorDomain)/\(CKError.Code.internalError.rawValue)": 1
        ])

        var other = UnlistedErrors()
        other.add(NSError(domain: "com.example.acme", code: 7))
        XCTAssertEqual(other.counts, ["com.example.acme/7": 1])
    }

    /// #1750: retiring another spelling deletes exactly the zones and the subscription named with it — zone
    /// names are case-sensitive, so the records of the hub's own (lowercase) zones stay — and never the hub's own.
    func testRetireZonesDeletesExactlyTheOtherSpelling() async throws {
        let lower = "0a1b2c3d-4e5f-4a6b-8c7d-8e9fa0b1c2d3"
        let upper = lower.uppercased()
        let cloud = CloudKitBridgeCloud(hubID: lower, database: db) { true }
        for zone in ["DataZone-\(lower)", "RelayZone-\(lower)", "DataZone-\(upper)", "RelayZone-\(upper)"] {
            db.put(name: "k1", zone: zoneID(zone), payload: env, tag: "t-1")
        }

        try await cloud.retireZones(hubID: upper)
        XCTAssertEqual(db.deletedZones.map(\.zoneName), ["DataZone-\(upper)", "RelayZone-\(upper)"])
        XCTAssertEqual(db.deletedSubscriptions, ["watchtower-bridge-db-\(upper)"])
        XCTAssertNotNil(db.record(name: "k1", zone: zoneID("DataZone-\(lower)")), "the lowercase data zone keeps its records")
        XCTAssertNotNil(db.record(name: "k1", zone: zoneID("RelayZone-\(lower)")), "the lowercase relay zone keeps its records")
        XCTAssertNil(db.record(name: "k1", zone: zoneID("DataZone-\(upper)")))

        do {
            try await cloud.retireZones(hubID: lower)
            XCTFail("retired the hub's own zones")
        } catch {
            XCTAssertEqual(bridgeFailureClass(error), "unsupported_zone")
        }
        XCTAssertEqual(db.deletedZones.count, 2, "the hub's own zones were never asked for")
    }

    func testAZoneOrSubscriptionAlreadyGoneIsDone() {
        for code in [CKError.Code.zoneNotFound, .userDeletedZone, .unknownItem] {
            XCTAssertTrue(LiveBridgeDatabase.isGone(CKError(code)), "\(code)")
        }
        XCTAssertFalse(LiveBridgeDatabase.isGone(CKError(.networkFailure)))
        XCTAssertFalse(LiveBridgeDatabase.isGone(CKError(.notAuthenticated)))
    }
}

/// An in-memory private database: records with change tags, `.ifServerRecordUnchanged` against the save's
/// base tag, scripted change pages, and a log of every call.
final class FakeDatabase: BridgeDatabase, @unchecked Sendable {
    struct Page {
        var names: [String]
        var failing: [String]
        var deletions: [String]
        var token: Data
        var more: Bool
    }

    private let lock = NSLock()
    private var store: [CKRecord.ID: DatabaseRecord] = [:]
    private var tagCounter = 0
    private var _policies: [CKModifyRecordsOperation.RecordSavePolicy] = []
    private var _fetches: [[CKRecord.ID]] = []
    private var _fetchKeys: [[String]?] = []
    private var _feedKeys: [String] = []
    private var _createdZones: [CKRecordZone.ID] = []
    private var _calls = 0
    private var _zonesMissing = false
    private var _page: Page?
    private var _requestLimit = Int.max
    private var _tooLarge: Set<String> = []
    private var _saveFailure: CKError?
    private var _saveFailureAfter = 0
    private var _passedSaves = 0
    private var _saveSizes: [Int] = []
    private var _saveAnswers: [String: DatabaseSaveResult?] = [:]
    private var _deleteSizes: [Int] = []
    private var _deleteFailures: [String: CKError] = [:]

    var policies: [CKModifyRecordsOperation.RecordSavePolicy] { lock.withLock { _policies } }
    var fetches: [[CKRecord.ID]] { lock.withLock { _fetches } }
    var fetchKeys: [[String]?] { lock.withLock { _fetchKeys } }
    var feedKeys: [String] { lock.withLock { _feedKeys } }
    var createdZones: [CKRecordZone.ID] { lock.withLock { _createdZones } }
    var calls: Int { lock.withLock { _calls } }
    var zonesMissing: Bool {
        get { lock.withLock { _zonesMissing } }
        set { lock.withLock { _zonesMissing = newValue } }
    }
    var page: Page? {
        get { lock.withLock { _page } }
        set { lock.withLock { _page = newValue } }
    }
    /// A modify request of more records than this throws `.limitExceeded` as a whole.
    var requestLimit: Int {
        get { lock.withLock { _requestLimit } }
        set { lock.withLock { _requestLimit = newValue } }
    }
    /// Names that make any modify request carrying them throw `.limitExceeded`, even alone.
    var tooLarge: Set<String> {
        get { lock.withLock { _tooLarge } }
        set { lock.withLock { _tooLarge = newValue } }
    }
    /// Thrown by every save request (after the limit check) once `saveFailureAfter` requests have passed it.
    var saveFailure: CKError? {
        get { lock.withLock { _saveFailure } }
        set { lock.withLock { _saveFailure = newValue } }
    }
    var saveFailureAfter: Int {
        get { lock.withLock { _saveFailureAfter } }
        set { lock.withLock { _saveFailureAfter = newValue } }
    }
    /// Answers a save gives for these names instead of storing them; nil leaves the name out of the answer.
    var saveAnswers: [String: DatabaseSaveResult?] {
        get { lock.withLock { _saveAnswers } }
        set { lock.withLock { _saveAnswers = newValue } }
    }
    /// Names whose deletion fails alone, with its error.
    var deleteFailures: [String: CKError] {
        get { lock.withLock { _deleteFailures } }
        set { lock.withLock { _deleteFailures = newValue } }
    }
    /// Records per save / delete request, in call order (refused requests included).
    var saveSizes: [Int] { lock.withLock { _saveSizes } }
    var deleteSizes: [Int] { lock.withLock { _deleteSizes } }

    private var _owner: String?
    var owner: String? {
        get { lock.withLock { _owner } }
        set { lock.withLock { _owner = newValue } }
    }

    func ownerUserRecordName() async throws -> String? {
        lock.withLock {
            _calls += 1
            return _owner
        }
    }

    func put(name: String, zone: CKRecordZone.ID, payload: Data, tag: String, asset: URL? = nil, creator: String? = nil) {
        let ck = CKRecord(recordType: "WatchtowerEnvelope", recordID: CKRecord.ID(recordName: name, zoneID: zone))
        ck.encryptedValues["payload"] = payload
        ck["kind"] = "wt"
        if let asset { ck["asset"] = CKAsset(fileURL: asset) }
        lock.withLock { store[ck.recordID] = DatabaseRecord(record: ck, changeTag: tag, creator: creator) }
    }

    func record(name: String, zone: CKRecordZone.ID) -> CKRecord? {
        lock.withLock { store[CKRecord.ID(recordName: name, zoneID: zone)]?.record }
    }

    func recordType(name: String, zone: CKRecordZone.ID) -> String? { record(name: name, zone: zone)?.recordType }

    func payload(name: String, zone: CKRecordZone.ID) -> Data? {
        record(name: name, zone: zone)?.encryptedValues["payload"] as? Data
    }

    private func zoneGate() throws {
        if _zonesMissing { throw CKError(.zoneNotFound) }
    }

    private func limitGate(_ ids: [CKRecord.ID]) throws {
        if ids.count > _requestLimit || ids.contains(where: { _tooLarge.contains($0.recordName) }) {
            throw CKError(.limitExceeded)
        }
    }

    func save(_ saves: [DatabaseSave], policy: CKModifyRecordsOperation.RecordSavePolicy) async throws -> [CKRecord.ID: DatabaseSaveResult] {
        try lock.withLock {
            _calls += 1
            _saveSizes.append(saves.count)
            try zoneGate()
            try limitGate(saves.map(\.record.recordID))
            if let failure = _saveFailure, _passedSaves >= _saveFailureAfter { throw failure }
            _passedSaves += 1
            _policies.append(policy)
            var out: [CKRecord.ID: DatabaseSaveResult] = [:]
            for save in saves {
                let id = save.record.recordID
                if let answer = _saveAnswers[id.recordName] {
                    out[id] = answer
                    continue
                }
                let current = store[id]
                if policy == .ifServerRecordUnchanged, save.baseTag != current?.changeTag {
                    out[id] = .changed(current)
                    continue
                }
                tagCounter += 1
                let stored = DatabaseRecord(record: save.record, changeTag: "s-\(tagCounter)")
                store[id] = stored
                out[id] = .saved(stored)
            }
            return out
        }
    }

    func delete(_ ids: [CKRecord.ID]) async throws -> [CKRecord.ID: Result<Void, any Error>] {
        try lock.withLock {
            _calls += 1
            _deleteSizes.append(ids.count)
            try limitGate(ids)
            var out: [CKRecord.ID: Result<Void, any Error>] = [:]
            for id in ids {
                if let failure = _deleteFailures[id.recordName] {
                    out[id] = .failure(failure)
                    continue
                }
                store[id] = nil
                out[id] = .success(())
            }
            return out
        }
    }

    func records(_ ids: [CKRecord.ID], desiredKeys: [String]?) async throws -> [CKRecord.ID: DatabaseRecord] {
        lock.withLock {
            _calls += 1
            _fetches.append(ids)
            _fetchKeys.append(desiredKeys)
            return store.filter { ids.contains($0.key) }
        }
    }

    func zoneChanges(_ zone: CKRecordZone.ID, since token: Data?, desiredKeys: [String], limit: Int) async throws -> DatabaseChanges {
        try lock.withLock {
            _calls += 1
            try zoneGate()
            _feedKeys = desiredKeys
            let page = _page ?? Page(names: [], failing: [], deletions: [], token: Data(), more: false)
            var mods: [(id: CKRecord.ID, result: Result<DatabaseRecord, any Error>)] = []
            for name in page.names {
                let id = CKRecord.ID(recordName: name, zoneID: zone)
                if let record = store[id] { mods.append((id, .success(record))) }
            }
            for name in page.failing {
                mods.append((CKRecord.ID(recordName: name, zoneID: zone), .failure(CKError(.networkFailure))))
            }
            return DatabaseChanges(modifications: mods, deletions: page.deletions, token: page.token, more: page.more)
        }
    }

    func saveZones(_ ids: [CKRecordZone.ID]) async throws {
        lock.withLock {
            _calls += 1
            _createdZones += ids
            _zonesMissing = false
        }
    }

    private var _deletedZones: [CKRecordZone.ID] = []
    private var _deletedSubscriptions: [CKSubscription.ID] = []
    var deletedZones: [CKRecordZone.ID] { lock.withLock { _deletedZones } }
    var deletedSubscriptions: [CKSubscription.ID] { lock.withLock { _deletedSubscriptions } }

    func deleteZones(_ ids: [CKRecordZone.ID]) async throws {
        lock.withLock {
            _calls += 1
            _deletedZones += ids
            store = store.filter { !ids.contains($0.key.zoneID) }
        }
    }

    func deleteSubscription(_ id: CKSubscription.ID) async throws {
        lock.withLock {
            _calls += 1
            _deletedSubscriptions.append(id)
        }
    }
}

/// Counts calls from any thread.
private final class Counter: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0

    var value: Int { lock.withLock { count } }

    func add() { lock.withLock { count += 1 } }
}
