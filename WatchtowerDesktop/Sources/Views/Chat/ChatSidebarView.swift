import AppKit
import ChatUI
import ChatWire
import Combine
import SwiftUI
import WatchtowerCore

/// History on the left (spec 2026-10-26 §6): Waiting for you (cards) /
/// Pinned / Recent / the folded "▸ N older", with rename, pin, archive, delete. The header switches
/// between All chats and one project (§4); a project's first row is its
/// Project overview.
/// Shaped like the Workbench sessions panel: section labels in the app
/// sidebar's style, rows as tabs, and the chat (or project page) on screen
/// is a tab that runs on into the conversation beside it (`panelTab`, with
/// `ChatSplitView` putting the panel on `panelSurface()`).
struct ChatSidebarView: View {
    @Bindable var historyVM: ChatPanelModel
    let chatVM: ChatViewModel
    let onNewChat: () -> Void
    let onArchive: (Int64) -> Void
    let onDelete: (Int64) -> Void
    /// ✕ / ⌘⌫ on a chat that neither answers nor waits: deleted at once with
    /// Undo (`ChatPanelModel.deleteWithUndo`); the split view lands
    /// when it was the chat on screen.
    var onQuickDelete: (Int64) -> Void = { _ in }
    /// The width the panel is drawn at: a narrow row drops its project's name.
    var panelWidth = ChatPanelLayout.defaultWidth
    @Environment(\.controlActiveState) private var controlActiveState
    @State private var renaming: ChatList.Conversation?
    @State private var renameText = ""
    @State private var deleting: ChatList.Conversation?
    /// The panel holds the keyboard (`SessionsPanelKeyView`, spec §5.4).
    @State private var hasKeyboard = false
    /// The row under the mouse: its ✕ shows.
    @State private var hoveredRow: Int64?
    /// The history follows the selected chat (board #561), view-local.
    @State private var scroll = PanelSelectionScrollPolicy<Int64>()

