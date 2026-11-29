import SwiftUI

/// A row's dot as the sessions panel draws it: filled in a colour, or a ring.
enum PanelDot {
    case filled(Color)
    case hollow
}

/// The dot drawn for a `PanelDot`, at the sessions panel's state-dot size.
/// VoiceOver reads `label` ("Unread"); without one the dot is hidden from it.
struct PanelDotView: View {
    let dot: PanelDot
    var label: String?

    var body: some View {
        image
            .accessibilityHidden(label == nil)
            .accessibilityLabel(label ?? "")
    }

    @ViewBuilder private var image: some View {
        switch dot {
        case let .filled(color):
            Image(systemName: "circle.fill").font(.system(size: IconSize.stateDot)).foregroundStyle(color)
        case .hollow:
            Image(systemName: "circle").font(.system(size: IconSize.stateDot)).foregroundStyle(.secondary)
        }
    }
}

/// A session-style row as the Workbench's sessions panel draws it, shared
/// with the Inbox list (#2427): the dot in its own column, the title across
/// the row, and a details line under the title with a trailing slot at its
/// end. A row with no details keeps its trailing slot on the title line.
/// `TerminalSessionRow` fills the slots with its own views; the Inbox uses
/// the plain init below (a status and a detail line).
struct PanelSessionRow<
    Dot: View, Details: View, Trailing: View, TitleModifier: ViewModifier, DetailsModifier: ViewModifier
>: View {
    /// The dot's column; the details line starts under the title.
    static var dotColumn: CGFloat { IconSize.composer }
    static var dotGap: CGFloat { Spacing.compact }

    let title: String
    let isSelected: Bool
    let showsDetails: Bool
    /// Inside the selection fill, around the row (the Inbox's rows; the
    /// Workbench draws its own row padding and passes none).
    var selectionInset: CGFloat = 0
    /// Applied to the title line (dot and title), and to the details line
    /// only: the trailing slot stays outside both, so its buttons keep their
    /// own clicks.
    let titleModifier: TitleModifier
    let detailsModifier: DetailsModifier
    @ViewBuilder let dot: Dot
    @ViewBuilder let details: Details
    @ViewBuilder let trailing: Trailing

    init(
        title: String,
        isSelected: Bool,
        showsDetails: Bool,
        titleModifier: TitleModifier,
        detailsModifier: DetailsModifier,
        @ViewBuilder dot: () -> Dot,
        @ViewBuilder details: () -> Details,
        @ViewBuilder trailing: () -> Trailing
    ) {
        self.title = title
        self.isSelected = isSelected
        self.showsDetails = showsDetails
        self.titleModifier = titleModifier
        self.detailsModifier = detailsModifier
        self.dot = dot()
        self.details = details()
        self.trailing = trailing()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            HStack(spacing: Spacing.small) {
                titleLine
                if !showsDetails { trailing }
            }
            if showsDetails {
                HStack(spacing: Spacing.small) {
                    details
                        .padding(.leading, Self.dotColumn + Self.dotGap)
                        .modifier(detailsModifier)
                    trailing
                }
            }
        }
        .padding(selectionInset)
        .panelRowSelection(isSelected)
    }

    private var titleLine: some View {
        HStack(spacing: Self.dotGap) {
            dot.frame(width: Self.dotColumn)
            Text(title)
                .lineLimit(1)
                .truncationMode(.tail)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .modifier(titleModifier)
    }
}

extension PanelSessionRow
where Dot == PanelDotView, Details == PanelSessionDetails, TitleModifier == EmptyModifier,
    DetailsModifier == EmptyModifier {
    init(
        dot: PanelDot,
        title: String,
        status: String?,
        statusSymbol: String?,
        statusTint: Color,
        detail: String?,
        isSelected: Bool,
        dotLabel: String? = nil,
        selectionInset: CGFloat = 0,
        @ViewBuilder trailing: () -> Trailing
    ) {
        self.init(
            title: title, isSelected: isSelected, showsDetails: status != nil || detail != nil,
            titleModifier: EmptyModifier(), detailsModifier: EmptyModifier(),
            dot: { PanelDotView(dot: dot, label: dotLabel) },
            details: { PanelSessionDetails(status: status, statusSymbol: statusSymbol, statusTint: statusTint, detail: detail) },
            trailing: trailing
        )
        self.selectionInset = selectionInset
    }
}

/// The plain row's details: the status in its tint (a glyph before it),
/// then one secondary detail line.
struct PanelSessionDetails: View {
    let status: String?
    let statusSymbol: String?
    let statusTint: Color
    let detail: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if let status {
                HStack(spacing: Spacing.small) {
                    if let statusSymbol {
                        Image(systemName: statusSymbol)
                            .font(.caption2.weight(.semibold))
                            .accessibilityHidden(true)
                    }
                    Text(status).font(.caption2.weight(.medium)).lineLimit(1).truncationMode(.tail)
                }
                .foregroundStyle(statusTint)
            }
            if let detail {
                Text(detail)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
