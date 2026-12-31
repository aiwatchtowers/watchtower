import Foundation
import os
import GRDB
import Yams
import WatchtowerCore

final class DatabaseManager: Sendable {
    let dbPool: DatabasePool
    /// The scope of what `UserDefaults` remembers about this database's rows; nil: nothing.
    let savedStateScope: String?

    /// Internal init for testing — accepts a pre-configured pool, skips validation.
    init(pool: DatabasePool) {
        self.dbPool = pool
        savedStateScope = SavedStateScope.read(pool, path: pool.path)
    }

    /// Opens the database at `path`. An encrypted file is keyed through
    /// `keyStore` (spec §5.1): its failures throw as `DatabaseKeyFailure`,
    /// and a key that does not open the file is `.wrongKey`, or `.damaged`
    /// when the file cannot be the key's database (`keyDoesNotOpen`).
    /// Beside an orphan original it creates nothing (`refuseOrphanOriginal`).
    init(path: String, keyStore: DatabaseKeyStore = .shared) throws {
        try Self.refuseOrphanOriginal(besideDatabaseAt: path)
        var config = Configuration()
        config.label = "watchtower"
        // The key goes first: every later statement on a connection reads
        // the encrypted file.
        let key = try keyStore.key(forDatabaseAt: path)
        let keyed = Self.installKey(key, on: &config)
        config.prepareDatabase { db in
            // M15: match Go CLI pragmas
            try db.execute(sql: "PRAGMA journal_mode = WAL")
            try db.execute(sql: "PRAGMA synchronous = NORMAL")
            try db.execute(sql: "PRAGMA foreign_keys = ON")
        }
        // The 5 s busy wait (formerly `PRAGMA busy_timeout = 5000`) plus the
        // write-lock metrics in dblock.jsonl (#527).
        DBLockInstrumentation.install(on: &config, sink: DBLockSink(dbPath: path))
        do {
            dbPool = try DatabasePool(path: path, configuration: config)
            try Self.validateSchema(dbPool)
        } catch let error as DatabaseError where keyed && error.resultCode == .SQLITE_NOTADB {
            // The first read of a keyed file: the key does not open it. Beside
            // an unretired swap that is R9, never key loss (spec §6.3).
            throw Self.keyDoesNotOpen(path: path, key: key ?? Data())
                .duringEncryption(swapped: DatabaseKeyStore.encryptionSwapped(besideDatabaseAt: path))
        }
        savedStateScope = SavedStateScope.read(dbPool, path: path)
    }

    /// Refuses a missing or empty database beside a plaintext
    /// `<file>.encrypting` (Go's `db.CheckOrphanTemp`): that original is then
    /// the only copy of the data, the pool would create an empty database
    /// beside it, and a later encryption would retire it.
    static func refuseOrphanOriginal(besideDatabaseAt path: String) throws {
        guard try DatabaseFileState.classify(path: path) == .absent,
              try DatabaseFileState.classifyTransient(path: path + ".encrypting") == .plaintext
        else { return }
        throw WatchtowerDatabaseError.orphanOriginal(URL(fileURLWithPath: path).lastPathComponent)
    }

    /// The failure for a keyed file `key` does not open, Go's damaged rule
    /// (`internal/db/keying.go` `damagedFile`, spec §8.1 O15): `.damaged`
    /// when its size cannot be a SQLCipher database's, or when the same key
    /// opens its sibling (`agentlog.db` for `watchtower.db`, and back);
    /// otherwise `.wrongKey`.
    static func keyDoesNotOpen(path: String, key: Data) -> DatabaseKeyFailure {
        let size = (try? FileManager.default.attributesOfItem(atPath: path)[.size] as? NSNumber)?.int64Value
        if DatabaseKeyFailure.keyDoesNotOpen(fileSize: size) == .damaged { return .damaged }
        return siblingOpens(besideDatabaseAt: path, key: key) ? .damaged : .wrongKey
    }

    /// Whether `key` opens the sibling of the database at `path`: a
    /// read-only keyed open that reads `sqlite_master` and closes. It changes
    /// neither database's content; beside a WAL sibling SQLite may still
    /// create an empty `-wal` and `-shm`. A missing sibling, a plaintext one,
    /// or any open or read failure is no proof: false.
    static func siblingOpens(besideDatabaseAt path: String, key: Data) -> Bool {
        let url = URL(fileURLWithPath: path)
        let siblingName: String
        switch url.lastPathComponent {
        case "watchtower.db": siblingName = "agentlog.db"
        case "agentlog.db": siblingName = "watchtower.db"
        default: return false
        }
        let sibling = url.deletingLastPathComponent().appendingPathComponent(siblingName).path
        guard !key.isEmpty, FileManager.default.fileExists(atPath: sibling) else { return false }
        var config = Configuration()
        config.label = "watchtower.sibling-probe"
        config.readonly = true
        let keyPragma = Self.keyPragma(key)
        config.prepareDatabase { db in
            try db.execute(sql: keyPragma)
            try db.execute(sql: "PRAGMA cipher_compatibility = 4")
        }
        do {
            let probe = try DatabaseQueue(path: sibling, configuration: config)
            defer { try? probe.close() }
            _ = try probe.read { try Int.fetchOne($0, sql: "SELECT count(*) FROM sqlite_master") }
            return true
        } catch {
            return false
        }
    }

