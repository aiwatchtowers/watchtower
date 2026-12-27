import SwiftUI
import WatchtowerDesign

/// The open menu over the chat: a blurred cover, a copy of the pressed piece in its place and the menu under it. The
/// app's own layer and not the system's context menu, which showed a tall reply as a thin strip (#3688).
struct ChatMessageMenuLayer: View {
    let lifted: ChatMessageMenuModel.Lifted
    let piece: AnyView
    /// The free width in the piece beside its bubble (`ChatUIStyle.bubbleInset`); 0 for a card.
    let inset: CGFloat
    /// The copy's words for VoiceOver; empty for a message of files alone.
    let label: String
    let items: [ChatMessageMenuItem]
    let isOwner: Bool
    let onClose: () -> Void
    let onChoose: (ChatMessageMenuItem) -> Void
    /// What is left of a cut piece at its very end, in the mask: enough to see the round corners.
    private static let fadeEnd = 0.1
    /// The piece's own height, before any cut.
    @State private var wholeHeight: CGFloat = 0

    var body: some View {
        GeometryReader { geo in
            let origin = geo.frame(in: .global).origin
            ZStack {
                Rectangle()
                    .fill(.ultraThinMaterial)
                    .ignoresSafeArea(.container)
                    .onTapGesture(perform: onClose)
                    .accessibilityHidden(true)
                ChatMenuLayout(pressed: lifted.frame.offsetBy(dx: -origin.x, dy: -origin.y),
                               isTitle: lifted.title != nil, isOwner: isOwner) {
                    copy
                    ChatMessageMenuList(items: items, onChoose: onChoose)
                }
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isModal)
        .accessibilityAction(.escape, onClose)
        .accessibilityIdentifier("chat.menu.layer")
    }

    /// Cut at the bottom when the place is lower than the piece, and then with round corners and a fade. It is a
    /// picture: its buttons and links do nothing, and VoiceOver reads it as one text.
    private var copy: some View {
        piece
            .environment(\.chatTextSelectable, false)
            .fixedSize(horizontal: false, vertical: true)
            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { wholeHeight = $0 }
            .frame(minHeight: 0, maxHeight: .infinity, alignment: .top)
            .mask {
                GeometryReader { geo in
                    let isCut = wholeHeight > geo.size.height + 1
                    ChatLiftedShape(isCut: isCut, isOwner: isOwner, inset: inset)
                        .fill(isCut ? AnyShapeStyle(Self.fade(height: geo.size.height)) : AnyShapeStyle(.black))
                }
            }
            // Without it VoiceOver's frame is the whole of a cut piece, over the menu.
            .contentShape(.accessibility, Rectangle())
            .allowsHitTesting(false)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(label.isEmpty ? "Message" : label)
            .accessibilityIdentifier("chat.menu.lifted")
    }

    /// The end of a cut piece goes out over its last lines: there is more of it.
    private static func fade(height: CGFloat) -> LinearGradient {
        let length = min(Spacing.hero, height / 2)
        return LinearGradient(stops: [
            .init(color: .black, location: height > 0 ? 1 - length / height : 1),
            .init(color: .black.opacity(fadeEnd), location: 1)
        ], startPoint: .top, endPoint: .bottom)
    }
}

/// What shows of the lifted piece: all of it, or, when it is cut, its bubble with round corners. `inset` is the free
/// width beside the bubble: before an owner's, after a reply's.
struct ChatLiftedShape: Shape {
    let isCut: Bool
    let isOwner: Bool
    let inset: CGFloat

    func path(in rect: CGRect) -> Path {
        guard isCut else { return Rectangle().path(in: rect) }
        let bubble = CGRect(x: rect.minX + (isOwner ? inset : 0), y: rect.minY,
                            width: max(0, rect.width - inset), height: rect.height)
        return RoundedRectangle(cornerRadius: Radius.bubble, style: .continuous).path(in: bubble)
    }
}

/// The lifted piece, then the menu, at the places `ChatMenuPlacement` gives them.
private struct ChatMenuLayout: Layout {
    private static let menuWidth: CGFloat = 210

    /// In the layout's own space.
    let pressed: CGRect
    let isTitle: Bool
    let isOwner: Bool

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        proposal.replacingUnspecifiedDimensions()
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        guard let piece = subviews.first, let menu = subviews.last, subviews.count == 2 else { return }
        let width = min(max(menu.sizeThatFits(.unspecified).width, Self.menuWidth), bounds.width)
        let height = menu.sizeThatFits(ProposedViewSize(width: width, height: nil)).height
        let frame = pressed.offsetBy(dx: bounds.minX, dy: bounds.minY)
        let placed = ChatMenuPlacement.place(bubble: isTitle ? bubble(around: frame, piece, in: bounds) : frame,
                                             menu: CGSize(width: width, height: height), area: bounds, trailing: isOwner)
        piece.place(at: placed.bubble.origin, proposal: ProposedViewSize(placed.bubble.size))
        menu.place(at: placed.menu.origin, proposal: ProposedViewSize(placed.menu.size))
    }

    /// A title stands in the card with no bubble of its own: its bubble is around where the title is, as wide as it needs.
    private func bubble(around title: CGRect, _ piece: LayoutSubview, in bounds: CGRect) -> CGRect {
        let origin = CGPoint(x: max(title.minX - Spacing.medium, bounds.minX), y: title.minY - Spacing.regular)
        let size = piece.sizeThatFits(ProposedViewSize(width: bounds.maxX - origin.x, height: nil))
        return CGRect(origin: origin, size: size)
    }
}

/// The menu itself; it scrolls when its place is lower than all of its items.
private struct ChatMessageMenuList: View {
    private static let rowHeight: CGFloat = 44

    let items: [ChatMessageMenuItem]
    let onChoose: (ChatMessageMenuItem) -> Void

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Radius.bubble, style: .continuous)
        ViewThatFits(in: .vertical) {
            list
            ScrollView { list }
        }
        .background(.regularMaterial, in: shape)
        .clipShape(shape)
        .overlay(shape.strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline))
        .shadow(color: FloatingShadow.color, radius: FloatingShadow.radius, y: FloatingShadow.y)
    }

    private var list: some View {
        VStack(spacing: 0) {
            ForEach(items, id: \.self) { item in
                if item != items.first { Divider() }
                Button { onChoose(item) } label: {
                    HStack(spacing: Spacing.medium) {
                        Text(item.title).multilineTextAlignment(.leading)
                        Spacer(minLength: Spacing.medium)
                        Image(systemName: item.icon).foregroundStyle(.secondary).accessibilityHidden(true)
                    }
                    .padding(.horizontal, Spacing.large)
                    .padding(.vertical, Spacing.regular)
                    .frame(minHeight: Self.rowHeight)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("chat.menu.\(item.name)")
            }
        }
    }
}

extension ChatMessageMenuItem {
    /// The item in its accessibility id.
    var name: String {
        switch self {
        case .copy: "copy"
        case .ask: "ask"
        case .edit: "edit"
        case .regenerate: "regenerate"
        case .previousVersion: "previous"
        case .nextVersion: "next"
        }
    }

    fileprivate var icon: String {
        switch self {
        case .copy: "doc.on.doc"
        case .ask: "text.quote"
        case .edit: "pencil"
        case .regenerate: "arrow.clockwise"
        case .previousVersion: "chevron.left"
        case .nextVersion: "chevron.right"
        }
    }
}
