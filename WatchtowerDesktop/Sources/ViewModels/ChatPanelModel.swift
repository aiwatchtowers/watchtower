import ChatUI
import ChatWire
import Foundation
import Observation
import WatchtowerCore

/// The Chats panel's window state (spec 2026-10-26 §4–§6) over the engine's list (`ChatListModel`): the level (All
/// chats or one project, remembered per workspace), the Waiting for you / Pinned / Recent / older sections, the
/// selection, the keyboard cursor, and the quick delete's Undo bar. While the pointer is over the panel the rows keep
/// their order and sections (`pointerInside`). The list, its writes (pin, rename, move, archive, delete with
/// Undo) and search are the shared model's.
@MainActor
@Observable
final class ChatPanelModel {
    let list: ChatListModel
    /// The chat on screen (nil: the landing or a project page).
    var selectedConversationID: Int64? {
        // The owner's own new chat is selected as it is made: it shows at once in a frozen panel, and stays.
        didSet { if let selectedConversationID { frozen?.admit(selectedConversationID) } }
    }
    private(set) var level: ChatPanelLevel
    /// The "▸ N older" group is open; remembered per level and workspace.
    var olderExpanded: Bool {
        didSet { if let workspace { defaults.set(olderExpanded, forKey: Self.olderExpandedKey(level, workspace: workspace)) } }
    }
    /// The keyboard's row while the panel holds it.
    var panelCursor: Int64?
    /// Bumped to hand the keyboard to the panel.
    private(set) var panelKeyboardSerial = 0
    /// Injectable for tests; the sections' boundaries are computed against it.
    @ObservationIgnored var now: () -> Date = Date.init
    /// The level changed: the chat's landing leaves a project the panel no longer shows.
    @ObservationIgnored var onLevelChanged: (ChatPanelLevel) -> Void = { _ in }

    /// The pointer is over the panel of the key window (set by the view on every move): the rows hold still under it.
    /// Text, counts and a chat's disappearance still apply, and so do the owner's own writes; everything else waits
    /// for the pointer to leave or for `releaseFreeze()`. A list that has not come yet is not frozen: the first move
    /// after it came does that.
    @ObservationIgnored var pointerInside = false {
        didSet {
            if !pointerInside {
                if frozen != nil { frozen = nil }
                settledPins = [:]
            } else if frozen == nil, let list = list.store.list {
                settleOwnPins()
                var rows = FrozenRows(
                    list.conversations.filter { Self.isListed($0) || $0.id == selectedConversationID }, at: now()
                )
                // The chat on screen may not be in the list yet.
                if let selectedConversationID { rows.admit(selectedConversationID) }
                frozen = rows
            }
        }
    }
    private var frozen: FrozenRows?
    /// The owner's pins (true) and unpins (false) the engine's list does not carry yet. They outlive a freeze: the
    /// context menu ends the hover it was opened in.
    @ObservationIgnored private var ownPins: [Int64: Bool] = [:]
    /// The own pins the list took during this freeze: each moved its row once, and holds it there.
    @ObservationIgnored private var settledPins: [Int64: Bool] = [:]

    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let workspace: String?

    /// `workspace`: the open database's `SavedStateScope`, as the level is a project's id in it. Nil: nothing is
    /// remembered.
    init(list: ChatListModel, workspace: String?, defaults: UserDefaults = .standard) {
        self.list = list
        self.workspace = workspace
        self.defaults = defaults
        let restored = workspace.flatMap { defaults.string(forKey: Self.levelKey($0)) }
            .flatMap(ChatPanelLevel.init(storageValue:)) ?? .all
        level = restored
        olderExpanded = workspace.map { defaults.bool(forKey: Self.olderExpandedKey(restored, workspace: $0)) } ?? false
    }

    // MARK: - Level

    func selectLevel(_ newLevel: ChatPanelLevel) {
        guard newLevel != level else { return }
        level = newLevel
        if let workspace { defaults.set(newLevel.storageValue, forKey: Self.levelKey(workspace)) }
        olderExpanded = workspace.map { defaults.bool(forKey: Self.olderExpandedKey(newLevel, workspace: $0)) } ?? false
        onLevelChanged(newLevel)
    }