    /// `PRAGMA key` with the raw key in hex, the SQLCipher 4 form Go writes.
    private static func keyPragma(_ key: Data) -> String {
        "PRAGMA key = \"x'\(key.map { String(format: "%02x", $0) }.joined())'\""
    }

    /// Keys every connection of the pool, writer and readers alike, when
    /// `key` is set: `PRAGMA key` with the raw key, the SQLCipher 4 format
    /// Go writes, and the Desktop's page cache (spec §5.5). The hex form is
    /// built once here; the closure holds it for the pool's new connections.
    /// Returns whether the pool is keyed.
    private static func installKey(_ key: Data?, on config: inout Configuration) -> Bool {
        guard let key else { return false }
        let keyPragma = Self.keyPragma(key)
        let cachePragma = "PRAGMA cache_size = -\(DatabaseCacheSize.desktopKiB)"
        config.prepareDatabase { db in
            try db.execute(sql: keyPragma)
            try db.execute(sql: "PRAGMA cipher_compatibility = 4")
            try db.execute(sql: cachePragma)
        }
        return true
    }

    /// H6 + M16: validate schema version and required tables.
    private static func validateSchema(_ dbPool: DatabasePool) throws {
        try dbPool.read { db in
            let version = try Int.fetchOne(db, sql: "PRAGMA user_version") ?? 0
            guard version >= 3 else {
                throw WatchtowerDatabaseError.schemaVersionTooOld(version)
            }
            let tables = try String.fetchAll(db, sql: "SELECT name FROM sqlite_master WHERE type='table'")
            // chat_turn_steps exists only once goose migration 00076 ran; the
            // older Swift-created chat tables alone do not satisfy the floor.
            let required = ["workspace", "channels", "messages", "users", "chat_conversations", "chat_messages", "chat_turn_steps"]
            for table in required {
                guard tables.contains(table) else {
                    throw WatchtowerDatabaseError.missingTable(table)
                }
            }
        }
    }

    /// Resolve the watchtower DB path the same way the CLI resolves its
    /// workspace (`config.resolveActiveWorkspace`): `active_workspace` from
    /// config.yaml when set — its database or nothing, never another
    /// workspace's — else the single workspace directory holding a
    /// `watchtower.db`. Several candidates throw `ambiguousWorkspace` instead
    /// of guessing: the daemon refuses to start on that config, so any pick
    /// here could show a database it never writes to.
    static func resolveDBPath(
        configPath: String = Constants.configPath,
        basePath: String = Constants.databasePath
    ) throws -> String {
        // M1: use Yams for proper YAML parsing
        if let configData = FileManager.default.contents(atPath: configPath),
           let configStr = String(data: configData, encoding: .utf8),
           let yaml = try? Yams.load(yaml: configStr) as? [String: Any],
           let workspace = yaml["active_workspace"] as? String,
           !workspace.isEmpty {
            // C2: validate workspace name to prevent path traversal — with
            // the Go rule, so a name the CLI rejects never opens here.
            guard Constants.isWorkspaceName(workspace) else {
                throw WatchtowerDatabaseError.invalidWorkspaceName(workspace)
            }
            let dbPath = "\(basePath)/\(workspace)/watchtower.db"
            guard FileManager.default.fileExists(atPath: dbPath) else {
                try refuseOrphanOriginal(besideDatabaseAt: dbPath)
                throw WatchtowerDatabaseError.databaseNotFound
            }
            return dbPath
        }

        let candidates = Constants.workspacesWithDatabase(under: basePath)
        switch candidates.count {
        case 0:
            throw WatchtowerDatabaseError.databaseNotFound
        case 1:
            return "\(basePath)/\(candidates[0])/watchtower.db"
        default:
            throw WatchtowerDatabaseError.ambiguousWorkspace(candidates)
        }
    }

    /// M17: DB file size including WAL and SHM
    var fileSize: Int64 {
        let path = dbPool.path
        let fm = FileManager.default
        var total: Int64 = 0
        for suffix in ["", "-wal", "-shm"] {
            let attrs = try? fm.attributesOfItem(atPath: path + suffix)
            total += (attrs?[.size] as? Int64) ?? 0
        }
        return total
    }

    // MARK: - CLI Migrations