    var body: some View {
        let conversationIDs = historyVM.visibleRowIDs
        VStack(spacing: 0) {
            ChatPanelHeader(historyVM: historyVM, projectName: levelProjectName, actions: headerActions)
            // No List selection: its highlight would draw over the tab. The
            // tab follows `historyVM.selectedConversationID`, a row opens on
            // its own click (VoiceOver has the row's action) and sends the
            // keyboard to the composer.
            // Labels are rows, not Section headers: a header draws the plain
            // list's band. The list follows the selected chat, which may be
            // selected before it is listed (the policy keeps it pending).
            ScrollViewReader { proxy in
                List {
                    if let projectID = historyVM.resolvedLevel.projectID { projectOverviewRow(projectID) }
                    ForEach(historyVM.sections) { section in
                        if section.kind == .older {
                            olderHeader(count: section.items.count)
                            // Folded: only the chat on screen, pinned under the header.
                            ForEach(historyVM.olderExpanded ? section.items : historyVM.pinnedOlderRow.map { [$0] } ?? []) {
                                chatRow($0)
                            }
                        } else if section.kind == .waiting {
                            let waiting = section.items.filter { !historyVM.isAnswered($0.id) }.count
                            let title = section.kind.title.uppercased()
                            sectionLabel(Text(waiting == 0 ? title : "\(title) · \(waiting)"))
                            ForEach(section.items) { waitingCard($0) }
                        } else {
                            sectionLabel(Text(section.kind.title.uppercased()))
                            ForEach(section.items) { chatRow($0) }
                        }
                    }
                }
                // Sits in a plain HStack (ChatView's ChatSplitView), not a
                // NavigationSplitView column — see panelListStyle. The panel's
                // colour and edge line are `panelSurface()`'s, behind the tabs.
                .clearPlainList()
                // ↑ ↓ Return ⌘⌫ ⌘Z once a click on the list's empty space, a
                // label, the older header, a ✕ or Undo gave the panel the
                // keyboard (the sessions panel's key view, spec §5.4).
                .background(SessionsPanelKeyView(
                    keyboardRequest: historyVM.panelKeyboardSerial,
                    onCommand: performPanelKey
                ) { has in
                    hasKeyboard = has
                    if has { historyVM.enterPanelKeyboard() }
                })
                .onChange(of: historyVM.panelCursor) { _, id in
                    if hasKeyboard { proxy.followSelection(id) }
                }
                .onChange(of: historyVM.selectedConversationID, initial: true) { _, id in
                    proxy.followSelection(scroll.panelScrollTarget(selecting: id, rows: conversationIDs))
                }
                // The Project overview row is keyed by a string, never a chat id.
                .onChange(of: conversationIDs) { _, ids in
                    proxy.followSelection(scroll.panelScrollTarget(rows: ids))
                }
            }
            // The delete's Undo in its own bar under the list: it covers no
            // row, and only its Undo hands the panel the keyboard.
            ChatDeleteToast(historyVM: historyVM)
            if let error = historyVM.lastError {
                Text(error).font(.caption).foregroundStyle(.red).padding(8)
            }
        }
        // The rows hold still under the pointer (`ChatPanelModel.pointerInside`), in the key window only: a window
        // that closes, hides or goes to the back may never see the pointer leave.
        .onContinuousHover { phase in
            switch phase {
            case .active: if controlActiveState == .key { historyVM.pointerInside = true }
            case .ended: historyVM.pointerInside = false
            }
        }
        .onChange(of: controlActiveState) { _, state in
            if state != .key { historyVM.releaseFreeze() }
        }
        .onReceive(Self.windowLeft) { _ in historyVM.releaseFreeze() }
        // The tab left (or the panel hidden): the waiting delete commits.
        .onDisappear {
            historyVM.releaseFreeze()
            Task { await historyVM.list.commitPendingDelete() }
        }
        .alert("Rename Chat", isPresented: Binding(get: { renaming != nil }, set: { if !$0 { renaming = nil } })) {
            TextField("Title", text: $renameText)
            Button("Save") {
                if let conv = renaming {
                    let title = renameText
                    Task { await historyVM.list.rename(conv.id, title) }
                }
            }
            Button("Cancel", role: .cancel) {}
        }
        .alert("Delete Chat?", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } })) {
            Button("Delete", role: .destructive) {
                if let conv = deleting { onDelete(conv.id) }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("This conversation will be permanently deleted.")
        }
    }

    /// A window resigned key or closes, or the app hides. Any window's: one release too many only lets the rows
    /// settle, and the next move freezes them again.
    private static let windowLeft = Publishers.MergeMany(
        [NSWindow.didResignKeyNotification, NSWindow.willCloseNotification, NSApplication.didHideNotification]
            .map { NotificationCenter.default.publisher(for: $0) }
    )

    /// The level's project name; nil at All chats. A project not (yet) in
    /// `chatVM.projects` — just created, reloading — still reads as one.
    private var levelProjectName: String? {
        guard let id = historyVM.resolvedLevel.projectID else { return nil }
        return chatVM.projects.first { $0.id == id }?.name ?? "Project"
    }

    private var headerActions: ChatPanelHeaderActions {
        ChatPanelHeaderActions(
            newChat: onNewChat,
            selectProject: selectProject,
            newProject: {
                historyVM.selectedConversationID = nil
                Task {
                    if let id = await chatVM.createProject(name: "") { historyVM.selectLevel(.project(id)) }
                }
            },
            showAll: { historyVM.selectLevel(.all) }
        )
    }

    /// A project's first row (spec §4): its page, the tab while it is on
    /// screen. Keyed apart from the chats, whose ids also count from 1.
    private func projectOverviewRow(_ projectID: Int64) -> some View {
        Label("Project overview", systemImage: "folder")
            .lineLimit(1)
            .panelTab(isSelected: chatVM.openProjectID == projectID)
            .onTapGesture { open(projectID) }
            .accessibilityAddTraits(.isButton)
            .accessibilityAction { open(projectID) }
            .id("project-overview-\(projectID)")
    }

    /// A chat that waits for an approval, as a card: a click or Open opens it; the menu and the keys are a row's.
    private func waitingCard(_ conv: ChatList.Conversation) -> some View {
        let hasCursor = hasKeyboard && historyVM.panelCursor == conv.id
        let content = ChatWaitingCardContent(conv, answered: historyVM.isAnswered(conv.id), now: historyVM.now())
        return ChatWaitingCard(content: content, isSelected: historyVM.selectedConversationID == conv.id) { select(conv.id) }
            .overlay { if hasCursor { cursorRing(radius: Radius.row) } }
            .onTapGesture { select(conv.id) }
            .accessibilityAddTraits(hasCursor ? .isSelected : [])
            .accessibilityAction(named: "Delete") { quickDelete(conv) }
            .contextMenu { menu(conv) }
            // The list keeps its own margin at the sides: the card's edges lie on the tabs'.
            .listRowInsets(EdgeInsets(top: Spacing.tight, leading: 0, bottom: Spacing.tight, trailing: 0))
            .listRowBackground(Color.clear)
            .listRowSeparator(.hidden)
    }

    /// The panel cursor's outline.
    private func cursorRing(radius: CGFloat) -> some View {
        RoundedRectangle(cornerRadius: radius)
            .strokeBorder(Color.accentColor, lineWidth: 2)
            .allowsHitTesting(false)
    }

    /// A chat's row (`ChatSidebarRow`: its state dot, title and counts, the line under it and its age). The ✕ shows while the row is hovered or under the panel
    /// cursor, and only when the chat neither answers nor waits (spec §5.3).
    private func chatRow(_ conv: ChatList.Conversation) -> some View {
        let hasCursor = hasKeyboard && historyVM.panelCursor == conv.id
        let quickDeletable = conv.state != .answering && conv.state != .waiting
        return HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            ChatSidebarRow(
                content: ChatSidebarRow.content(
                    conv, now: historyVM.now(),
                    showsProject: historyVM.level == .all && ChatPanelLayout.showsProject(width: panelWidth)
                ),
                counts: ChatRowCounts(conv)
            )
            if quickDeletable, hasCursor || hoveredRow == conv.id {
                ChatRowDeleteButton {
                    historyVM.requestPanelKeyboard()
                    quickDelete(conv)
                }
            }
        }
            .overlay { if hasCursor { cursorRing(radius: Radius.control) } }
            .panelTab(isSelected: historyVM.selectedConversationID == conv.id)
            .onTapGesture { select(conv.id) }
            .onHover { inside in
                if inside {
                    hoveredRow = conv.id
                } else if hoveredRow == conv.id {
                    hoveredRow = nil
                }
            }
            .accessibilityAddTraits(hasCursor ? [.isButton, .isSelected] : .isButton)
            .accessibilityAction { select(conv.id) }
            .accessibilityAction(named: "Delete") { quickDelete(conv) }
            .contextMenu { menu(conv) }
    }

    /// At once with Undo, or — while it answers or waits — the alert.
    private func quickDelete(_ conv: ChatList.Conversation) {
        if historyVM.deleteWithUndo(conv.id) {
            onQuickDelete(conv.id)
        } else {
            deleting = conv
        }
    }

    /// What each panel key does (spec §5.4); true when it was taken. Esc
    /// lets the keyboard go; ⌘Z with nothing to undo passes on.
    private func performPanelKey(_ command: SessionsPanelKeyView.Command) -> Bool {
        switch command {
        case .cursorUp:
            historyVM.movePanelCursor(-1)
        case .cursorDown:
            historyVM.movePanelCursor(1)
        case .openCursor:
            if let id = historyVM.listedPanelCursor { historyVM.selectedConversationID = id }
        case .handBack:
            return false
        case .deleteCursor:
            if let id = historyVM.listedPanelCursor, let conv = historyVM.rows.first(where: { $0.id == id }) {
                quickDelete(conv)
            }
        case .undoDelete:
            return historyVM.undoPendingDelete() != nil
        }
        return true
    }

    /// The older group's header, "▸ N older" (spec §6), the sessions
    /// panel's "▸ N finished": a click opens or folds it, remembered per level.
    private func olderHeader(count: Int) -> some View {
        PanelFoldHeader(count: count, label: "older", itemName: "chat", expanded: historyVM.olderExpanded) {
            historyVM.olderExpanded.toggle()
            historyVM.requestPanelKeyboard()
        }
        .padding(.top, Spacing.regular)
    }

    /// A section's label row (PINNED, RECENT…) in the app sidebar's
    /// style, aligned with the tabs' text.
    private func sectionLabel(_ title: Text) -> some View {
        HStack(spacing: Spacing.small) {
            title
                .sidebarSectionLabel()
                .accessibilityAddTraits(.isHeader)
            Spacer(minLength: Spacing.small)
        }
        .contentShape(Rectangle())
        .onTapGesture { historyVM.requestPanelKeyboard() }
        .frame(minHeight: 18)
        .padding(.top, 8)
        .padding(.bottom, 2)
        .listRowInsets(EdgeInsets(top: 0, leading: 6, bottom: 0, trailing: 6))
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
    }

    /// A row click: the chat opens and the composer takes the keyboard.
    private func select(_ conversationID: Int64) {
        historyVM.selectedConversationID = conversationID
        chatVM.requestComposerFocus()
    }

    /// A project picked in the switcher: its level. The chat on screen stays
    /// when the project lists it; otherwise (another project's chat, the
    /// landing, another page) the project's overview opens, so the detail
    /// is always a listed tab.
    private func selectProject(_ projectID: Int64) {
        historyVM.selectLevel(.project(projectID))
        let shown = historyVM.selectedConversationID
        if shown == nil || !historyVM.rows.contains(where: { $0.id == shown }) { open(projectID) }
    }

    private func open(_ projectID: Int64) {
        historyVM.selectedConversationID = nil
        chatVM.openProject(projectID)
    }

    @ViewBuilder
    private func menu(_ conv: ChatList.Conversation) -> some View {
        Button("Rename…") {
            renameText = conv.title
            renaming = conv
        }
        Button(conv.pinned ? "Unpin" : "Pin") { Task { await historyVM.pin(conv.id) } }
        if !chatVM.projects.isEmpty || conv.project != nil {
            Menu("Move to Project") {
                Button("None") { Task { await chatVM.moveConversation(conv.id, toProject: nil) } }
                    .disabled(conv.project == nil)
                ForEach(chatVM.projects) { project in
                    Button(project.name) { Task { await chatVM.moveConversation(conv.id, toProject: project.id) } }
                        .disabled(conv.project?.id == project.id)
                }
            }
        }
        Button("Archive") { onArchive(conv.id) }
        Divider()
        Button("Delete…", role: .destructive) { deleting = conv }
    }
}

