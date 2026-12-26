import Foundation

/// Where a new plain terminal (a `kind = shell` session) starts (spec
/// 2026-11-27 workbench shell session, rules 3–4, as changed by #3653): the directory it opens in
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

    /// The root of the bench folder a new agent session would start in for
    /// `context` (⌘T's folder for the top entry), never an agent's worktree:
    /// a shell left there keeps the worktree from being cleaned up (#3653).
    /// A folder that left the bench, or one this bench does not hold,
    /// resolves to home. `workbenchPath` is the workbench's own folder
    /// (`projects.folder_path`), used while `bench` is unread or the
    /// workbench has no folder row. The root itself is not checked: a missing
    /// one is refused at launch as for any session.
    package static func resolve(
        context: NewSessionFolder.Context, workbenchPath: String, bench: BenchFolders?
    ) -> Self {
        guard let bench, let home = bench.home else { return Self(folderPath: workbenchPath, workbenchFolderID: nil) }
        let wanted = NewSessionFolder.folderID(for: context, homeFolderID: home.id)
        let resolved = NewSessionFolder.resolve(wanted, folders: bench)
        guard resolved.folderID != home.id, let folder = bench.folder(resolved.folderID) else {
            return Self(folderPath: home.folderPath, workbenchFolderID: nil, notice: resolved.notice)
        }
        return Self(folderPath: folder.folderPath, workbenchFolderID: folder.id, notice: resolved.notice)
    }
}
