import Foundation

/// Whether a "session_state" agent (GitHub Copilot CLI) has an event log for
/// a session id, so a relaunch can resume it. The logs live at
/// `<home>/session-state/<id>/events.jsonl`. Go twin: `LocateEvents`
/// (internal/harness/copilot/feed_events.go), a dual path. Watchtower only
/// looks; the agent owns every file under its home.
package enum SessionStateTranscript {
    /// The variable that moves the agent's home.
    package static let homeVariable = "COPILOT_HOME"
    static let homeFolder = ".copilot"
    static let eventsFile = "events.jsonl"

    /// `homeVariable` when it is an absolute path, else the default folder in
    /// the owner's home. The environment is the login shell's, the one the
    /// launched agent reads (see `CodexRollout.home`).
    package static func home(environment: [String: String] = Constants.resolvedEnvironmentIfReady()) -> URL {
        if let dir = environment[homeVariable], dir.hasPrefix("/") { return URL(fileURLWithPath: dir, isDirectory: true) }
        return URL(fileURLWithPath: NSHomeDirectory(), isDirectory: true).appendingPathComponent(homeFolder, isDirectory: true)
    }

    /// The stored path when it is an absolute `…/<id>/events.jsonl`, else the
    /// log under `home`, which must resolve inside home's session folder.
    /// Either must be a regular file in a folder named for this session once
    /// symlinks are resolved: a folder linked to another session's is not
    /// this session's. An invalid id is never used in a path; a nil `home`
    /// checks the stored path alone.
    package static func exists(sessionID: String, storedPath: String?, home: URL?) -> Bool {
        guard TerminalLaunch.isValidSessionID(sessionID) else { return false }
        if let storedPath, storedPath.hasPrefix("/"), names(storedPath, sessionID),
           resolvedLog(storedPath, sessionID) != nil {
            return true
        }
        guard let home, let root = resolved(home.appendingPathComponent("session-state").path),
              let log = resolvedLog("\(root)/\(sessionID)/\(eventsFile)", sessionID) else { return false }
        return log.hasPrefix(root + "/")
    }

    private static func names(_ path: String, _ sessionID: String) -> Bool {
        let path = path as NSString
        return path.lastPathComponent == eventsFile
            && (path.deletingLastPathComponent as NSString).lastPathComponent == sessionID
    }

    private static func resolvedLog(_ path: String, _ sessionID: String) -> String? {
        guard let real = resolved(path), names(real, sessionID),
              let type = try? FileManager.default.attributesOfItem(atPath: real)[.type] as? FileAttributeType,
              type == .typeRegular else { return nil }
        return real
    }

    /// The path with symlinks resolved; nil when nothing is there.
    private static func resolved(_ path: String) -> String? {
        guard let real = realpath(path, nil) else { return nil }
        defer { free(real) }
        return String(cString: real)
    }
}
