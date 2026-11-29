import SwiftUI

/// A waiting row as the Workbench's "Waiting for you" stack draws it, shared
/// with the Inbox list (#2427): its kind's symbol, the title (an accessory
/// beside it, then a meta caption), and a second line — an optional prefix,
/// the next step in its tint, then the context. A click on the row opens it;
/// `actions` (a Quick ask's one-tap buttons) sit under it while
/// `showsActions`: the Workbench shows them on every row that has some, the
/// Inbox passes `isSelected`.
struct PanelAskRow<Actions: View, TitleAccessory: View, OpenModifier: ViewModifier>: View {
    let symbol: String
    let symbolTint: Color
    /// VoiceOver's name for the symbol (the ask's kind); nil hides it.
    let symbolLabel: String?
    let title: String
    /// A caption after the title ("Slack · 25 min"); empty draws none.
    let meta: String
    /// Leads the second line, concatenated as text ("#145").
    let linePrefix: Text?
    let nextStep: String
    let nextStepTint: Color
    /// After the next step ("session · 12 min"); empty draws none.
    let context: String
    let isSelected: Bool
    let showsActions: Bool
    /// Applied to the open button only, never to the actions under it (the
    /// Workbench's keyboard focus and context menu).
    let openModifier: OpenModifier
    let open: () -> Void
    @ViewBuilder let titleAccessory: TitleAccessory
    @ViewBuilder let actions: Actions

    /// The Workbench stack's metrics, kept as they were (no kit token has
    /// these values): the actions line starts under the title.
    static var actionsIndent: CGFloat { 34 }
    private static var rowInset: CGFloat { 3 }
    private static var lineGap: CGFloat { 1 }
    private static var selectionRadius: CGFloat { 5 }
    private static var selectionOpacity: Double { 0.15 }

    init(
        symbol: String,
        symbolTint: Color,
        symbolLabel: String? = nil,
        title: String,
        meta: String,
        linePrefix: Text? = nil,
        nextStep: String,
        nextStepTint: Color,
        context: String,
        isSelected: Bool,
        showsActions: Bool,
        openModifier: OpenModifier,
        open: @escaping () -> Void,
        @ViewBuilder titleAccessory: () -> TitleAccessory,
        @ViewBuilder actions: () -> Actions
    ) {
        self.symbol = symbol
        self.symbolTint = symbolTint
        self.symbolLabel = symbolLabel
        self.title = title
        self.meta = meta
        self.linePrefix = linePrefix
        self.nextStep = nextStep
        self.nextStepTint = nextStepTint
        self.context = context
        self.isSelected = isSelected
        self.showsActions = showsActions
        self.openModifier = openModifier
        self.open = open
        self.titleAccessory = titleAccessory()
        self.actions = actions()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            openButton.modifier(openModifier)
            if showsActions {
                actions
                    .padding(.leading, Self.actionsIndent)
                    .padding(.trailing, Spacing.regular)
                    .padding(.bottom, Self.rowInset)
            }
        }
    }

    private var openButton: some View {
        Button(action: open) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                symbolView
                VStack(alignment: .leading, spacing: Self.lineGap) {
                    HStack(spacing: Spacing.compact) {
                        Text(title).lineLimit(1).truncationMode(.tail)
                        titleAccessory
                        if !meta.isEmpty {
                            Text(meta).font(.caption2).foregroundStyle(.secondary).lineLimit(1).fixedSize()
                        }
                    }
                    secondLine
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                Spacer(minLength: 0)
            }
            .padding(.horizontal, Spacing.regular)
            .padding(.vertical, Self.rowInset)
            .background(
                isSelected ? Color.accentColor.opacity(Self.selectionOpacity) : .clear,
                in: RoundedRectangle(cornerRadius: Self.selectionRadius)
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .padding(.horizontal, Spacing.small)
        .help(title)
    }

    @ViewBuilder private var symbolView: some View {
        let image = Image(systemName: symbol)
            .foregroundStyle(symbolTint)
            .frame(width: IconSize.composer)
        if let symbolLabel {
            image.accessibilityLabel(symbolLabel)
        } else {
            image.accessibilityHidden(true)
        }
    }

    /// One text, so the line truncates as a whole.
    private var secondLine: Text {
        let step = Text(nextStep).foregroundStyle(nextStepTint)
        let lead = linePrefix.map { Text("\($0) \(step)") } ?? step
        return context.isEmpty ? lead : Text("\(lead) · \(context)")
    }
}

extension PanelAskRow where TitleAccessory == EmptyView, OpenModifier == EmptyModifier {
    init(
        symbol: String,
        symbolTint: Color,
        symbolLabel: String? = nil,
        title: String,
        meta: String,
        linePrefix: Text? = nil,
        nextStep: String,
        nextStepTint: Color,
        context: String,
        isSelected: Bool,
        showsActions: Bool,
        open: @escaping () -> Void,
        @ViewBuilder actions: () -> Actions
    ) {
        self.init(
            symbol: symbol, symbolTint: symbolTint, symbolLabel: symbolLabel, title: title, meta: meta,
            linePrefix: linePrefix, nextStep: nextStep, nextStepTint: nextStepTint, context: context,
            isSelected: isSelected, showsActions: showsActions, openModifier: EmptyModifier(), open: open,
            titleAccessory: { EmptyView() }, actions: actions
        )
    }
}
