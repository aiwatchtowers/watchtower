import SwiftUI

extension View {
    /// A tab's root screen (three tabs spec §4): no navigation title and no navigation bar — the tab bar says where
    /// the owner is, and the screen's first row is its `TabHeaderRow`. On the root's content only, so a screen pushed
    /// on the stack keeps its bar.
    func tabRoot() -> some View {
        toolbar(.hidden, for: .navigationBar)
    }

    /// A screen pushed on a tab's stack: its bar with an inline (17 pt, centred) title and Back.
    func pushedTitle(_ title: String) -> some View {
        navigationTitle(title).navigationBarTitleDisplayMode(.inline)
    }
}

/// A tab root's first row (three tabs spec §4, mockup Headers): the hub switcher chip on the left, the freshness line
/// next to it where the tab shows one, and at most one action on the right. When that does not fit on one line (a
/// narrow screen, large text, a long hub name), the capsule and the action keep the first line and the questions on
/// other hubs and the freshness line each take a full-width line under them, wrapping rather than truncating.
///
///     TabHeaderRow(now: context.date, showsFreshness: true)
///     TabHeaderRow(now: now, showsFreshness: false) { newChatButton }
struct TabHeaderRow<Trailing: View>: View {
    let now: Date
    let showsFreshness: Bool
    /// The freshness line's "can't reach Relay" state; off where a Relay banner below already says it (the Inbox).
    var showsOffline = true
    let trailing: Trailing

    init(now: Date, showsFreshness: Bool, showsOffline: Bool = true, @ViewBuilder trailing: () -> Trailing) {
        self.now = now
        self.showsFreshness = showsFreshness
        self.showsOffline = showsOffline
        self.trailing = trailing()
    }

    var body: some View {
        ViewThatFits(in: .horizontal) {
            // Everything at its full width on one line, or the next layout.
            HStack(spacing: Spacing.regular) {
                HubSwitcherChip(now: now).fixedSize(horizontal: true, vertical: false)
                freshness.fixedSize(horizontal: true, vertical: false)
                Spacer(minLength: Spacing.regular)
                trailing
            }
            VStack(alignment: .leading, spacing: Spacing.tight) {
                HStack(spacing: Spacing.regular) {
                    HubSwitcherChip(now: now, part: .capsule)
                    Spacer(minLength: Spacing.regular)
                    trailing
                }
                HubSwitcherChip(now: now, part: .asks)
                freshness
            }
        }
        .frame(minHeight: PhoneMetrics.minTouch)
    }

    @ViewBuilder private var freshness: some View {
        if showsFreshness {
            ReplicaFreshnessLine(now: now, showsOffline: showsOffline)
        }
    }
}

extension TabHeaderRow where Trailing == EmptyView {
    /// A header row with no action (Inbox, Workbench, Apps).
    init(now: Date, showsFreshness: Bool, showsOffline: Bool = true) {
        self.init(now: now, showsFreshness: showsFreshness, showsOffline: showsOffline) { EmptyView() }
    }
}
