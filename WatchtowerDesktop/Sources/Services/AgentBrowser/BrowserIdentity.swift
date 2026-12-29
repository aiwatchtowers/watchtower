import Foundation
import GRDB
import WatchtowerCore

/// Who may have a browser: the session or chat behind a key, the switch that
/// governs it, and the folder the caller must stand in. Of the chats only those of
/// the main AI Chat have one. The Swift twin of Go's `browserSession` and `BigChat`;
/// the CLI checks first, the app checks again. A connect run is known only to
/// `connectRuns`: it has no row to look up, no switch and no folder of its own.
struct BrowserIdentity: Sendable {
    let pool: DatabasePool
    /// The workspace database's path (a chat's own folder is next to it).
    let dbPath: String
    var agentConfigDir = ProcessInfo.processInfo.environment["CLAUDE_CONFIG_DIR"] ?? ""
    /// Shared with the host, which alone writes it.
    var connectRuns = BrowserConnectRuns()

    enum Standing: Equatable, Sendable {
        case live
        /// The session or chat is gone, or its workbench is.
        case gone
        /// A chat that belongs to something else (a target, an automation, an
        /// explanation): it never has a browser.
        case notBig
        case off
    }

    /// The refusal for a hello, nil when the caller may go on. A failed read
    /// refuses: it is never taken for "allowed" or for "not found".
    func refusal(of key: BrowserKey, cwd: String, token: String? = nil) -> BrowserWire.Failure? {
        if let run = key.connectRun {
            // The same words for every reason: a caller learns nothing about the token.
            return connectRuns.standing(of: run, token: token) ? nil : Self.refusal(.gone, key)
        }
        do {
            // One read for both. Spelled out: an older compiler fails on an inferred
            // closure whose results are named like the methods it calls.
            let found = try pool.read { (db: Database) throws -> (standing: Standing, folders: Folders) in
                let itsStanding = try self.standing(of: key, db)
                let itsFolders = try self.folders(of: key, db)
                return (standing: itsStanding, folders: itsFolders)
            }
            if let refusal = Self.refusal(found.standing, key) { return refusal }
            guard covers(found.folders, cwd: cwd) else {
                return .init(.unknownKey, "\(key.wire) does not work in this folder")
            }
            return nil
        } catch {
            return .init(.failed, "Watchtower could not check \(key.wire): \(error.localizedDescription)")
        }
    }

    static func refusal(_ standing: Standing, _ key: BrowserKey) -> BrowserWire.Failure? {
        switch standing {
        case .live: nil
        case .gone: .init(.unknownKey, "\(key.wire) is not live")
        case .notBig:
            .init(.unknownKey, "the agent browser works only in the main AI Chat and in workbench sessions, not in this chat")
        case .off:
            switch key {
            case .session: .init(.off, "the agent browser is off for this workbench")
            case .chat: .init(.off, "the agent browser is off for this chat")
            case .connect: .init(.off, "the agent browser is off for this connection")
            }
        }
    }

    // MARK: - Standing

    func standing(of key: BrowserKey, _ db: Database) throws -> Standing {
        switch key {
        case let .session(id):
            // `closed_at` is a retired column and `finished_at` is cleared by later
            // work: a session is over when the owner deletes it.
            guard let workbench = try Int64.fetchOne(db, sql: """
                SELECT project_id FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL
                """, arguments: [id]) else { return .gone }
            return try Bool.fetchOne(db, sql: "SELECT agent_browser FROM projects WHERE id = ?", arguments: [workbench])
                .map { $0 ? .live : .off } ?? .gone
        case let .chat(id):
            guard let type = try String.fetchOne(
                db, sql: "SELECT COALESCE(context_type, '') FROM chat_conversations WHERE id = ?", arguments: [id]
            ) else { return .gone }
            guard type.isEmpty else { return .notBig }
            let on = try Bool.fetchOne(db, sql: "SELECT chats FROM agent_browser_settings WHERE id = 1") ?? true
            return on ? .live : .off
        case let .connect(run):
            return connectRuns.isLive(run) ? .live : .gone
        }
    }

    // MARK: - Folder

    /// Where the key's agent may stand.
    private enum Folders {
        /// Anywhere under one of these, or at the same place in a worktree.
        case under([String])
        /// Exactly the chat's own folder.
        case exactly(String)
    }

    private func folders(of key: BrowserKey, _ db: Database) throws -> Folders {
        switch key {
        case let .session(id):
            guard let workbench = try Int64.fetchOne(db, sql: """
                SELECT project_id FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL
                """, arguments: [id]) else { return .under([]) }
            let rows = try Row.fetchAll(
                db, sql: "SELECT folder_path, removed_at FROM workbench_folders WHERE workbench_id = ?", arguments: [workbench]
            )
            if rows.isEmpty {
                return .under(try String.fetchAll(
                    db, sql: "SELECT folder_path FROM projects WHERE id = ?", arguments: [workbench]
                ))
            }
            return .under(rows.compactMap { row in
                let removed: String? = row["removed_at"]
                return removed == nil ? row["folder_path"] : nil
            })
        case let .chat(id):
            let dir = dbPath as NSString
            return .exactly([dir.deletingLastPathComponent, "chat-work", dir.lastPathComponent, String(id)].joined(separator: "/"))
        case .connect:
            // Never asked for: its token stands for the folder.
            return .under([])
        }
    }

