import Foundation
import GRDB
import WatchtowerCore

/// Who may have a browser: the session or chat behind a key, the switch that
/// governs it, and the folder the caller must stand in. The Swift twin of Go's
/// `browserSession`, `ChatSwitchFor` and `ResolveChatWorkbench`; the CLI checks
/// first, the app checks again.
struct BrowserIdentity: Sendable {
    let pool: DatabasePool
    /// The workspace database's path (a chat's own folder is next to it).
    let dbPath: String
    var claudeConfigDir = ProcessInfo.processInfo.environment["CLAUDE_CONFIG_DIR"] ?? ""

    enum Standing: Equatable, Sendable {
        case live
        /// The session or chat is gone, or its workbench is.
        case gone
        case off
    }

    /// The refusal for a hello, nil when the caller may go on. A failed read
    /// refuses: it is never taken for "allowed" or for "not found".
    func refusal(of key: BrowserKey, cwd: String) -> BrowserWire.Failure? {
        do {
            let (standing, folders) = try pool.read { db in
                (try standing(of: key, db), try folders(of: key, db))
            }
            if let refusal = Self.refusal(standing, key) { return refusal }
            guard try covers(folders, cwd: cwd) else {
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
        case .off:
            switch key {
            case .session: .init(.off, "the agent browser is off for this workbench")
            case .chat: .init(.off, "the agent browser is off for this chat")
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
            return try workbenchStanding(workbench, db) ?? .gone
        case let .chat(id):
            guard let chat = try chat(id, db) else { return .gone }
            if let workbench = try workbench(of: chat, db) {
                return try workbenchStanding(workbench, db) ?? .gone
            }
            let on = try Bool.fetchOne(db, sql: "SELECT chats FROM agent_browser_settings WHERE id = 1") ?? true
            return on ? .live : .off
        }
    }

    private func workbenchStanding(_ id: Int64, _ db: Database) throws -> Standing? {
        try Bool.fetchOne(db, sql: "SELECT agent_browser FROM projects WHERE id = ?", arguments: [id])
            .map { $0 ? .live : .off }
    }

    private struct Chat {
        let type: String
        let context: String
    }

    private func chat(_ id: Int64, _ db: Database) throws -> Chat? {
        guard let row = try Row.fetchOne(
            db, sql: "SELECT context_type, context_id FROM chat_conversations WHERE id = ?", arguments: [id]
        ) else { return nil }
        let type: String? = row["context_type"]
        let context: String? = row["context_id"]
        return Chat(type: type ?? "", context: (context ?? "").trimmingCharacters(in: .whitespacesAndNewlines))
    }

    /// The existing workbench a chat works on; nil for a chat with none. The
    /// same rule as Go's `ResolveChatWorkbench` with `ChatSwitchFor`'s hint.
    private func workbench(of chat: Chat, _ db: Database) throws -> Int64? {
        let fields = chat.context.split(separator: ":", omittingEmptySubsequences: false).map(String.init)
        let named: Int64?
        switch chat.type {
        case "target", "watchman_goal":
            named = try workbench(in: "targets", id: chat.context, db)
        case "automation":
            named = try workbench(in: "automations", id: chat.context, db)
        case "spec_review_thread", "owner_ask_explain":
            // "<workbench>:<ask>[:<item>]": the ask decides, not the leading id.
            named = fields.count > 1 ? try workbench(in: "owner_asks", id: fields[1], db) : nil
        case "review_reviewer":
            named = fields.first.flatMap(Self.rowID)
        case "automation_draft":
            named = AutomationDraftRows.workbenchID(fromContextID: chat.context)
        default:
            named = nil
        }
        guard let named else { return nil }
        return try Int64.fetchOne(db, sql: "SELECT id FROM projects WHERE id = ?", arguments: [named])
    }

    private func workbench(in table: String, id raw: String, _ db: Database) throws -> Int64? {
        guard let id = Self.rowID(raw) else { return nil }
        return try Int64.fetchOne(db, sql: "SELECT project_id FROM \(table) WHERE id = ?", arguments: [id])
    }

    private static func rowID(_ raw: String) -> Int64? {
        Int64(raw.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0 > 0 ? $0 : nil }
    }

    // MARK: - Folder

    /// Where the key's agent may stand.
    private enum Folders {
        /// Anywhere under one of these, or at the same place in a worktree.
        case under([String])
        /// Exactly the chat's folder: `home` while it is a folder on disk, else `own`.
        case exactly(home: String?, own: String)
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
            let own = [dir.deletingLastPathComponent, "chat-work", dir.lastPathComponent, String(id)].joined(separator: "/")
            guard let chat = try chat(id, db), let workbench = try workbench(of: chat, db) else {
                return .exactly(home: nil, own: own)
            }
            let home = try String.fetchOne(db, sql: """
                SELECT f.folder_path FROM workbench_folders f JOIN projects p ON p.id = f.workbench_id
                WHERE f.workbench_id = ?
                ORDER BY (f.removed_at IS NULL AND f.folder_path = p.folder_path COLLATE NOCASE) DESC, f.position, f.id
                LIMIT 1
                """, arguments: [workbench])
            return .exactly(home: home, own: own)
        }
    }

    private func covers(_ folders: Folders, cwd: String) throws -> Bool {
        guard cwd.hasPrefix("/") else { return false }
        let here = BrowserPath.key(cwd)
        switch folders {
        case let .under(roots):
            let place = BrowserPath.key(BrowserPath.place(cwd, claudeConfigDir: claudeConfigDir))
            return roots.contains { root in
                BrowserPath.within(here, BrowserPath.key(root))
                    || BrowserPath.within(place, BrowserPath.key(BrowserPath.place(root, claudeConfigDir: claudeConfigDir)))
            }
        case let .exactly(home, own):
            if let home, try BrowserPath.isFolder(home) { return here == BrowserPath.key(home) }
            return here == BrowserPath.key(own)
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
    static func place(_ folder: String, claudeConfigDir: String) -> String {
        guard claudeConfigDir.isEmpty || claudeConfigDir.hasPrefix("/") else { return folder }
        return mainCheckout(folder) ?? folder
    }

    /// Whether `path` is a folder on disk; a failed check that is not "absent" throws.
    static func isFolder(_ path: String) throws -> Bool {
        var info = stat()
        guard stat(path, &info) == 0 else {
            if errno == ENOENT || errno == ENOTDIR { return false }
            throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO)
        }
        return info.st_mode & S_IFMT == S_IFDIR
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