    /// Run the bundled Go CLI to apply all pending DB migrations before opening the pool.
    /// The CLI owns all schema migrations — desktop app never writes migrations itself.
    /// Blocks for up to 30 s: call it off the main actor and off the
    /// concurrency pool (`ProcessPipes.offPool`).
    /// A failure is not fatal (the DB opens as it is) but is reported — with
    /// the launch error or the CLI's stderr — through `report` (the log).
    static func runCLIMigrations(
        cliPath: String? = Constants.findCLIPath(),
        report: @escaping @Sendable (String) -> Void = { NSLog("[Watchtower] %@", $0) }
    ) {
        runCLILaunchStep(["db", "migrate"], label: "CLI migration", cliPath: cliPath, report: report)
    }

    /// One launch-time CLI step (`arguments`, logged as `label`) under
    /// `runCLIMigrations`' rules: up to `timeout` seconds (30 by default), off
    /// the main actor and the concurrency pool, stdout dropped, a failure
    /// reported with its stderr. Returns whether the step ran and exited 0.
    @discardableResult
    static func runCLILaunchStep(
        _ arguments: [String],
        label: String,
        cliPath: String?,
        timeout: Int = 30,
        report: @escaping @Sendable (String) -> Void
    ) -> Bool {
        guard let cliPath else {
            report("\(label) skipped: the watchtower CLI was not found")
            return false
        }
        let process = Process()
        process.executableURL = URL(fileURLWithPath: cliPath)
        process.arguments = arguments
        process.environment = Constants.resolvedEnvironment()
        process.standardOutput = nil
        let stderrPipe = Pipe()
        process.standardError = stderrPipe
        do {
            try process.run()
        } catch {
            report("\(label) could not start: \(error.localizedDescription)")
            return false
        }
        // SB3: drain stderr while the child runs — an unread pipe fills at
        // 64 KiB and a chatty migrate then blocks until the timer kills it.
        let stderrRead = ProcessPipes.drain(stderrPipe)
        // C2: timeout to prevent indefinite hang on DB lock or broken CLI
        let timedOut = OSAllocatedUnfairLock(initialState: false)
        let timer = DispatchSource.makeTimerSource()
        timer.schedule(deadline: .now() + .seconds(timeout))
        timer.setEventHandler {
            timedOut.withLock { $0 = true }
            process.terminate()
        }
        timer.resume()
        process.waitUntilExit()
        timer.cancel()
        let status = process.terminationStatus
        guard status != 0 else { return true }
        let what = timedOut.withLock { $0 } ? "timed out after \(timeout) s (exit code \(status))" : "failed with exit code \(status)"
        // Off this (possibly main) thread: the drain finishes at the child's
        // EOF, which a grandchild still holding stderr could postpone.
        Task.detached {
            let stderr = String(data: await stderrRead.value, encoding: .utf8) ?? ""
            report("\(label) \(what): \(CLILog.detail(stderr))")
        }
        return false
    }

    /// C2: only allow safe workspace names (alphanumeric, hyphens, underscores, dots)
    static func isValidWorkspaceName(_ name: String) -> Bool {
        let allowed = CharacterSet.alphanumerics.union(CharacterSet(charactersIn: "-_."))
        return !name.isEmpty
            && name.unicodeScalars.allSatisfy { allowed.contains($0) }
            && !name.hasPrefix(".")
    }

    // MARK: - Starred Items Management

    /// Add a channel to the owner's starred channels list
    /// (`ProfileQueries.ownerProfileWriteKey` picks the row).
    func addStarredChannel(_ channelID: String) async throws {
        try await dbPool.write { db in
            let userID = try ProfileQueries.ownerProfileWriteKey(db)
            let sql = "SELECT starred_channels FROM user_profile WHERE slack_user_id = ?"
            let result: String? = try String.fetchOne(db, sql: sql, arguments: [userID])

            var channels: [String] = []
            if let json = result, !json.isEmpty {
                if let data = json.data(using: .utf8) {
                    channels = (try? JSONDecoder().decode([String].self, from: data)) ?? []
                }
            }

            if !channels.contains(channelID) {
                channels.append(channelID)
            }

            let json = try JSONEncoder().encode(channels)
            let jsonStr = String(data: json, encoding: .utf8) ?? "[]"

            try db.execute(
                sql: "UPDATE user_profile SET starred_channels = ?, updated_at = ? WHERE slack_user_id = ?",
                arguments: [jsonStr, ISO8601DateFormatter().string(from: Date()), userID]
            )
        }
    }