    private func covers(_ folders: Folders, cwd: String) -> Bool {
        guard cwd.hasPrefix("/") else { return false }
        let here = BrowserPath.key(cwd)
        switch folders {
        case let .under(roots):
            let place = BrowserPath.key(BrowserPath.place(cwd, agentConfigDir: agentConfigDir))
            return roots.contains { root in
                BrowserPath.within(here, BrowserPath.key(root))
                    || BrowserPath.within(place, BrowserPath.key(BrowserPath.place(root, agentConfigDir: agentConfigDir)))
            }
        case let .exactly(folder):
            return here == BrowserPath.key(folder)
        }
    }
}

/// Go's folder rules (`folderKey`, `pathWithin`, `devpack.BrowserPlace`). Names
/// compare by their bytes: another case is no match, also on a case-insensitive
/// disk — `realpath` would fold it, so links are resolved here.
enum BrowserPath {
    /// `path` with its links resolved and cleaned; as given, cleaned, when a part
    /// of it is not there.
    static func key(_ path: String) -> String {
        resolvingLinks(path) ?? clean(path)
    }

    static func within(_ path: String, _ root: String) -> Bool {
        path == root || path.hasPrefix(root.hasSuffix("/") ? root : root + "/")
    }

    /// The main checkout of a linked worktree, else the folder itself.
    static func place(_ folder: String, agentConfigDir: String) -> String {
        guard agentConfigDir.isEmpty || agentConfigDir.hasPrefix("/") else { return folder }
        return mainCheckout(folder) ?? folder
    }

    /// Go's `filepath.Clean` for an absolute path.
    static func clean(_ path: String) -> String {
        var parts: [Substring] = []
        for part in path.split(separator: "/") where part != "." {
            if part == ".." {
                _ = parts.popLast()
            } else {
                parts.append(part)
            }
        }
        return "/" + parts.joined(separator: "/")
    }

    private static func resolvingLinks(_ path: String) -> String? {
        guard path.hasPrefix("/") else { return nil }
        var pending = path.split(separator: "/").map(String.init)
        var done: [String] = []
        var links = 0
        while !pending.isEmpty {
            let part = pending.removeFirst()
            if part == "." { continue }
            if part == ".." {
                _ = done.popLast()
                continue
            }
            let here = "/" + (done + [part]).joined(separator: "/")
            var info = stat()
            guard lstat(here, &info) == 0 else { return nil }
            guard info.st_mode & S_IFMT == S_IFLNK else {
                done.append(part)
                continue
            }
            links += 1
            guard links <= 255, let target = try? FileManager.default.destinationOfSymbolicLink(atPath: here) else { return nil }
            if target.hasPrefix("/") { done = [] }
            pending = target.split(separator: "/").map(String.init) + pending
        }
        return "/" + done.joined(separator: "/")
    }

    /// Follows a worktree's `.git` file to its main checkout, only when the
    /// administrative folder points back at this worktree: a planted `.git` file
    /// alone proves nothing.
    private static func mainCheckout(_ folder: String) -> String? {
        var top = clean(folder)
        var info = stat()
        while lstat(top + "/.git", &info) != 0 {
            guard top != "/" else { return nil }
            top = clean(top + "/..")
        }
        guard info.st_mode & S_IFMT == S_IFREG, let link = text(top + "/.git"), link.hasPrefix("gitdir:") else { return nil }
        let admin = absolute(trim(link.dropFirst("gitdir:".count)), in: top)
        guard let commonLink = text(admin + "/commondir") else { return nil }
        let common = absolute(trim(commonLink[...]), in: admin)
        guard common.hasSuffix("/.git"), let back = text(admin + "/gitdir") else { return nil }
        let backPath = trim(back[...])
        guard sameFile(backPath.hasPrefix("/") ? backPath : admin + "/" + backPath, top + "/.git") else { return nil }
        return clean(common + "/..")
    }

    private static func absolute(_ path: String, in folder: String) -> String {
        clean(path.hasPrefix("/") ? path : folder + "/" + path)
    }

    private static func trim(_ text: Substring) -> String {
        text.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func text(_ path: String) -> String? {
        FileManager.default.contents(atPath: path).flatMap { String(data: $0, encoding: .utf8) }
    }

    private static func sameFile(_ a: String, _ b: String) -> Bool {
        var first = stat()
        var second = stat()
        return stat(a, &first) == 0 && stat(b, &second) == 0
            && first.st_dev == second.st_dev && first.st_ino == second.st_ino
    }
}
