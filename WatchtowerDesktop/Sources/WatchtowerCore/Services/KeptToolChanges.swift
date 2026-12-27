import Foundation

/// The tool changes an agent's hook could not write to the database (Go
/// `db.KeepToolChange`): files `<event's unix ms>-<random>.json` in
/// `<workspace>/sessions/<row>/tools`. A session with one has open calls the
/// database does not know of, so its Return waits. Go writes, applies and
/// removes them; this only reads their names.
package enum KeptToolChanges {
    /// When the newest kept change of session `sessionID` happened; nil =
    /// none. A folder that cannot be read counts as one of any run
    /// (`distantFuture`). Read it before the row, as a writer commits first and
    /// then removes the file, and after it, as a hook may have kept one
    /// meanwhile. The folder is beside the real file of a linked database (Go
    /// twin `db.ToolsUnrecordedAt`).
    package static func unrecordedAt(databasePath: String, sessionID: Int64) -> Date? {
        let database = URL(fileURLWithPath: databasePath).resolvingSymlinksInPath()
        let folder = database.deletingLastPathComponent()
            .appendingPathComponent("sessions/\(sessionID)/tools", isDirectory: true)
        let names: [String]
        do {
            names = try FileManager.default.contentsOfDirectory(atPath: folder.path)
        } catch CocoaError.fileReadNoSuchFile, CocoaError.fileNoSuchFile {
            return nil
        } catch {
            return .distantFuture
        }
        return names.compactMap(stamp).max()
    }

    /// `unrecordedAt` of each session, off the caller's actor.
    package static func unrecorded(databasePath: String, sessionIDs: [Int64]) async -> [Int64: Date] {
        var found: [Int64: Date] = [:]
        for id in sessionIDs { found[id] = unrecordedAt(databasePath: databasePath, sessionID: id) }
        return found
    }

    /// The event time in a kept change's name; nil for any other file.
    private static func stamp(_ name: String) -> Date? {
        guard name.hasSuffix(".json"), let dash = name.firstIndex(of: "-"), let millis = Int64(name[..<dash]) else { return nil }
        return Date(timeIntervalSince1970: TimeInterval(millis) / 1000)
    }
}