    /// Remove a channel from the owner's starred channels list
    /// (`ProfileQueries.ownerProfileWriteKey` picks the row).
    func removeStarredChannel(_ channelID: String) async throws {
        try await dbPool.write { db in
            let userID = try ProfileQueries.ownerProfileWriteKey(db)
            let sql = "SELECT starred_channels FROM user_profile WHERE slack_user_id = ?"
            let result: String? = try String.fetchOne(db, sql: sql, arguments: [userID])

            var channels: [String] = []
            if let json = result, !json.isEmpty {
                if let data = json.data(using: .utf8) {
                    channels = (try? JSONDecoder().decode([String].self, from: data)) ?? []
                }
            }

            channels.removeAll { $0 == channelID }

            let json = try JSONEncoder().encode(channels)
            let jsonStr = String(data: json, encoding: .utf8) ?? "[]"

            try db.execute(
                sql: "UPDATE user_profile SET starred_channels = ?, updated_at = ? WHERE slack_user_id = ?",
                arguments: [jsonStr, ISO8601DateFormatter().string(from: Date()), userID]
            )
        }
    }

    /// Add a person to the owner's starred people list
    /// (`ProfileQueries.ownerProfileWriteKey` picks the row).
    func addStarredPerson(_ personUserID: String) async throws {
        try await dbPool.write { db in
            let userID = try ProfileQueries.ownerProfileWriteKey(db)
            let result: String? = try String.fetchOne(db, sql: "SELECT starred_people FROM user_profile WHERE slack_user_id = ?", arguments: [userID])

            var people: [String] = []
            if let json = result, !json.isEmpty {
                if let data = json.data(using: .utf8) {
                    people = (try? JSONDecoder().decode([String].self, from: data)) ?? []
                }
            }

            if !people.contains(personUserID) {
                people.append(personUserID)
            }

            let json = try JSONEncoder().encode(people)
            let jsonStr = String(data: json, encoding: .utf8) ?? "[]"

            try db.execute(
                sql: "UPDATE user_profile SET starred_people = ?, updated_at = ? WHERE slack_user_id = ?",
                arguments: [jsonStr, ISO8601DateFormatter().string(from: Date()), userID]
            )
        }
    }

    /// Remove a person from the owner's starred people list
    /// (`ProfileQueries.ownerProfileWriteKey` picks the row).
    func removeStarredPerson(_ personUserID: String) async throws {
        try await dbPool.write { db in
            let userID = try ProfileQueries.ownerProfileWriteKey(db)
            let result: String? = try String.fetchOne(db, sql: "SELECT starred_people FROM user_profile WHERE slack_user_id = ?", arguments: [userID])

            var people: [String] = []
            if let json = result, !json.isEmpty {
                if let data = json.data(using: .utf8) {
                    people = (try? JSONDecoder().decode([String].self, from: data)) ?? []
                }
            }

            people.removeAll { $0 == personUserID }

            let json = try JSONEncoder().encode(people)
            let jsonStr = String(data: json, encoding: .utf8) ?? "[]"

            try db.execute(
                sql: "UPDATE user_profile SET starred_people = ?, updated_at = ? WHERE slack_user_id = ?",
                arguments: [jsonStr, ISO8601DateFormatter().string(from: Date()), userID]
            )
        }
    }
}

enum WatchtowerDatabaseError: LocalizedError {
    case databaseNotFound
    case invalidWorkspaceName(String)
    /// No `active_workspace` and several workspaces hold a database; carries
    /// their sorted names.
    case ambiguousWorkspace([String])
    case schemaVersionTooOld(Int)
    case missingTable(String)
    /// The named database is missing or empty beside its unencrypted original.
    case orphanOriginal(String)

    var errorDescription: String? {
        switch self {
        case .databaseNotFound:
            "Watchtower database not found. Run 'watchtower auth login && watchtower sync' first."
        case .invalidWorkspaceName(let name):
            "Invalid workspace name: '\(name)'"
        case .ambiguousWorkspace(let names):
            // Go's ValidateWorkspace message for this config shape, minus
            // its "active_workspace is required; " lead-in.
            "Several workspaces hold a database (\(names.joined(separator: ", "))) — "
                + "pick one with 'watchtower config set active_workspace <name>'"
        case .schemaVersionTooOld(let ver):
            "Database schema version \(ver) is too old. Run 'watchtower sync' to upgrade."
        case .missingTable(let name):
            "Database is missing required table: \(name)"
        case .orphanOriginal(let name):
            // Go's orphanTempSentence.
            "Watchtower found \(name).encrypting, an unencrypted copy of its database, "
                + "but \(name) is missing or empty, so it changed nothing. "
                + "If you moved \(name), stop Watchtower, then put that same file back, "
                + "with its -wal and -shm if you moved them, not an older copy: "
                + "Watchtower could then delete \(name).encrypting. "
                + "If you do not have it, stop Watchtower, move \(name)-wal and \(name)-shm out of the folder if they are there, "
                + "then rename \(name).encrypting to \(name)."
        }
    }
}
