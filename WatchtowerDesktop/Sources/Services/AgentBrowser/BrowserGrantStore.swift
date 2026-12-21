import Foundation
import GRDB

/// The app's side of `browser_grants`. The CLI files a grant and writes the
/// owner's answer once; the app is the only writer of `ended_at` and of
/// `signin_domains`. An end always wins: the CLI writes an answer only where
/// `ended_at IS NULL`, and nothing here reopens a row.
///
/// The reads block on the database: call them off the main thread. A write waits
/// for its turn without holding a thread, and writes nothing when the calling task
/// is cancelled before it commits.
struct BrowserGrantStore: Sendable {
    let pool: DatabasePool

    enum StoreError: Error, Equatable {
        /// The row is not granted, has ended or is gone.
        case notLive
        /// A domain column that is not a JSON array of strings.
        case badDomains
    }

    /// The domains the owner allowed, while the grant is answered, not ended and
    /// filed for this very instance; nil otherwise.
    func liveDomains(grantID: Int64, instanceID: String) throws -> [String]? {
        let raw = try pool.read { db in
            try String.fetchOne(db, sql: """
                SELECT granted_domains FROM browser_grants
                WHERE id = ? AND instance_id = ? AND granted_at <> '' AND ended_at IS NULL
                """, arguments: [grantID, instanceID])
        }
        guard let raw else { return nil }
        return try Self.domains(raw)
    }

    /// `logins`, `chrome`, `firefox` or `none`; empty before the answer.
    func cookieSource(grantID: Int64) async throws -> String? {
        try await pool.read { db in
            try String.fetchOne(db, sql: "SELECT cookie_source FROM browser_grants WHERE id = ?", arguments: [grantID])
        }
    }

    /// Ends one grant (a no-op on an ended one) and, in the same transaction,
    /// withdraws its unanswered ask or chat card.
    func endGrant(id: Int64, at date: Date) async throws {
        try await pool.write { db in _ = try Self.end(id, at: date, db) }
    }

    /// Ends the open grants of a browser, answered or not, with an id below
    /// `bound`; without one, all of them.
    @discardableResult
    func endGrants(ofInstance instanceID: String, below bound: Int64 = .max, at date: Date) async throws -> [Int64] {
        try await endOpen(at: date) { $0.instanceID == instanceID && $0.id < bound }
    }

    /// Ends every open grant whose browser is not among `liveInstanceIDs`. Only
    /// safe while no browser can be created, as at start: an instance created
    /// after the set was taken is not in it.
    @discardableResult
    func sweep(liveInstanceIDs: Set<String>, at date: Date) async throws -> [Int64] {
        try await endOpen(at: date) { !liveInstanceIDs.contains($0.instanceID) }
    }

    /// The instances that still have an open grant.
    func openInstanceIDs() throws -> Set<String> {
        try pool.read { db in
            try String.fetchSet(db, sql: "SELECT DISTINCT instance_id FROM browser_grants WHERE ended_at IS NULL")
        }
    }

    func openGrantIDs() throws -> Set<Int64> {
        try pool.read { db in
            try Int64.fetchSet(db, sql: "SELECT id FROM browser_grants WHERE ended_at IS NULL")
        }
    }

    /// Adds a host the owner allowed for signing in, with its audit line (the
    /// host, never an address or text of the page), and returns all of them. Only a
    /// granted, live row takes one: a row that ended meanwhile throws `notLive`, and
    /// nothing is written.
    @discardableResult
    func allowSignin(_ host: String, grantID: Int64, key: BrowserKey, at date: Date) async throws -> [String] {
        try await pool.write { db in
            let raw = try String.fetchOne(db, sql: """
                SELECT signin_domains FROM browser_grants WHERE id = ? AND granted_at <> '' AND ended_at IS NULL
                """, arguments: [grantID])
            guard let raw else { throw StoreError.notLive }
            var hosts = try Self.domains(raw)
            if !hosts.contains(host) { hosts.append(host) }
            try db.execute(
                sql: "UPDATE browser_grants SET signin_domains = ? WHERE id = ?",
                arguments: [String(data: try JSONEncoder().encode(hosts), encoding: .utf8), grantID]
            )
            // As Go's InsertBrowserAudit; a chat has no session.
            var session: Int64 = 0
            var chat: Int64?
            switch key {
            case let .session(id): session = id
            case let .chat(id): chat = id
            }
            try db.execute(sql: """
                INSERT INTO browser_audit (session_id, conversation_id, tool, host, bytes_out, ok, created_at)
                VALUES (?, ?, 'owner_allow', ?, 0, 1, ?)
                """, arguments: [session, chat, host, Self.stamp(date)])
            return hosts
        }
    }

    // MARK: - Rules shared with Go

    private func endOpen(
        at date: Date, where dead: @Sendable ((id: Int64, instanceID: String)) -> Bool
    ) async throws -> [Int64] {
        // The write lock is taken only when there is something to end. A row filed
        // between the two is not in `ids` and stays open.
        let ids = try await pool.read { db in try Self.open(db).filter(dead).map(\.id) }
        guard !ids.isEmpty else { return [] }
        return try await pool.write { db in
            try ids.filter { try Self.end($0, at: date, db) }
        }
    }

    private static func open(_ db: Database) throws -> [(id: Int64, instanceID: String)] {
        try Row.fetchAll(db, sql: "SELECT id, instance_id FROM browser_grants WHERE ended_at IS NULL ORDER BY id")
            .map { (id: $0["id"], instanceID: $0["instance_id"]) }
    }