    /// The level, All chats once its project is gone (deleted or archived).
    var resolvedLevel: ChatPanelLevel {
        guard let list = list.store.list else { return level }
        return level.resolved(activeProjectIDs: Set(list.projects.map(\.id)))
    }

    private static func levelKey(_ workspace: String) -> String { "chat.panelLevel.\(workspace)" }

    private static func olderExpandedKey(_ level: ChatPanelLevel, workspace: String) -> String {
        "chat.olderExpanded.\(level.storageValue).\(workspace)"
    }

    // MARK: - Rows

    /// The level's chats, without the one waiting in the Undo window, and without an untouched draft (the
    /// landing's chat before its first send: no title, no answer) unless it is the chat on screen. The project
    /// filter stays live under the pointer too: a chat moved to another project leaves a frozen panel.
    var rows: [ChatList.Conversation] {
        let level = resolvedLevel
        return list.conversations.filter { conv in
            level.lists(projectID: conv.project?.id)
                && (Self.isListed(conv) || conv.id == selectedConversationID || frozen?.waited(conv.id) == true)
        }
    }

    /// Something was sent: a title, an answer, or an approval (a first turn with only an attachment has no title).
    private static func isListed(_ conv: ChatList.Conversation) -> Bool {
        !conv.title.isEmpty || !conv.lastLine.isEmpty || conv.state == .waiting
    }

    /// The rows by section, in the order shown: the live one, or the frozen one with live contents.
    var sections: [ChatHistorySection] {
        guard let frozen else { return ChatHistoryGrouping.group(rows, now: now(), calendar: .current) }
        settleOwnPins()
        return ChatHistoryGrouping.group(rows.filter(frozen.shows), now: frozen.at, calendar: .current) { conv in
            var place = frozen.placement(conv)
            if let pinned = settledPins[conv.id] { place.pinned = pinned }
            return place
        }
    }

    /// The own pins the list carries by now are used up; a frozen panel keeps their value until the release.
    private func settleOwnPins() {
        guard !ownPins.isEmpty, let list = list.store.list else { return }
        for (id, pinned) in ownPins {
            let live = list.conversations.first { $0.id == id }?.pinned
            guard live == nil || live == pinned else { continue }
            ownPins[id] = nil
            if live != nil, frozen != nil { settledPins[id] = pinned }
        }
    }

    /// The order and the sections are live again, with no pointer exit: the window resigned key, closed or hid, or
    /// the panel was hidden. The next move over the panel freezes it anew.
    func releaseFreeze() {
        pointerInside = false
    }

    /// The card under the pointer whose approval was answered elsewhere: it says so until the pointer leaves.
    func isAnswered(_ id: Int64) -> Bool {
        guard frozen?.waited(id) == true, let row = row(id) else { return false }
        return row.state != .waiting
    }

    /// The folded older group's one row: the chat on screen, when it is there.
    var pinnedOlderRow: ChatList.Conversation? {
        guard let selectedConversationID,
              let older = sections.first(where: { $0.kind == .older }) else { return nil }
        return older.items.first { $0.id == selectedConversationID }
    }

    /// The rows in the order shown (the folded group shows only the chat on screen).
    var visibleRowIDs: [Int64] {
        sections.flatMap { section -> [Int64] in
            guard section.kind == .older, !olderExpanded else { return section.items.map(\.id) }
            return pinnedOlderRow.map { [$0.id] } ?? []
        }
    }

    func row(_ id: Int64) -> ChatList.Conversation? {
        list.store.list?.conversations.first { $0.id == id }
    }

    /// The project switcher's rows, counted from the list.
    var switcherRows: [ChatProjectSwitcherPresentation.Summary] {
        ChatProjectSwitcherPresentation.summaries(list.store.list, hiding: Set([list.pendingDelete].compactMap { $0 }))
    }

    // MARK: - Writes

    /// Pins or unpins; the row moves once the engine's list says so, under the pointer too.
    func pin(_ id: Int64) async {
        guard let row = row(id) else { return }
        ownPins[id] = !row.pinned
        await list.pin(id)
        // Refused (the list model says so): a later pin from elsewhere is not the owner's.
        if list.notice != nil { ownPins[id] = nil }
    }

