import Foundation
@testable import WatchtowerCore
import XCTest

/// The Swift port of `notify.Resolve` and the catalog, pinned against the Go
/// package's shared files (`internal/notify/testdata`): the vectors both
/// sides run, and the catalog Go writes from its own table.
final class NotificationRuleTests: XCTestCase {
    // MARK: - Shared vectors

    /// NOTIFY-04: the Swift rule answers every shared vector as Go does.
    func testNotify04_RuleMatchesEveryVector() throws {
        let cases = try Self.loadVectors()
        XCTAssertGreaterThanOrEqual(cases.count, 30, "the shared file must carry at least 30 vectors")
        var seen = Set<String>()
        for vector in cases {
            XCTAssertFalse(vector.name.isEmpty, "a vector has no name")
            XCTAssertTrue(seen.insert(vector.name).inserted, "vector \(vector.name) is duplicated")
            let device = try XCTUnwrap(NotificationDevice(rawValue: vector.device), "\(vector.name): device \(vector.device)")
            let want = try XCTUnwrap(NotificationReason(rawValue: vector.want.reason), "\(vector.name): reason \(vector.want.reason)")
            let (calendar, now) = try Self.vectorNow(vector.now, name: vector.name)
            var routes: [String: NotificationRoute] = [:]
            for row in vector.routes {
                routes[row.kindID] = NotificationRoute(mac: row.mac, phone: row.phone)
            }
            let got = NotificationRule.resolve(
                kindID: vector.kind, device: device, now: now, calendar: calendar,
                settings: vector.settings.snapshot, routes: routes
            )
            XCTAssertEqual(got, NotificationDecision(deliver: vector.want.deliver, reason: want),
                           "\(vector.name): resolve(\(vector.kind), \(vector.device), \(vector.now))")
        }
    }

    /// Quiet hours read the minute of day in the calendar's own time zone,
    /// not in UTC or the process zone.
    func testQuietHoursUseTheCalendarTimeZone() throws {
        var settings = NotificationSettingsSnapshot.defaults
        settings.quietEnabled = true // 22:00–08:00
        let instant = try XCTUnwrap(ISO8601DateFormatter().date(from: "2026-01-15T21:30:00Z"))
        var plusTwo = Calendar(identifier: .gregorian)
        plusTwo.timeZone = try XCTUnwrap(TimeZone(secondsFromGMT: 2 * 3600)) // 23:30 there
        var minusTwo = Calendar(identifier: .gregorian)
        minusTwo.timeZone = try XCTUnwrap(TimeZone(secondsFromGMT: -2 * 3600)) // 19:30 there

        let quiet = NotificationRule.resolve(kindID: "briefing.ready", device: .mac, now: instant,
                                             calendar: plusTwo, settings: settings, routes: [:])
        let open = NotificationRule.resolve(kindID: "briefing.ready", device: .mac, now: instant,
                                            calendar: minusTwo, settings: settings, routes: [:])
        XCTAssertEqual(quiet, NotificationDecision(deliver: false, reason: .quiet))
        XCTAssertEqual(open, NotificationDecision(deliver: true, reason: .ok))
    }

    // MARK: - Catalog

    /// The Swift catalog equals Go's (`catalog.json`): categories in order
    /// with their titles, and every kind in order with its category,
    /// capabilities, defaults, lock and hub-native flag.
    func testCatalogMatchesGo() throws {
        let catalog = try Self.loadCatalog()

        XCTAssertEqual(catalog.categories.map(\.id), NotificationKindCategory.allCases.map(\.rawValue))
        for entry in catalog.categories {
            let category = try XCTUnwrap(NotificationKindCategory(rawValue: entry.id))
            XCTAssertEqual(category.title, entry.title, "category \(entry.id) title")
        }

        XCTAssertEqual(catalog.kinds.count, 23)
        XCTAssertEqual(catalog.kinds.map(\.id), NotificationKind.allCases.map(\.rawValue), "ids and order")
        for entry in catalog.kinds {
            let kind = try XCTUnwrap(NotificationKind(rawValue: entry.id))
            let want = NotificationKindInfo(
                category: try XCTUnwrap(NotificationKindCategory(rawValue: entry.category), "\(entry.id) category"),
                macCapable: entry.macCapable, phoneCapable: entry.phoneCapable,
                defaultMac: entry.defaultMac, defaultPhone: entry.defaultPhone,
                lockedMac: entry.lockedMac, hubNative: entry.hubNative
            )
            XCTAssertEqual(kind.info, want, "kind \(entry.id)")
        }
    }

    /// Each case is the camelCase of its id without the dot.
    func testCaseNamesAreTheCamelCaseOfTheirIDs() {
        for kind in NotificationKind.allCases {
            let parts = kind.rawValue.split { $0 == "." || $0 == "_" }.map(String.init)
            let camel = parts.enumerated().map { $0.offset == 0 ? $0.element : $0.element.capitalized }.joined()
            XCTAssertEqual(String(describing: kind), camel)
        }
    }

