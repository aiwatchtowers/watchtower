import Foundation

// The `--json` lines of `watchtower db encrypt` and `db plaintext-copies`,
// pinned by Go's goldens under `cmd/testdata/db_encrypt_answers/` and
// `cmd/testdata/plaintext_copies_answers/`. `db encrypt` prints three shapes,
// told apart by their keys: a check line (`--check`: `due`), a run's result
// line (`encrypted`, neither `due` nor `restored`; a failing `--check` prints
// one too) and a restore line (`--restore-plaintext`: `restored`). Unknown
// keys are ignored everywhere.

/// A plaintext copy of the database found beside it (spec §9).
package struct PlaintextCopy: Decodable, Equatable, Sendable {
    package let name: String
    package let bytes: Int64

    package init(name: String, bytes: Int64) {
        self.name = name
        self.bytes = bytes
    }
}

/// `db encrypt --check --json`: whether a run has work, and the disk rule's
/// numbers (R10). Every key is always present.
package struct EncryptionCheck: Decodable, Equatable, Sendable {
    package let due: Bool
    /// `plaintext`, `leftover` or empty.
    package let reason: String
    /// The files a run would encrypt or finish.
    package let files: [String]
    package let dbBytes: Int64
    package let walBytes: Int64
    package let freeDiskBytes: Int64
    package let needsDiskBytes: Int64
    package let diskOk: Bool
    /// Why a run would do nothing: `no_keychain`, `gave_up`, `restored`, or
    /// empty.
    package let skipped: String
    package let failures: Int
    /// An encrypted file lies beside its plaintext `<file>.encrypting` (a
    /// swap not yet retired, spec §6.3).
    package let swapped: Bool
    /// In the swapped state the key fails for good, so the key screen offers
    /// Restore Unencrypted Copy… (spec §6.3.1).
    package let restoreOffered: Bool

    enum CodingKeys: String, CodingKey {
        case due, reason, files, skipped, failures, swapped
        case dbBytes = "db_bytes"
        case walBytes = "wal_bytes"
        case freeDiskBytes = "free_disk_bytes"
        case needsDiskBytes = "needs_disk_bytes"
        case diskOk = "disk_ok"
        case restoreOffered = "restore_offered"
    }

    package init(
        due: Bool,
        reason: String,
        files: [String],
        dbBytes: Int64,
        walBytes: Int64,
        freeDiskBytes: Int64,
        needsDiskBytes: Int64,
        diskOk: Bool,
        skipped: String,
        failures: Int,
        swapped: Bool,
        restoreOffered: Bool
    ) {
        self.due = due
        self.reason = reason
        self.files = files
        self.dbBytes = dbBytes
        self.walBytes = walBytes
        self.freeDiskBytes = freeDiskBytes
        self.needsDiskBytes = needsDiskBytes
        self.diskOk = diskOk
        self.skipped = skipped
        self.failures = failures
        self.swapped = swapped
        self.restoreOffered = restoreOffered
    }
}

