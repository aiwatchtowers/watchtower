import CoreGraphics

/// The one drawer of a page with two panes on screen (spec
/// 2026-12-27-ask-replaces-side-pane): what it shows, the pane it belongs to
/// and the pane whose slot it takes. A page with one pane has none: its
/// drawer opens inside that pane.
package struct WorkspaceDrawer: Equatable, Sendable {
    package enum Content: Equatable, Sendable {
        /// An ask or a closed list; nil: one with no session.
        case asks(sessionID: Int64?)
        case browser(sessionID: Int64)

        package var sessionID: Int64? {
            switch self {
            case let .asks(id): id
            case let .browser(id): id
            }
        }

        /// Asks are in it, alone or beside the session's browser.
        package var hasAsk: Bool {
            if case .asks = self { true } else { false }
        }
    }

    package let content: Content
    /// nil: an ask or a list with no session has no pane of its own.
    package let host: WorkspacePane?
    package let covered: WorkspacePane

    /// `asks`: the open ask's or closed list's; `browsers`: the sessions with
    /// an open browser panel; `tuning`: the session of the Analytics pane's
    /// tuning panel. An ask or a list wins over a browser, and of two
    /// browsers the first pane's.
    package static func placed(
        in layout: WorkspaceLayout, asks: Content?, browsers: Set<Int64>, tuning: Int64?
    ) -> Self? {
        let panes = layout.visiblePanes
        guard panes.count == 2 else { return nil }
        if case let .asks(id)? = asks {
            guard let id else { return Self(content: .asks(sessionID: nil), host: nil, covered: panes[1]) }
            if let host = host(ofSession: id, in: layout, tuning: tuning) {
                return Self(content: .asks(sessionID: id), host: host, covered: panes[0] == host ? panes[1] : panes[0])
            }
        }
        for (index, pane) in panes.enumerated() {
            guard let id = WorkspaceLayout.sessionID(of: pane), browsers.contains(id),
                  host(ofSession: id, in: layout, tuning: nil) == pane else { continue }
            return Self(content: .browser(sessionID: id), host: pane, covered: panes[1 - index])
        }
        return nil
    }

    /// The pane on screen that hosts session `id`'s asks: its terminal, else
    /// its Workchat or Watchman view, else its Branch review, else the
    /// Analytics pane with the session in its tuning panel.
    package static func host(ofSession id: Int64, in layout: WorkspaceLayout, tuning: Int64?) -> WorkspacePane? {
        let panes = layout.visiblePanes
        return panes.first { $0 == .session(id) }
            ?? panes.first { WorkspaceLayout.sessionID(of: $0) == id }
            ?? panes.first { $0 == .changes(id) }
            ?? (tuning == id ? panes.first { $0 == .analytics } : nil)
    }
}

/// The widths of a page's two panes and of the drawer over one of them.
package struct WorkspaceSplitFrames: Equatable, Sendable {
    /// Each slot's width on screen.
    package let slots: [CGFloat]
    /// Each pane's width inside its slot. The covered one keeps the size it
    /// has without the drawer.
    package let panes: [CGFloat]
    package let drawerX: CGFloat
    /// 0 without a drawer.
    package let drawer: CGFloat
    /// The drawer lies over both panes: expanded, or no room for it beside
    /// the host.
    package let covers: Bool

    /// Whether a page has room for a drawer beside its host, wherever the
    /// divider is.
    package static func hasRoom(total: CGFloat, handle: CGFloat, minDrawer: CGFloat, minHost: CGFloat) -> Bool {
        total - handle >= minDrawer + minHost
    }

    /// On a page with room (`hasRoom`) a slot narrower than `minDrawer` grows
    /// to it, else the drawer covers the page. A host narrower than `minHost`
    /// beside a wide slot stays as the owner made it.
    package static func frames(
        total: CGFloat,
        handle: CGFloat,
        fraction: Double,
        coveredSlot: Int?,
        expanded: Bool,
        minDrawer: CGFloat,
        minHost: CGFloat
    ) -> Self {
        let content = max(0, total - handle)
        let leading = content * CGFloat(fraction)
        let own: [CGFloat] = [leading, content - leading]
        guard let coveredSlot else { return Self(slots: own, panes: own, drawerX: total, drawer: 0, covers: false) }
        var slots = own
        let hasRoom = hasRoom(total: total, handle: handle, minDrawer: minDrawer, minHost: minHost)
        if hasRoom, own[coveredSlot] < minDrawer {
            slots[coveredSlot] = minDrawer
            slots[1 - coveredSlot] = content - minDrawer
        }
        var panes = slots
        panes[coveredSlot] = own[coveredSlot]
        let covers = expanded || !hasRoom
        return Self(
            slots: slots, panes: panes,
            drawerX: covers || coveredSlot == 0 ? 0 : slots[0] + handle,
            drawer: covers ? total : slots[coveredSlot],
            covers: covers
        )
    }
}