/// The panel's column beside the conversation, resized by its edge as the Workbench's sessions panel is. A window
/// without the room draws it narrower (`ChatPanelLayout.width`); the owner's width stays stored.
struct ChatPanelColumn<Panel: View>: View {
    /// What the panel and the conversation share.
    let roomWidth: CGFloat
    @ViewBuilder let panel: (_ width: Double) -> Panel

    @AppStorage(ChatPanelLayout.widthKey) private var storedWidth = ChatPanelLayout.defaultWidth
    /// The width under an edge drag; nil otherwise.
    @State private var dragWidth: Double?

    private var available: Double {
        Double(roomWidth - PanelResizeHandle.thickness) - ChatPanelLayout.conversationMinimum
    }

    var body: some View {
        let width = ChatPanelLayout.width(stored: dragWidth ?? storedWidth, available: available)
        panel(width)
            .frame(width: width)
            // Its edge line lies under the tabs, so the chat on screen runs on into the conversation (`panelTab`).
            .panelSurface()
        // A drag starts at the width drawn, whatever is stored.
        PanelResizeHandle(
            width: Binding(get: { width }, set: { dragged in
                if let chosen = ChatPanelLayout.widthToStore(draggedTo: dragged, stored: storedWidth, available: available) {
                    storedWidth = chosen
                }
            }),
            liveWidth: $dragWidth,
            range: ChatPanelLayout.dragRange(available: available)
        )
    }
}