    /// An unknown kind is not_capable on both devices; a pause wins over it,
    /// as the pause check runs first.
    func testUnknownKind() {
        let unknown = NotificationRule.resolve(kindID: "x.unknown", device: .phone, now: Date(),
                                               calendar: .current, settings: .defaults, routes: [:])
        XCTAssertEqual(unknown, NotificationDecision(deliver: false, reason: .notCapable))
        var paused = NotificationSettingsSnapshot.defaults
        paused.pausedPhone = true
        let pausedUnknown = NotificationRule.resolve(kindID: "x.unknown", device: .phone, now: Date(),
                                                     calendar: .current, settings: paused, routes: [:])
        XCTAssertEqual(pausedUnknown, NotificationDecision(deliver: false, reason: .paused))
    }

    /// The settings defaults are the Go `DefaultSettings`.
    func testSettingsDefaults() {
        let defaults = NotificationSettingsSnapshot.defaults
        XCTAssertFalse(defaults.pausedMac)
        XCTAssertFalse(defaults.pausedPhone)
        XCTAssertFalse(defaults.quietEnabled)
        XCTAssertEqual(defaults.quietStartMin, 1320)
        XCTAssertEqual(defaults.quietEndMin, 480)
        XCTAssertEqual(defaults.phoneMode, "away")
        XCTAssertEqual(defaults.reminderMinutes, 5)
        XCTAssertNil(defaults.importedAt)
    }

    // MARK: - Strict loading

    /// The loaders refuse an unknown key, so a typo in the shared file
    /// cannot leave a field at its default and still pass.
    func testVectorLoaderRefusesUnknownKeys() {
        let typo = #"{"about":"x","cases":[{"name":"a","kind":"agent.ask","device":"mac","now":"12:00","#
            + #""settings":{"paused_mac ":true},"routes":[],"want":{"deliver":true,"reason":"ok"}}]}"#
        XCTAssertThrowsError(try Self.decodeVectors(Data(typo.utf8)))
        let extraTop = #"{"about":"x","cases":[],"comment":"y"}"#
        XCTAssertThrowsError(try Self.decodeVectors(Data(extraTop.utf8)))
        let ok = #"{"about":"x","cases":[{"name":"a","kind":"agent.ask","device":"mac","now":"12:00","#
            + #""settings":{},"routes":[{"kind_id":"agent.ask","mac":true,"phone":false}],"#
            + #""want":{"deliver":true,"reason":"ok"}}]}"#
        XCTAssertNoThrow(try Self.decodeVectors(Data(ok.utf8)))
    }

    func testVectorNowIsStrictHHMM() {
        for bad in ["9:00", "09:0", "24:00", "12:60", "12:00:00", " 12:00", "ab:cd", "-1:00", "+1:00"] {
            XCTAssertThrowsError(try Self.vectorNow(bad, name: "t"), bad)
        }
        XCTAssertNoThrow(try Self.vectorNow("00:00", name: "t"))
        XCTAssertNoThrow(try Self.vectorNow("23:59", name: "t"))
    }
}

// MARK: - Fixture decoding

extension NotificationRuleTests {
    struct LoadError: Error, CustomStringConvertible {
        let description: String
    }

    struct VectorFile: Decodable {
        let cases: [VectorCase]
    }

    struct VectorCase: Decodable {
        let name: String
        let kind: String
        let device: String
        let now: String
        let settings: VectorSettings
        let routes: [VectorRoute]
        let want: VectorWant
    }

    /// A vector's settings: the defaults with the fields the case names.
    struct VectorSettings: Decodable {
        let snapshot: NotificationSettingsSnapshot

        enum CodingKeys: String, CodingKey {
            case pausedMac = "paused_mac", pausedPhone = "paused_phone", quietEnabled = "quiet_enabled"
            case quietStartMin = "quiet_start_min", quietEndMin = "quiet_end_min"
            case phoneMode = "phone_mode", reminderMinutes = "reminder_minutes"
        }

