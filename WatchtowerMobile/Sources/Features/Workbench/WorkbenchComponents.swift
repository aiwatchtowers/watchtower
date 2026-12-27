import SwiftUI

/// One SESSIONS row (design pass S3): the session dot, the title on one
/// line, one meta line, and the open-ask count as a badge. In a `List`, pass
/// `insets: EdgeInsets()`.
struct SessionRowView: View {
    let row: SessionRowModel
    var insets = RowInsets.flat

    var body: some View {
        FlatRow(icon: .session(tone: row.tone, isRing: row.isRing), title: row.title, titleLineLimit: 1, insets: insets) {
            MetaLine(items: row.metaItems)
        } trailing: {
            if row.openAsks > 0 {
                CountBadge(count: row.openAsks, tone: row.openAsksTone)
                    .accessibilityLabel(row.openAsks == 1 ? "1 open ask" : "\(row.openAsks) open asks")
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityHint(row.watchHint ?? "")
    }
}

/// One row of the sessions list's plates (mockup 2), shared with the Inbox list (#2427): the state mark or dot,
/// the title on one line, one meta line, an optional description line, and the time trailing. Rows sit on one
/// `.card(padding: plateInsets)`, split by `CardRowDivider`s.
struct PhoneStateRow: View {
    static let insets = EdgeInsets(top: Spacing.regular, leading: 0, bottom: Spacing.regular, trailing: 0)
    static let plateInsets = EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium)

    let icon: FlatRowIcon
    let title: String
    let metaItems: [MetaItem]
    var time: String?
    /// The Inbox row's description; nil on a session row.
    var detail: String?

    var body: some View {
        FlatRow(icon: icon, title: title, titleLineLimit: 1, insets: Self.insets) {
            if let detail, !detail.isEmpty {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    MetaLine(items: metaItems)
                    Text(detail)
                }
            } else {
                MetaLine(items: metaItems)
            }
        } trailing: {
            if let time {
                Text(time).font(TypeScale.time).foregroundStyle(.tertiary)
            }
        }
        .accessibilityElement(children: .combine)
    }
}

/// One ask as a flat row (design pass spec §2.7), the Mac's "Waiting for
/// you" row: the kind icon in the waiting tone, the title, and a meta line
/// that starts with the kind word ("Question", semibold, waiting tone)
/// followed by the subline. Orange, not the Mac's accent, by the phone's
/// orange rule.
struct AskRow: View {
    let ask: WaitingCardModel
    var showsChevron = false
    var insets = RowInsets.flat

    var body: some View {
        FlatRow(icon: .symbol(ask.kindIcon, tone: ask.tone), title: ask.title, insets: insets) {
            HStack(spacing: Spacing.compact) {
                Text(ask.kindLabel).font(TypeScale.kind).foregroundStyle(ask.tone.color)
                Text("·")
                Text(ask.subline)
            }
        } trailing: {
            if showsChevron {
                Image(systemName: "chevron.right")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
            }
        }
        .accessibilityElement(children: .combine)
    }
}

/// "Waiting for you" as one waiting card of flat ask rows (design pass spec
/// N4, S2, D4): each row its own link to the ask's form (a permission
/// request's to its session), rows split by a `CardRowDivider`, an
/// optional header on top. For a `ScrollView` only: one
/// `List` row cannot hold several links.
struct WaitingStack<Header: View>: View {
    @Environment(AppEnvironment.self) private var env
    /// The tab whose columns hold the stack: its rows mark the one the detail shows (iPhone Duo spec §5).
    @Environment(\.columnTab) private var tab
    let asks: [WaitingCardModel]
    @ViewBuilder var header: Header

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
            ForEach(Array(asks.enumerated()), id: \.element.id) { index, ask in
                if index > 0 {
                    CardRowDivider(inset: Spacing.large)
                }
                link(ask)
            }
        }
        .card(.waiting, padding: EdgeInsets())
    }

    @ViewBuilder
    private func link(_ ask: WaitingCardModel) -> some View {
        switch ask.destination {
        case let .ask(id):
            RouteLink(AskRoute(id: id)) { AskRow(ask: ask, showsChevron: true) }
                .buttonStyle(.plain)
                .selectedRow(isOpen(AskRoute(id: id)))
                // The Workbench list scrolls to the opened ask after a fold (`WorkbenchView.scrollToOpened`).
                .id(WorkbenchRowAnchor.ask(id))
        case let .session(id):
            RouteLink(SessionRoute(id: id)) { AskRow(ask: ask, showsChevron: true) }
                .buttonStyle(.plain)
                .selectedRow(isOpen(SessionRoute(id: id)))
        }
    }

    private func isOpen(_ route: some Hashable) -> Bool {
        tab.map { env.navigation.isOpen(route, in: $0) } ?? false
    }
}

extension WaitingStack where Header == EmptyView {
    init(asks: [WaitingCardModel]) {
        self.init(asks: asks) { EmptyView() }
    }
}

/// The one Show done / Hide done switch of the board and a target's
/// sub-targets (#1191): done targets stay hidden until the owner shows
/// them, and the choice is remembered on the phone (`storageKey`).
struct ShowDoneButton: View {
    static let storageKey = "board.showDone"

    /// The done targets this switch shows or hides; 0 draws nothing.
    let doneCount: Int
    @Binding var showDone: Bool

    static func title(doneCount: Int, showDone: Bool) -> String {
        showDone ? "Hide done" : "Show done (\(doneCount))"
    }

    var body: some View {
        if doneCount > 0 {
            Button {
                withAnimation(Motion.toggle) { showDone.toggle() }
            } label: {
                Label(Self.title(doneCount: doneCount, showDone: showDone), systemImage: showDone ? "eye.slash" : "eye")
                    .font(TypeScale.meta)
                    .frame(minHeight: PhoneMetrics.minTouch, alignment: .leading)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .foregroundStyle(.secondary)
            .padding(.horizontal, Spacing.small)
        }
    }
}
