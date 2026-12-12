import SwiftUI
import WatchtowerCore

/// `📁 watchtower ● ▾` on a session strip (spec 2026-12-09
/// workbench-header-compact §2): the folder the session works in, on every
/// strip, in place of the folder, worktree and branch crumbs. On the strip
/// whose session sets the page's code root it opens the branch popover
/// (`WorkbenchBranchPopover`, unchanged) under a block naming the branch, its
/// counters and the worktree; the branch's signals stay on the chip — an
/// orange dot for uncommitted changes, a mark for a switch waiting on the
/// owner, a warning for a status that could not be read, a spinner while a
/// switch runs. Any other strip shows the folder only.
struct WorkbenchFolderChip: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let sessionID: Int64
    /// This strip's session sets the page's code root: the chip opens the
    /// branch popover and carries the branch's signals.
    let ownsCodeRoot: Bool
    @State private var showsPopover = false

    var body: some View {
        // A popover left open when the button goes must not reopen by
        // itself when the button comes back.
        chip.onChange(of: offersButton) { _, offered in
            if !offered { showsPopover = false }
        }
    }

    private var offersButton: Bool {
        guard ownsCodeRoot, let status = vm.gitStatus[vm.activeCodeRoot(project: project)] else { return false }
        return WorkbenchBranchPresentation.showsButton(status)
    }

    @ViewBuilder private var chip: some View {
        let own = vm.stripFolderName(sessionID: sessionID, project: project)
        let trail = vm.stripTrail(sessionID: sessionID, project: project, folder: own)
        if ownsCodeRoot {
            let root = vm.activeCodeRoot(project: project)
            // Named by the root its menu acts on (a FILES-selected root in
            // another bench folder), and the worktree block only for the
            // session's own root.
            let name = vm.folderChipName(sessionID: sessionID, project: project, actingOn: root)
            let place = Self.headerPlace(
                vm.headerPlace(projectID: project.id), root: root,
                sessionRoot: vm.codeRoot(sessionID: sessionID, project: project)
            )
            let ownerTrail = name == own ? trail : name
            let status = vm.gitStatus[root]
            if let status, WorkbenchBranchPresentation.showsButton(status) {
                Button {
                    // A pending confirmation shows as the popover's dialog.
                    showsPopover.toggle()
                } label: {
                    label(name: name, root: root, status: status, opens: true)
                }
                .buttonStyle(.borderless)
                .help(ownerTrail + "\n" + WorkbenchBranchPresentation.buttonHelp(
                    status, staleError: vm.gitStatusErrors[root],
                    pendingBranch: vm.pendingBranchConfirmation[root]?.branch,
                    stashEntry: vm.gitStashNotes[root]?.entry
                ))
                .accessibilityLabel("Folder \(name), branch \(WorkbenchBranchPresentation.label(status).text)")
                .popover(isPresented: $showsPopover, arrowEdge: .bottom) {
                    VStack(alignment: .leading, spacing: 0) {
                        WorkbenchFolderPopoverHeader(status: status, place: place)
                        Divider()
                        WorkbenchBranchPopover(vm: vm, project: project, root: root)
                    }
                    .popoverSurface()
                }
            } else {
                label(name: name, root: root, status: nil, opens: false)
                    .help(Self.noButtonHelp(trail: ownerTrail, error: vm.gitStatusErrors[root],
                                            note: vm.gitScopeNotes[root]))
            }
        } else {
            SessionFolderLabel(name: own, font: .caption)
                .help(trail)
        }
    }

    /// The popover header's worktree, only when it is the folder the menu
    /// acts on: a FILES root in another folder, or a session whose worktree
    /// lookup fell back to the main checkout, gets none, so the header never
    /// names a worktree over a menu that switches another checkout. A
    /// removed worktree (no folder) still says so.
    static func headerPlace(
        _ place: (label: SessionPlacePresentation.PlaceLabel, folder: URL?)?,
        root: CodeRoot,
        sessionRoot: CodeRoot
    ) -> (label: SessionPlacePresentation.PlaceLabel, folder: URL?)? {
        guard let place, root == sessionRoot else { return nil }
        guard let folder = place.folder else { return place }
        return folder.standardizedFileURL.path == root.folder.standardizedFileURL.path ? place : nil
    }

    /// The tooltip of a chip with no branch popover: the trail, then why
    /// (the status could not be read, or Go did not place the folder).
    static func noButtonHelp(trail: String, error: String?, note: String?) -> String {
        [trail, error.map { "Git status unavailable — \($0)" }, note].compactMap(\.self).joined(separator: "\n")
    }

    private func label(name: String, root: CodeRoot, status: WorkbenchGitStatus?, opens: Bool) -> some View {
        HStack(spacing: Spacing.tight) {
            SessionFolderLabel(name: name, font: .caption)
            if status?.dirty == true {
                Circle()
                    .fill(.orange)
                    .frame(width: 6, height: 6)
                    .accessibilityLabel("Uncommitted changes")
            }
            if vm.pendingBranchConfirmation[root] != nil {
                Image(systemName: "questionmark.circle.fill")
                    .font(.caption2)
                    .foregroundStyle(.orange)
                    .accessibilityLabel("A branch switch waits for your confirmation")
            }
            if vm.gitStatusErrors[root] != nil {
                Image(systemName: "exclamationmark.triangle")
                    .font(.caption2)
                    .foregroundStyle(.orange)
                    .accessibilityLabel(status == nil ? "Git status unavailable" : "Status may be out of date")
            } else if status == nil, vm.gitScopeNotes[root] != nil {
                Image(systemName: "info.circle")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .accessibilityLabel("Branch menu unavailable")
            }
            if vm.switchingBranch[root] != nil {
                ProgressView().controlSize(.mini)
            } else if opens {
                Image(systemName: "chevron.down")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }
        }
        .contentShape(Rectangle())
    }
}

/// The block over the branch popover the folder chip opens: the branch with
/// its uncommitted mark and counters, and the worktree the session works in
/// (a click shows it in Finder) — what the strip's crumbs showed before.
struct WorkbenchFolderPopoverHeader: View {
    let status: WorkbenchGitStatus
    /// The session's worktree (`headerPlace`); nil in the main folder.
    let place: (label: SessionPlacePresentation.PlaceLabel, folder: URL?)?

    var body: some View {
        let label = WorkbenchBranchPresentation.label(status)
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.small) {
                Image(systemName: "arrow.triangle.branch").foregroundStyle(.secondary)
                if label.style == .detachedHash {
                    Text(label.text).foregroundStyle(.secondary).monospaced().lineLimit(1)
                } else {
                    Text(label.text).bold().lineLimit(1).truncationMode(.middle)
                }
                if status.dirty {
                    Circle()
                        .fill(.orange)
                        .frame(width: 6, height: 6)
                        .accessibilityLabel("Uncommitted changes")
                }
                if let counters = WorkbenchBranchPresentation.counters(status) {
                    Text(counters).foregroundStyle(.secondary).monospacedDigit()
                }
            }
            if let place {
                if let folder = place.folder {
                    Button {
                        NSWorkspace.shared.activateFileViewerSelecting([folder])
                    } label: {
                        HStack(spacing: Spacing.small) {
                            SessionPlaceLine(label: place.label, font: .caption)
                            Text("Show in Finder").font(.caption).foregroundStyle(Color.accentColor)
                        }
                    }
                    .buttonStyle(.plain)
                    .help("\(place.label.help)\nShow in Finder")
                } else {
                    SessionPlaceLine(label: place.label, font: .caption)
                }
            }
        }
        .font(.callout)
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