    /// Go's `EndBrowserGrantWithdrawingAsk` and `…WithdrawingAction`: the same
    /// values in the same transaction, and with them the question of the sign-in in that
    /// browser.
    private static func end(_ id: Int64, at date: Date, _ db: Database) throws -> Bool {
        try db.execute(
            sql: "UPDATE browser_grants SET ended_at = ? WHERE id = ? AND ended_at IS NULL",
            arguments: [stamp(date), id]
        )
        guard db.changesCount == 1 else { return false }
        guard let row = try Row.fetchOne(
            db, sql: "SELECT ask_id, action_id, instance_key FROM browser_grants WHERE id = ?", arguments: [id]
        ) else { return true }
        if let ask: Int64 = row["ask_id"] {
            try db.execute(sql: """
                UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'agent',
                    withdrawn_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
                WHERE id = ? AND status = 'open'
                """, arguments: [ask])
        }
        if let action: Int64 = row["action_id"] {
            let now = secondStamp(date)
            try db.execute(sql: """
                UPDATE agent_actions SET status = 'failed', result_json = '', error = ?, applied_at = ?, dismissed_at = ?
                WHERE id = ? AND status = 'pending'
                """, arguments: [withdrawnCard, now, now, action])
        }
        try withdrawSignin(of: row["instance_key"], at: date, db)
        return true
    }

    /// The question of a sign-in names no grant, only its session or chat. It stays
    /// while another granted browser of the same place is there that it can be about: one
    /// granted before it was asked. An answer stays as well; what comes first wins.
    ///
    /// A deleted session is gone from its questions, so those without one go too.
    private static func withdrawSignin(of rawKey: String, at date: Date, _ db: Database) throws {
        let parts = rawKey.split(separator: ":")
        guard parts.count == 2, let place = Int64(parts[1]) else { return }
        switch parts[0] {
        case "session":
            try db.execute(sql: """
                UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = 'agent',
                    withdrawn_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
                WHERE status = 'open' AND (session_id = :place OR session_id IS NULL)
                    AND id IN (SELECT ask_id FROM browser_sign_ins AS question WHERE NOT EXISTS (
                        SELECT 1 FROM browser_grants WHERE instance_key = :key AND granted_at <> '' AND ended_at IS NULL
                            AND granted_at <= question.created_at))
                """, arguments: ["place": place, "key": rawKey])
        case "chat":
            try db.execute(sql: """
                UPDATE agent_actions SET status = 'failed', result_json = '', error = :error, applied_at = :now, dismissed_at = :now
                WHERE id IN (SELECT id FROM agent_actions AS question
                    WHERE tool = 'browser_signin' AND status = 'pending' AND conversation_id = :place AND NOT EXISTS (
                        SELECT 1 FROM browser_grants WHERE instance_key = :key AND granted_at <> '' AND ended_at IS NULL
                            AND granted_at <= question.created_at))
                """, arguments: ["error": withdrawnCard, "now": secondStamp(date), "place": place, "key": rawKey])
        default:
            break
        }
    }

    static let withdrawnCard = "withdrawn: the browser grant ended before it was answered"

    /// Go's `browserTimeLayout`, `2006-01-02T15:04:05.000000000Z`, in UTC: a
    /// fixed width, so stamps of both writers sort as text.
    static func stamp(_ date: Date) -> String {
        let whole = date.timeIntervalSince1970.rounded(.down)
        let nanos = min(999_999_999, Int((date.timeIntervalSince1970 - whole) * 1_000_000_000))
        let seconds = secondStamp(Date(timeIntervalSince1970: whole)).dropLast()
        return "\(seconds)." + String(format: "%09d", nanos) + "Z"
    }

    private static func secondStamp(_ date: Date) -> String {
        date.formatted(.iso8601)
    }

    private static func domains(_ raw: String) throws -> [String] {
        guard !raw.isEmpty else { return [] }
        do {
            return try JSONDecoder().decode([String].self, from: Data(raw.utf8))
        } catch {
            throw StoreError.badDomains
        }
    }
}

/// The folders holding what a grant produced (large results, screenshots):
/// `<db dir>/browser/grant-<id>`, mode 0700 — Go's `browserwire.GrantDir`. A
/// folder goes when its grant ends.
struct BrowserGrantFolders: Sendable {
    /// `<db dir>/browser`.
    let root: String

    init(dbPath: String) {
        root = ((dbPath as NSString).deletingLastPathComponent as NSString).appendingPathComponent("browser")
    }

    func path(_ grantID: Int64) -> String {
        (root as NSString).appendingPathComponent(Self.prefix + String(grantID))
    }

    func create(_ grantID: Int64) throws {
        try FileManager.default.createDirectory(
            atPath: path(grantID), withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700]
        )
    }

    /// Removes the folder with everything in it; one that is not there is fine.
    func remove(_ grantID: Int64) throws {
        do {
            try FileManager.default.removeItem(atPath: path(grantID))
        } catch CocoaError.fileNoSuchFile {}
    }

    /// The grants that have a folder on disk.
    func existing() throws -> Set<Int64> {
        do {
            let names = try FileManager.default.contentsOfDirectory(atPath: root)
            return Set(names.compactMap { name in
                name.hasPrefix(Self.prefix) ? Int64(name.dropFirst(Self.prefix.count)) : nil
            })
        } catch CocoaError.fileReadNoSuchFile {
            return []
        }
    }

    private static let prefix = "grant-"
}
