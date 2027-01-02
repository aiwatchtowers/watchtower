import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The Inbox's list panel (Inbox redesign spec §2, mockup §1), in the
/// Workbench sessions panel's style: "Inbox ⌄ <filter>" and "+", then
/// "Waiting for you (N)" as the ask stack (the selected row with its
/// buttons) with, under All, its rows older than 7 days folded at its end
/// ("▸ Older than 7 days · M", Home switches §8), Today as session rows,
/// Earlier folded ("Earlier ▸ N"), and last, under All, what the owner's
/// rules fold ("▸ Folded by your rules · N", quiet start spec §1.4) and the
/// line for the modules that are not set up (`InboxNotSetUpLine`, §2.4).
/// Groups, counts and rows are `InboxListModel`'s (Go's); nothing here
/// re-derives them. A click selects a row and marks its card read; the
/// automatic selection (`ActionStripViewModel.autoSelect`) never does.
struct InboxListPanel: View {
    let vm: ActionStripViewModel
    /// The moment the rows' times are told from; nil is now (design shots fix it).
    var now: Date?
    var onNewAutomation: () -> Void = {}
    var onOpenAux: (InboxAuxPane) -> Void = { _ in }
    var onCardAction: (InboxCardCommand) -> Void = { _ in }
    /// Needs approval's note's button (Turn On, Run History).
    var onApprovalsNote: () -> Void = {}
    /// A row was clicked: the panel takes the keyboard for its keys.
    var onRowClick: () -> Void = {}
    /// Needs approval's ⋯ (Edit the Look…, Turn Off/On, Run History); nil
    /// (tests, shots) draws none.
    var artifactMenu: InboxArtifactMenuModel?
    /// "Not set up" is open from the start (design shots).
    var showsNotSetUp = false
    /// Its modules, for the "Not set up" line; nil (tests) draws none.
    @Environment(AppState.self) private var appState: AppState?

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            InboxListSwitcher(
                vm: vm, onNewAutomation: onNewAutomation, onOpenAux: onOpenAux)
            if vm.listFilter == .needsApproval, let artifactMenu {
                InboxApprovalsMenuLine(menu: artifactMenu, isEnabled: vm.folderMenu.approvalsEnabled)
            }
            ScrollViewReader { proxy in
                GeometryReader { viewport in
                    ScrollView {
                        rows(proxy, viewport: viewport.size)
                    }
                    // A route's row (Earlier unfolded for it) comes into view,
                    // and the selected row when the list appears.
                    .onChange(of: vm.selectedEntryID) { _, id in
                        guard let id else { return }
                        withAnimation(Motion.panel) { proxy.scrollTo(id) }
                    }
                    // The Older fold opened for the selected row (a read aged it
                    // past 7 days): the row comes into view. The owner's own open
                    // of the fold leaves the list where it is.
                    .onChange(of: vm.olderScrollRequests) { _, _ in
                        guard let id = vm.selectedEntryID else { return }
                        withAnimation(Motion.panel) { proxy.scrollTo(id) }
                    }
                    .onAppear {
                        if let id = vm.selectedEntryID { proxy.scrollTo(id) }
                    }
                }
            }
        }
        .onAppear { vm.autoSelect() }
        .accessibilityIdentifier("inbox.listPanel")
    }

    private static let notSetUpID = "inbox.notSetUp"

    /// The list, at least as high as the panel, so that the last line stands
    /// at its bottom while the list is short.
    private func rows(_ proxy: ScrollViewProxy, viewport: CGSize) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if vm.listFilter == .needsApproval, let note = vm.approvalsNoteContent {
                NeedsApprovalNote(content: note, onPress: onApprovalsNote)
                    .padding(.horizontal, Spacing.regular)
            }
            let model = vm.listModel
            ForEach(model?.groups ?? [], id: \.group) { group in
                groupView(group)
            }
            if let folded = model?.folded {
                foldedGroup(folded)
            }
            if model?.groups.isEmpty ?? true, model?.folded == nil, vm.towerFeed != nil {
                Text("Nothing here")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity)
                    .padding(.top, Spacing.wide)
                    .accessibilityIdentifier("inbox.emptyList")
            }
            if vm.listFilter == .all, let store = appState?.modules {
                Spacer(minLength: 0)
                InboxNotSetUpLine(
                    store: store, setupState: vm.towerFeed?.setup, panelWidth: viewport.width, isUnfolded: showsNotSetUp
                ) {
                    withAnimation(Motion.panel) { proxy.scrollTo(Self.notSetUpID, anchor: .bottom) }
                }
                .id(Self.notSetUpID)
            }
        }
        .padding(.bottom, Spacing.regular)
        .frame(minHeight: viewport.height, alignment: .top)
    }

    @ViewBuilder
    private func groupView(_ group: InboxListGroup) -> some View {
        switch group.group {
        case .waiting:
            groupTitle("\(group.title) (\(group.count))")
            waitingRows(group)
            if let fold = group.olderFold {
                olderFold(fold)
            }
        case .earlier:
            PanelFoldButton(title: group.title, count: group.count, isFolded: !vm.showsEarlier,
                            help: vm.showsEarlier ? "Hide the earlier cards" : "Show the earlier cards") {
                vm.toggleEarlier()
            }
            .padding(.horizontal, Spacing.medium)
            .padding(.top, Spacing.regular)
            if vm.showsEarlier {
                sessionRows(group.entries)
            }
        default:
            HStack {
                groupTitle(group.title).textCase(.uppercase)
                Spacer(minLength: 0)
                Text("\(group.count)")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
                    .padding(.trailing, Spacing.medium)
            }
            sessionRows(group.entries)
        }
    }

    private func groupTitle(_ text: String) -> some View {
        Text(text)
            .font(.caption.weight(.semibold))
            .foregroundStyle(.secondary)
            .padding(.horizontal, Spacing.medium)
            .padding(.top, Spacing.regular)
            .accessibilityAddTraits(.isHeader)
    }

    /// The waiting rows, each card's "▸ N more threads" after its last shown
    /// row (P3a); an open fold keeps its "▾" to fold the rows again.
    @ViewBuilder
    private func waitingRows(_ group: InboxListGroup) -> some View {
        let entries = group.entries
        ForEach(Array(entries.enumerated()), id: \.element.id) { index, entry in
            waitingRow(entry)
            if index == entries.count - 1 || entries[index + 1].cardID != entry.cardID {
                threadFold(entry.cardID, group: group)
            }
        }
    }

    private func waitingRow(_ entry: InboxListEntry) -> some View {
        InboxWaitingRow(vm: vm, entry: entry, isSelected: vm.selectedEntryID == entry.id,
                        onCardAction: onCardAction) { select(entry) }
            .id(entry.id)
    }

    /// "▸ Older than 7 days · M" at the end of Waiting for you, in the
    /// thread fold's place and style; open ("▾"), the older rows follow,
    /// drawn and pressed like the others (no thread cap).
    @ViewBuilder
    private func olderFold(_ fold: InboxOlderFold) -> some View {
        foldLine("Older than 7 days · \(fold.count)", isOpen: fold.isOpen) { vm.toggleOlderFold() }
        .help(fold.isOpen ? "Hide the rows older than 7 days" : "Show the rows older than 7 days")
        .padding(.leading, PanelAskRow<EmptyView, EmptyView, EmptyModifier>.actionsIndent + Spacing.small)
        .padding(.top, Spacing.small)
        .accessibilityIdentifier("inbox.olderFold")
        if fold.isOpen {
            ForEach(fold.entries) { entry in
                waitingRow(entry)
            }
        }
    }

    /// "▸ Folded by your rules · N", the last thing in the list; open, its
    /// rows as session rows with their rule's label, then **Show 200 More**
    /// while the feed carries only the newest of them.
    @ViewBuilder
    private func foldedGroup(_ folded: InboxFoldedGroup) -> some View {
        foldLine(folded.label, isOpen: vm.foldedOpen) { vm.toggleFolded() }
            .padding(.horizontal, Spacing.medium)
            .padding(.top, Spacing.regular)
            .accessibilityIdentifier("inbox.folded")
        if vm.foldedOpen {
            sessionRows(folded.entries)
            if folded.more > 0 {
                Button("Show 200 More") { vm.showMoreFolded() }
                    .buttonStyle(.kitQuiet)
                    .font(.caption)
                    .padding(.horizontal, Spacing.medium)
                    .padding(.top, Spacing.small)
                    .accessibilityIdentifier("inbox.folded.more")
            }
        }
    }

    private func foldLine(_ title: String, isOpen: Bool, toggle: @escaping () -> Void) -> some View {
        Button(action: toggle) {
            HStack(spacing: Spacing.small) {
                Text(isOpen ? "▾" : "▸").font(.caption2)
                Text(title).font(.caption)
            }
        }
        .buttonStyle(.kitQuiet)
    }

    @ViewBuilder
    private func threadFold(_ cardID: String, group: InboxListGroup) -> some View {
        let shown = group.entries.filter { $0.cardID == cardID && $0.refKey != nil }.count
        if let fold = group.folds.first(where: { $0.cardID == cardID }) {
            foldButton(cardID, hidden: fold.hidden, isFolded: true)
        } else if vm.expandedThreadFolds.contains(cardID), shown > InboxListModel.threadRowsShown {
            foldButton(cardID, hidden: shown - InboxListModel.threadRowsShown, isFolded: false)
        }
    }

    private func foldButton(_ cardID: String, hidden: Int, isFolded: Bool) -> some View {
        PanelFoldButton(title: "", count: hidden, unit: hidden == 1 ? "more thread" : "more threads",
                        isFolded: isFolded, help: isFolded ? "Show every thread" : "Show fewer threads") {
            vm.toggleThreadFold(cardID)
        }
        .padding(.leading, PanelAskRow<EmptyView, EmptyView, EmptyModifier>.actionsIndent + Spacing.small)
    }

    private func sessionRows(_ entries: [InboxListEntry]) -> some View {
        ForEach(entries) { entry in
            InboxSessionRow(vm: vm, entry: entry, isSelected: vm.selectedEntryID == entry.id) { select(entry) }
                .id(entry.id)
            if entry.refKey != nil {
                InboxRowFailure(vm: vm, entryID: entry.id)
                    .controlSize(.small)
                    .padding(.horizontal, Spacing.medium)
            }
        }
    }

    private func select(_ entry: InboxListEntry) {
        onRowClick()
        Task { await vm.selectListEntry(entry.id, byOwner: true) }
    }
}

/// Needs approval's ⋯ under the list's header (the folder column's row ⋯
/// before): Edit the Look…, Turn Off or On, Run History, and why its last
/// press failed. Off while one of its presses runs.
struct InboxApprovalsMenuLine: View {
    let menu: InboxArtifactMenuModel
    let isEnabled: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.compact) {
                Text("Needs approval").font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                if menu.approvalsPressing {
                    ProgressView().controlSize(.mini)
                }
                Spacer(minLength: 0)
                InboxMoreMenu(
                    entries: InboxArtifactMenuContent.approvalsEntries(isEnabled: isEnabled),
                    help: "Needs approval Options"
                ) { command in Task { await menu.performApprovals(command) } }
                // A press runs (and `performApprovals` takes no other): the whole menu waits.
                .disabled(menu.approvalsPressing)
            }
            if let error = menu.approvalsError {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.bottom, Spacing.small)
        .accessibilityIdentifier("inbox.approvalsMenu")
    }
}
