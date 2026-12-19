import SwiftUI

/// A chat's scroll view, laid out from its newest end (#3251): the scroll view is flipped upside down and each item is
/// flipped back (`bottomUpItem()`), so the newest item sits at offset 0. A lazy stack knows that place exactly. With
/// the rows in reading order the end is a sum of guessed row heights, and a jump there could land where no row is laid
/// out: an empty chat until the reader scrolled up.
///
/// The content lists its items newest first. `endID` scrolls to the newest end with the anchor `.top`.
public struct BottomUpScroll<Content: View>: View {
    let endID: String
    /// Content shorter than the view sits at its bottom; off, at its top.
    let shortAtBottom: Bool
    let scrollSpace: String
    let content: () -> Content
    @State private var place = BottomUpPlace()

    public init(
        endID: String = "bottom-up-scroll-end",
        shortAtBottom: Bool = true,
        scrollSpace: String = "bottom-up-scroll",
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.endID = endID
        self.shortAtBottom = shortAtBottom
        self.scrollSpace = scrollSpace
        self.content = content
    }

    public var body: some View {
        GeometryReader { geo in
            let insets = geo.safeAreaInsets
            ScrollView {
                VStack(spacing: 0) {
                    // The insets are part of the content: the system would put them at the flipped view's wrong ends,
                    // and at offset 0 a bar that grows (the keyboard) keeps the newest item above it with no jump.
                    Color.clear.frame(height: insets.bottom).id(endID)
                    content()
                    Color.clear.frame(height: insets.top)
                }
                .background(BottomUpScrollFinder(place: place))
                .environment(\.bottomUpPlace, place)
                .frame(minHeight: shortAtBottom ? nil : geo.size.height + insets.top + insets.bottom, alignment: .bottom)
            }
            .coordinateSpace(name: scrollSpace)
            .contentMargins(.top, insets.bottom, for: .scrollIndicators)
            .contentMargins(.bottom, insets.top, for: .scrollIndicators)
            .ignoresSafeArea(edges: .vertical)
            .scaleEffect(y: -1)
        }
    }
}

/// Keeps the reader's place in a `BottomUpScroll`. The scroll view holds the distance to the newest end, so an item
/// that grows in or below the view (a reply being written, a card opened) would push the text being read upward.
/// The offset moves by the same height instead. At the newest end nothing moves: the feed stays there.
@MainActor
final class BottomUpPlace {
    #if os(macOS)
    weak var scroll: NSScrollView?
    private var offset: CGFloat? { scroll?.contentView.bounds.origin.y }
    private var viewHeight: CGFloat { scroll?.contentView.bounds.height ?? 0 }
    #else
    weak var scroll: UIScrollView?
    private var offset: CGFloat? { scroll?.contentOffset.y }
    private var viewHeight: CGFloat { scroll?.bounds.height ?? 0 }
    #endif

    /// `start` is the item's lower edge on screen, measured up from the view's bottom.
    func itemGrew(by height: CGFloat, start: CGFloat) {
        guard let offset, offset > 1, start < viewHeight else { return }
        move(to: max(0, offset + height))
    }

    private func move(to offset: CGFloat) {
        guard let scroll else { return }
        #if os(macOS)
        scroll.contentView.scroll(to: NSPoint(x: scroll.contentView.bounds.origin.x, y: offset))
        scroll.reflectScrolledClipView(scroll.contentView)
        #else
        scroll.contentOffset.y = offset
        #endif
    }
}

/// Hands the platform scroll view around the content to `BottomUpPlace`.
#if os(macOS)
private struct BottomUpScrollFinder: NSViewRepresentable {
    let place: BottomUpPlace

    final class Probe: NSView {
        var place: BottomUpPlace?
        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            place?.scroll = enclosingScrollView
        }
        override func hitTest(_ point: NSPoint) -> NSView? { nil }
    }

    func makeNSView(context: Context) -> Probe { Probe() }

    func updateNSView(_ view: Probe, context: Context) {
        view.place = place
        place.scroll = view.enclosingScrollView
    }
}
#else
private struct BottomUpScrollFinder: UIViewRepresentable {
    let place: BottomUpPlace

    final class Probe: UIView {
        var place: BottomUpPlace?
        override func didMoveToWindow() {
            super.didMoveToWindow()
            find()
        }

        func find() {
            var view = superview
            while let current = view, !(current is UIScrollView) { view = current.superview }
            let scroll = view as? UIScrollView
            // A tap on the status bar goes to offset 0, here the newest end: it would take a reader away from older text.
            scroll?.scrollsToTop = false
            place?.scroll = scroll
        }
    }

    func makeUIView(context: Context) -> Probe {
        let view = Probe()
        view.isUserInteractionEnabled = false
        return view
    }

    func updateUIView(_ view: Probe, context: Context) {
        view.place = place
        view.find()
    }
}
#endif

private struct BottomUpPlaceKey: EnvironmentKey {
    static let defaultValue: BottomUpPlace? = nil
}

extension EnvironmentValues {
    fileprivate(set) var bottomUpPlace: BottomUpPlace? {
        get { self[BottomUpPlaceKey.self] }
        set { self[BottomUpPlaceKey.self] = newValue }
    }
}

private struct BottomUpItem: ViewModifier {
    @Environment(\.bottomUpPlace) private var place

    func body(content: Content) -> some View {
        content
            .scaleEffect(y: -1)
            .background(GeometryReader { geo in
                // Only the height is watched: a frame would be read again on every scroll step.
                Color.clear.onChange(of: geo.size.height) { old, new in
                    guard old > 0 else { return }
                    place?.itemGrew(by: new - old, start: geo.frame(in: .scrollView).minY)
                }
            })
    }
}

extension View {
    /// Turns an item of a `BottomUpScroll` the right way up; `flipped` off leaves it alone.
    @ViewBuilder
    public func bottomUpItem(_ flipped: Bool = true) -> some View {
        if flipped { modifier(BottomUpItem()) } else { self }
    }
}