        init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            var settings = NotificationSettingsSnapshot.defaults
            func set<T: Decodable>(_ key: CodingKeys, _ path: WritableKeyPath<NotificationSettingsSnapshot, T>) throws {
                if let value = try container.decodeIfPresent(T.self, forKey: key) { settings[keyPath: path] = value }
            }
            try set(.pausedMac, \.pausedMac)
            try set(.pausedPhone, \.pausedPhone)
            try set(.quietEnabled, \.quietEnabled)
            try set(.quietStartMin, \.quietStartMin)
            try set(.quietEndMin, \.quietEndMin)
            try set(.phoneMode, \.phoneMode)
            try set(.reminderMinutes, \.reminderMinutes)
            snapshot = settings
        }
    }

    struct VectorRoute: Decodable {
        let kindID: String
        let mac: Bool
        let phone: Bool

        enum CodingKeys: String, CodingKey {
            case kindID = "kind_id", mac, phone
        }
    }

    struct VectorWant: Decodable {
        let deliver: Bool
        let reason: String
    }

    struct CatalogFile: Decodable {
        let categories: [CatalogCategory]
        let kinds: [CatalogKind]
    }

    struct CatalogCategory: Decodable {
        let id: String
        let title: String
    }

    struct CatalogKind: Decodable {
        let id: String
        let category: String
        let title: String
        let caption: String
        let macCapable: Bool
        let phoneCapable: Bool
        let defaultMac: Bool
        let defaultPhone: Bool
        let lockedMac: Bool
        let hubNative: Bool

        enum CodingKeys: String, CodingKey {
            case id, category, title, caption
            case macCapable = "mac_capable", phoneCapable = "phone_capable"
            case defaultMac = "default_mac", defaultPhone = "default_phone"
            case lockedMac = "locked_mac", hubNative = "hub_native"
        }
    }

    static var notifyTestdata: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/notify/testdata")
    }

    static func loadVectors() throws -> [VectorCase] {
        try decodeVectors(Data(contentsOf: notifyTestdata.appendingPathComponent("resolve_vectors.json")))
    }

    static func loadCatalog() throws -> CatalogFile {
        let data = try Data(contentsOf: notifyTestdata.appendingPathComponent("catalog.json"))
        let root = try object(JSONSerialization.jsonObject(with: data), at: "catalog")
        try requireKeys(root, allowed: ["categories", "kinds"], at: "catalog")
        for (index, entry) in try array(root["categories"], at: "categories").enumerated() {
            try requireKeys(object(entry, at: "categories[\(index)]"), allowed: ["id", "title"], at: "categories[\(index)]")
        }
        let kindKeys: Set<String> = ["id", "category", "title", "caption", "mac_capable", "phone_capable",
                                     "default_mac", "default_phone", "locked_mac", "hub_native"]
        for (index, entry) in try array(root["kinds"], at: "kinds").enumerated() {
            try requireKeys(object(entry, at: "kinds[\(index)]"), allowed: kindKeys, at: "kinds[\(index)]")
        }
        return try JSONDecoder().decode(CatalogFile.self, from: data)
    }

    /// Decodes the vectors file, refusing any key the Go loader does not
    /// know (the top level may carry `about`).
    static func decodeVectors(_ data: Data) throws -> [VectorCase] {
        let root = try object(JSONSerialization.jsonObject(with: data), at: "vectors")
        try requireKeys(root, allowed: ["about", "cases"], at: "vectors")
        let settingsKeys: Set<String> = ["paused_mac", "paused_phone", "quiet_enabled", "quiet_start_min",
                                         "quiet_end_min", "phone_mode", "reminder_minutes"]
        for (index, entry) in try array(root["cases"], at: "cases").enumerated() {
            let path = "cases[\(index)]"
            let vector = try object(entry, at: path)
            try requireKeys(vector, allowed: ["name", "kind", "device", "now", "settings", "routes", "want"], at: path)
            try requireKeys(object(vector["settings"], at: path + ".settings"), allowed: settingsKeys, at: path + ".settings")
            try requireKeys(object(vector["want"], at: path + ".want"), allowed: ["deliver", "reason"], at: path + ".want")
            for (routeIndex, route) in try array(vector["routes"], at: path + ".routes").enumerated() {
                let routePath = path + ".routes[\(routeIndex)]"
                try requireKeys(object(route, at: routePath), allowed: ["kind_id", "mac", "phone"], at: routePath)
            }
        }
        return try JSONDecoder().decode(VectorFile.self, from: data).cases
    }

    /// The vector's `now`: exactly two digits, a colon, two digits, read as
    /// that wall-clock minute on a fixed day in the process time zone (Go
    /// builds it in `time.Local`).
    static func vectorNow(_ hhmm: String, name: String) throws -> (Calendar, Date) {
        let parts = hhmm.split(separator: ":", omittingEmptySubsequences: false)
        guard parts.count == 2, parts.allSatisfy({ $0.count == 2 && $0.allSatisfy(\.isASCII) && $0.allSatisfy(\.isNumber) }),
              let hour = Int(parts[0]), let minute = Int(parts[1]), (0...23).contains(hour), (0...59).contains(minute)
        else { throw LoadError(description: "\(name): now \(hhmm.debugDescription) is not HH:MM") }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .current
        let components = DateComponents(year: 2026, month: 1, day: 15, hour: hour, minute: minute)
        guard let date = calendar.date(from: components) else {
            throw LoadError(description: "\(name): no date for \(hhmm)")
        }
        return (calendar, date)
    }

    private static func object(_ value: Any?, at path: String) throws -> [String: Any] {
        guard let dict = value as? [String: Any] else { throw LoadError(description: "\(path) is not an object") }
        return dict
    }

    private static func array(_ value: Any?, at path: String) throws -> [Any] {
        guard let list = value as? [Any] else { throw LoadError(description: "\(path) is not an array") }
        return list
    }

    private static func requireKeys(_ dict: [String: Any], allowed: Set<String>, at path: String) throws {
        let unknown = Set(dict.keys).subtracting(allowed)
        guard unknown.isEmpty else { throw LoadError(description: "\(path) has unknown keys \(unknown.sorted())") }
    }
}
