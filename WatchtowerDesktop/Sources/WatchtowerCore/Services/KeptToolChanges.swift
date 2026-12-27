import Foundation

/// The tool changes an agent's hook could not write to the database (Go
/// `db.KeepToolChange`): files `<event's unix ms>-<random>.json` in
/// `<workspace>/sessions/<row>/tools-<agent>`. A session with one of its own
/// agent has open calls the database does not know of, so its Return waits.
/// Go writes, applies and removes them; this only reads their names.
package enum KeptToolChanges {
    private static let folderPrefix = "tools-"

    /// By `terminal_sessions.kind`, when the newest change kept under session
    /// `sessionID` happened. An agent started inside another's terminal keeps
    /// its changes under that terminal's session: only the session's own kind
    /// says anything of it. A folder of changes that cannot be read counts as
    /// one of any run (`distantFuture`), and a session's folder that cannot be
    /// listed as one of every agent that reports its calls. Read it before the row, as a writer
    /// commits first and then removes the file, and after it, as a hook may
    /// have kept one meanwhile. The folders are beside the real file of a
    /// linked database (Go twin `db.ToolsUnrecorded`).
    package static func unrecorded(databasePath: String, sessionID: Int64) -> [String: Date] {
        let database = URL(fileURLWithPath: databasePath).resolvingSymlinksInPath()
        let session = database.deletingLastPathComponent().appendingPathComponent("sessions/\(sessionID)", isDirectory: true)
        let folders: [String]
        do {
            folders = try FileManager.default.contentsOfDirectory(atPath: session.path)
        } catch CocoaError.fileReadNoSuchFile, CocoaError.fileNoSuchFile {
            return [:]
        } catch {
            let reporters = AgentKind.allCases.filter { $0.row?.caps.reportsToolCalls == true }
            return Dictionary(uniqueKeysWithValues: reporters.map { ($0.rawValue, .distantFuture) })
        }
        var newest: [String: Date] = [:]
        for folder in folders where folder.hasPrefix(folderPrefix) {
            newest[String(folder.dropFirst(folderPrefix.count))] = newestChange(in: session.appendingPathComponent(folder).path)
        }
        return newest
    }

    /// `unrecorded` of each session, off the caller's actor.
    package static func unrecorded(databasePath: String, sessionIDs: [Int64]) async -> [Int64: [String: Date]] {
        var found: [Int64: [String: Date]] = [:]
        for id in sessionIDs { found[id] = unrecorded(databasePath: databasePath, sessionID: id) }
        return found
    }

    private static func newestChange(in folder: String) -> Date? {
        do {
            return try FileManager.default.contentsOfDirectory(atPath: folder).compactMap(stamp).max()
        } catch CocoaError.fileReadNoSuchFile, CocoaError.fileNoSuchFile {
            return nil
        } catch {
            return .distantFuture
        }
    }

    /// The event time in a kept change's name; nil for any other file.
    private static func stamp(_ name: String) -> Date? {
        guard name.hasSuffix(".json"), let dash = name.firstIndex(of: "-"), let millis = Int64(name[..<dash]) else { return nil }
        return Date(timeIntervalSince1970: TimeInterval(millis) / 1000)
    }
}