/// `db encrypt --if-due --json`: a run's result line. Every field but
/// `encrypted` depends on the outcome; `files` and `key_id` name what was
/// encrypted, on an interrupted run too (spec §6.5).
package struct EncryptionRunOutput: Decodable, Equatable, Sendable {
    package let encrypted: Bool
    package let files: [String]
    package let keyID: String?
    package let skipped: String?
    package let reason: String?
    /// The failure's sentence (exit 1).
    package let error: String?
    package let bytes: Int64?
    package let durationMs: Int64?
    package let failures: Int?
    /// This run's failure reached the cap (O12): no run until the next
    /// version. Absent reads false.
    package let gaveUp: Bool
    package let plaintextCopies: [PlaintextCopy]

    enum CodingKeys: String, CodingKey {
        case encrypted, files, skipped, reason, error, bytes, failures
        case keyID = "key_id"
        case durationMs = "duration_ms"
        case gaveUp = "gave_up"
        case plaintextCopies = "plaintext_copies"
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        encrypted = try container.decode(Bool.self, forKey: .encrypted)
        files = try container.decodeIfPresent([String].self, forKey: .files) ?? []
        keyID = try container.decodeIfPresent(String.self, forKey: .keyID)
        skipped = try container.decodeIfPresent(String.self, forKey: .skipped)
        reason = try container.decodeIfPresent(String.self, forKey: .reason)
        error = try container.decodeIfPresent(String.self, forKey: .error)
        bytes = try container.decodeIfPresent(Int64.self, forKey: .bytes)
        durationMs = try container.decodeIfPresent(Int64.self, forKey: .durationMs)
        failures = try container.decodeIfPresent(Int.self, forKey: .failures)
        gaveUp = try container.decodeIfPresent(Bool.self, forKey: .gaveUp) ?? false
        plaintextCopies = try container.decodeIfPresent([PlaintextCopy].self, forKey: .plaintextCopies) ?? []
    }
}

/// A refusal or failure code of `db encrypt --restore-plaintext`.
package enum RestoreErrorCode: String, Decodable, Equatable, Sendable, CaseIterable {
    case busy
    case copyDamaged = "copy_damaged"
    case daemonRunning = "daemon_running"
    case failed
    case inUse = "in_use"
    case keyUnavailable = "key_unavailable"
    case keyWorks = "key_works"
    case notNeeded = "not_needed"
    case orphanTemp = "orphan_temp"
    case refusedUnderAgent = "refused_under_agent"
    case restoreUnfinished = "restore_unfinished"
    /// Any code this build does not know.
    case unknown

    package init(from decoder: any Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: raw) ?? .unknown
    }
}

/// `db encrypt --restore-plaintext --json`. A refusal carries `error` and
/// its sentence in `message`; `files` and `set_aside` name what the call set
/// aside, on a `key_works` after a resumed restore too.
package struct RestoreAnswer: Decodable, Equatable, Sendable {
    package let restored: Bool
    package let files: [String]
    package let setAside: [String]
    package let error: RestoreErrorCode?
    package let message: String?

    enum CodingKeys: String, CodingKey {
        case restored, files, error, message
        case setAside = "set_aside"
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        restored = try container.decode(Bool.self, forKey: .restored)
        files = try container.decodeIfPresent([String].self, forKey: .files) ?? []
        setAside = try container.decodeIfPresent([String].self, forKey: .setAside) ?? []
        error = try container.decodeIfPresent(RestoreErrorCode.self, forKey: .error)
        message = try container.decodeIfPresent(String.self, forKey: .message)
    }
}

/// `db plaintext-copies --json`: the copies beside the database.
package struct PlaintextCopiesList: Decodable, Equatable, Sendable {
    package let copies: [PlaintextCopy]
}

/// A refusal or failure code of `db plaintext-copies --delete`.
package enum PlaintextCopiesErrorCode: String, Decodable, Equatable, Sendable, CaseIterable {
    case notACopy = "not_a_copy"
    case refusedUnderAgent = "refused_under_agent"
    case failed
    /// Any code this build does not know.
    case unknown

    package init(from decoder: any Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: raw) ?? .unknown
    }
}

/// `db plaintext-copies --delete <names> --json`.
package struct PlaintextCopiesDeleteAnswer: Decodable, Equatable, Sendable {
    package let ok: Bool
    package let deleted: [String]
    package let error: PlaintextCopiesErrorCode?
    package let message: String?

    enum CodingKeys: String, CodingKey {
        case ok, deleted, error, message
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        ok = try container.decode(Bool.self, forKey: .ok)
        deleted = try container.decodeIfPresent([String].self, forKey: .deleted) ?? []
        error = try container.decodeIfPresent(PlaintextCopiesErrorCode.self, forKey: .error)
        message = try container.decodeIfPresent(String.self, forKey: .message)
    }
}
