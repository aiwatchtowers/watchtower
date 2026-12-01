import Foundation

/// Where a new plain terminal (a `kind = shell` session) starts (spec
/// 2026-11-27 workbench shell session, rules 3–4): the directory it opens in
/// and the bench folder its row records. A folder id of nil is the home
/// folder (`TerminalSessionQueries.create` stores home's id for it).
/// `notice`: the start notice when the folder asked for left the bench (the
/// agent path's wording, `NewSessionFolder.resolve`); nil otherwise.
package struct NewShellPlace: Equatable, Sendable {
    package let folderPath: String
    package let workbenchFolderID: Int64?
    package let notice: String?

    package init(folderPath: String, workbenchFolderID: Int64?, notice: String? = nil) {
        self.folderPath = folderPath
        self.workbenchFolderID = workbenchFolderID
        self.notice = notice
    }

    package enum Context: Sendable {
        /// The page's context session (the one ⌘T's `shortcutFolder` picks):
        /// the shell opens where it works, its own worktree included.
        case session(folderPath: String, workbenchFolderID: Int64?)
        /// No session in context, or an `in <folder>` entry: the folder a new
        /// agent session would start in, resolved as ⌘T resolves it.
        case folder(NewSessionFolder.Context)
    }

    /// `workbenchPath` is the workbench's own folder (`projects.folder_path`),
    /// used while `bench` is unread or the workbench has no folder row. A
    /// session path that is gone falls back, with no notice (owner-approved),
    /// to the root of that session's bench folder (home when it left the
    /// bench). A folder entry that left the bench opens in home with the
    /// notice saying so. A bench
    /// folder's own root is not checked: a missing one is refused at launch
    /// as for any session.
    package static func resolve(
        context: Context, workbenchPath: String, bench: BenchFolders?, fileExists: (String) -> Bool
    ) -> Self {
        switch context {
        case let .session(path, folderID):
            if fileExists(path) { return Self(folderPath: path, workbenchFolderID: folderID) }
            let root = benchRoot(workbenchPath, bench) { home in folderID ?? home }
            return Self(folderPath: root.folderPath, workbenchFolderID: root.workbenchFolderID)
        case let .folder(folderContext):
            return benchRoot(workbenchPath, bench) { NewSessionFolder.folderID(for: folderContext, homeFolderID: $0) }
        }
    }

    /// The root of the bench folder `wanted(homeID)` names, placed through
    /// `NewSessionFolder.resolve` (a folder that left the bench, or one this
    /// bench does not hold, resolves to home), with its notice.
    private static func benchRoot(
        _ workbenchPath: String, _ bench: BenchFolders?, wanted: (Int64) -> Int64
    ) -> Self {
        guard let bench, let home = bench.home else { return Self(folderPath: workbenchPath, workbenchFolderID: nil) }
        let resolved = NewSessionFolder.resolve(wanted(home.id), folders: bench)
        guard resolved.folderID != home.id, let folder = bench.folder(resolved.folderID) else {
            return Self(folderPath: home.folderPath, workbenchFolderID: nil, notice: resolved.notice)
        }
        return Self(folderPath: folder.folderPath, workbenchFolderID: folder.id, notice: resolved.notice)
    }
}