    /// The ✕ / ⌘⌫ quick delete, with Undo: not while the chat answers or waits for an approval (false: the caller
    /// asks first).
    func deleteWithUndo(_ id: Int64) -> Bool {
        guard let row = row(id), row.state != .answering, row.state != .waiting else { return false }
        movePanelCursorOff(id)
        list.delete(id)
        return true
    }

    /// ⌘Z / Undo: the chat comes back; its id, nil when nothing waited.
    @discardableResult
    func undoPendingDelete() -> Int64? {
        guard let id = list.pendingDelete else { return nil }
        list.undo()
        return id
    }

    /// "Chat “…” deleted" while a quick delete's Undo window runs.
    var pendingDeleteToast: String? {
        guard let id = list.pendingDelete else { return nil }
        let title = row(id)?.title ?? ""
        return title.isEmpty ? ChatListModel.deletedLine : "\(ChatListModel.deletedLine): “\(title)”"
    }

    var lastError: String? { list.notice }

    // MARK: - Keyboard (spec §5.4)

    func requestPanelKeyboard() {
        panelKeyboardSerial += 1
    }

    /// The panel took the keyboard: a cursor no longer shown starts on the chat on screen, else on the first row.
    func enterPanelKeyboard() {
        let visible = visibleRowIDs
        if let panelCursor, visible.contains(panelCursor) { return }
        if let selectedConversationID, visible.contains(selectedConversationID) {
            panelCursor = selectedConversationID
        } else {
            panelCursor = visible.first
        }
    }

    /// ↑ (`step` -1) / ↓ (+1), clamped at the ends.
    func movePanelCursor(_ step: Int) {
        let visible = visibleRowIDs
        guard !visible.isEmpty else { return }
        guard let panelCursor, let index = visible.firstIndex(of: panelCursor) else {
            self.panelCursor = step < 0 ? visible.last : visible.first
            return
        }
        self.panelCursor = visible[min(max(index + step, 0), visible.count - 1)]
    }

    var listedPanelCursor: Int64? {
        guard let panelCursor, visibleRowIDs.contains(panelCursor) else { return nil }
        return panelCursor
    }

    /// ⌘n (View → Go to Item): the n-th row shown; nil past the end.
    func rowID(atShortcut n: Int) -> Int64? {
        let visible = visibleRowIDs
        guard n >= 1, n <= min(visible.count, SessionSwitcherPresentation.maxShortcut) else { return nil }
        return visible[n - 1]
    }

    /// Before the row leaves the panel: the cursor moves to its neighbour, so ⌘⌫ goes on clearing.
    func movePanelCursorOff(_ id: Int64) {
        let visible = visibleRowIDs
        guard panelCursor == id, visible.contains(id) else { return }
        panelCursor = SessionPanelSections.panelNeighbour(of: id, in: visible)
    }
}

/// Where each chat stood when the pointer came over the panel. Contents stay live; only the places are kept.
private struct FrozenRows {
    private let places: [Int64: ChatHistoryGrouping.Placement]
    let at: Date
    /// Chats the owner opened that had no place, their new one above all.
    private var admitted: Set<Int64> = []

    init(_ conversations: [ChatList.Conversation], at: Date) {
        places = Dictionary(conversations.map { ($0.id, ChatHistoryGrouping.Placement($0)) }) { first, _ in first }
        self.at = at
    }

    mutating func admit(_ id: Int64) {
        if places[id] == nil { admitted.insert(id) }
    }

    func shows(_ conv: ChatList.Conversation) -> Bool {
        places[conv.id] != nil || admitted.contains(conv.id)
    }

    /// It waited for the owner when the pointer came.
    func waited(_ id: Int64) -> Bool { places[id]?.waits == true }

    func placement(_ conv: ChatList.Conversation) -> ChatHistoryGrouping.Placement {
        guard let place = places[conv.id] else {
            // Its own approval must not move it into a section above the pointer.
            var place = ChatHistoryGrouping.Placement(conv)
            place.waits = false
            return place
        }
        return place
    }
}
