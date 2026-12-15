import SwiftUI

public extension View {
    /// Opens a scroll view at its content's bottom, keeps the bottom in place while the content grows and sits
    /// content shorter than the view at its bottom: what `.defaultScrollAnchor(.bottom)` does, without its scroll cost.
    ///
    /// The plain anchor's initial-offset role, live while the content overflows the view, makes every scroll step of a
    /// lazy stack cost about four times as much (a 200-message feed: ~15 bn instructions a pass of 150 steps against
    /// ~3.5 bn; `ChatFeedScrollCostTests`). Here the plain anchor holds only while the content fits the view (an empty
    /// or short chat, and the open of a long one); then only the size-change role stays, and a view that sat at the
    /// bottom is scrolled to the new bottom when the content grows (the size-change role alone does not hold it in a
    /// lazy stack). Before macOS 15 / iOS 18 the roles cannot be set apart and the plain anchor stays.
    ///
    /// A feed that grows past its view (a placeholder, then the whole chat in one update; a short tail, then the full
    /// record; a kept copy replaced) is held at its new bottom for a second (`BottomHold`, #3118): one pull does not
    /// land in a lazy stack. A record that arrives late is held from whenever it arrives; a second step that grows an
    /// overflowing feed at its bottom is followed by the growth rule; a reader who scrolled up is neither held nor
    /// followed; the reader's touch, drag or wheel ends a hold; a screen closed mid-open takes its state with it.
    ///
    /// `followsGrowth` false leaves the growth to the caller: a feed with its own follow logic, or one showing a
    /// focused row that a growth must not pull away from.
    func bottomAnchoredScroll(_ enabled: Bool = true, followsGrowth: Bool = true) -> some View {
        modifier(BottomAnchoredScroll(enabled: enabled, followsGrowth: followsGrowth))
    }
}

private struct BottomAnchoredScroll: ViewModifier {
    let enabled: Bool
    let followsGrowth: Bool

    func body(content: Content) -> some View {
        if !enabled {
            content
        } else if #available(macOS 15, iOS 18, *) {
            content.modifier(SplitRoles(followsGrowth: followsGrowth))
        } else {
            content.defaultScrollAnchor(.bottom)
        }
    }
}

/// macOS 26 moves a feed that just grew from fitting to overflowing once more, by the offset it had while it fitted
/// (measured on a macOS 26 runner: -776 pt in an 800 pt view, with no content change), leaving the open of a chat
/// whose messages arrived late short of its bottom. The feed undoes that one move.
enum FitShift {
    /// A shorter move is taken for a reader's scroll step: a chat that nearly filled its view is left alone.
    static let minimum: CGFloat = 44
    /// How long after the overflow a move is watched (traced: it came within the same burst of layouts, after the
    /// feed's own scroll to its bottom, on the third update in a plain feed and the seventh in a following one).
    static let window: TimeInterval = 1

    /// Whether a move of `move` points, the first with the content unchanged since the feed overflowed, is the
    /// system's: the view sat at the bottom and moved up by the whole offset it had while the content fitted.
    static func isSystemMove(fitOffset: CGFloat, wasAtBottom: Bool, by move: CGFloat) -> Bool {
        wasAtBottom && fitOffset <= -minimum && abs(move - fitOffset) <= 1
    }
}

/// What the modifier reads off the scroll view's geometry. The container already leaves out a bottom inset (a composer
/// laid over the bottom: measured, a 400 pt view with a 108 pt inset reports a 292 pt container).
struct BottomScrollMetrics: Equatable {
    var content: CGFloat
    var offset: CGFloat
    /// The offset at which the content's bottom shows; at or below 0 the content fits the view.
    var bottomOffset: CGFloat

    var overflows: Bool { bottomOffset > 0 }
    /// Within the following feed's own tolerance (`ChatFeedFollowTracker`'s epsilon).
    var atBottom: Bool { bottomOffset - offset <= 1 }

    /// Whether an overflowing view that sat at the bottom follows this growth: only when the view itself did not move
    /// in the same update, so a reader's scroll (or a jump to a row) that lands together with a height change is never
    /// undone. (Growing past the view is `BottomHold`'s.)
    static func followsGrowth(from old: Self, to new: Self) -> Bool {
        old.overflows && old.atBottom && new.content > old.content && new.offset == old.offset
    }
}

/// A feed that grew past its view is held at its bottom for a moment: one pull does not land in a lazy stack (its
/// estimated rows resize under it, and the system moves it back by the offset it had while it fitted — traced on
/// macOS 27: the fitting view at -652, the content at 4860, pulled, then 7035, then back to -652 and the top).
///
/// Writers while held: the modifier's pull (`scrollTo(edge: .bottom)`) wins over the system's moves and the lazy stack's
/// resizes; the reader's touch, drag or wheel wins over the modifier (the hold ends at once and is not taken up again).
/// It ends by itself `window` after the overflow; later growth at the bottom is followed by `followsGrowth(from:to:)`.
enum BottomHold {
    static let window: TimeInterval = 1

    enum Step: Equatable {
        /// Scroll to the bottom.
        case pull
        /// At the bottom: keep holding (and keep the pull's target).
        case stay
        /// The hold is over.
        case release
    }

    static func step(_ new: BottomScrollMetrics, now: Date, until: Date) -> Step {
        if now > until || !new.overflows { return .release }
        return new.atBottom ? .stay : .pull
    }
}

@available(macOS 15, iOS 18, *)
extension BottomHold {
    /// The reader is moving the view: their input ends the hold. (`.animating` is a programmatic scroll.)
    static func readerMoves(_ phase: ScrollPhase) -> Bool {
        phase == .tracking || phase == .interacting || phase == .decelerating
    }
}

@available(macOS 15, iOS 18, *)
extension BottomScrollMetrics {
    init(_ geometry: ScrollGeometry) {
        content = geometry.contentSize.height
        offset = geometry.contentOffset.y
        bottomOffset = geometry.contentSize.height - geometry.containerSize.height
    }
}

@available(macOS 15, iOS 18, *)
private struct SplitRoles: ViewModifier {
    let followsGrowth: Bool
    /// The content is taller than the view: read after a layout, so the initial offset is applied by then.
    @State private var overflows = false
    @State private var position = ScrollPosition()
    /// The offset the view had while the content last fitted (negative: a short chat drawn at the bottom), and until
    /// when, once the content overflowed, a move may still be the system's.
    @State private var fitWatch: (offset: CGFloat, until: Date?)?
    /// Until when a feed that grew past its view is held at its bottom (`BottomHold`).
    @State private var holdUntil: Date?

    func body(content: Content) -> some View {
        let whileFits: UnitPoint? = overflows ? nil : .bottom
        content
            // While the content fits, the other two roles too: a short chat sits at the bottom.
            .defaultScrollAnchor(whileFits, for: .initialOffset)
            .defaultScrollAnchor(whileFits, for: .alignment)
            .defaultScrollAnchor(.bottom, for: .sizeChanges)
            .scrollPosition($position)
            .onScrollPhaseChange { _, phase in
                if holdUntil != nil, BottomHold.readerMoves(phase) { holdUntil = nil }
            }
            .onScrollGeometryChange(for: BottomScrollMetrics.self, of: BottomScrollMetrics.init) { old, new in
                if overflows != new.overflows { overflows = new.overflows }
                if !new.overflows {
                    fitWatch = (new.offset, nil)
                } else if let watch = fitWatch {
                    // The watch ends at the first move with the content unchanged, or shortly after the overflow (the
                    // system's move comes in the same burst of layouts): a reader's later scroll is never taken for it.
                    let now = Date()
                    let until = watch.until ?? now.addingTimeInterval(FitShift.window)
                    let settled = old.overflows && new.content == old.content && new.offset != old.offset
                    fitWatch = settled || now > until ? nil : (watch.offset, until)
                    let move = new.offset - old.offset
                    if settled, now <= until,
                       FitShift.isSystemMove(fitOffset: watch.offset, wasAtBottom: old.atBottom, by: move) {
                        position.scrollTo(edge: .bottom)
                        return
                    }
                }
                if followsGrowth, !old.overflows, new.overflows {
                    // Grew past the view: the size-change role does not carry a fitting feed's bottom over.
                    holdUntil = Date().addingTimeInterval(BottomHold.window)
                }
                if let until = holdUntil {
                    // A caller that takes the growth over (a jump to a row) ends the hold too.
                    switch followsGrowth ? BottomHold.step(new, now: Date(), until: until) : .release {
                    case .pull:
                        position.scrollTo(edge: .bottom)
                        return
                    case .stay:
                        return
                    case .release:
                        holdUntil = nil
                    }
                }
                // A lazy stack's size-change role alone lets a growing last row push the bottom out of view (it is
                // the initial-offset role that held it): a view that sat at the bottom follows the growth.
                if followsGrowth, BottomScrollMetrics.followsGrowth(from: old, to: new) {
                    position.scrollTo(edge: .bottom)
                } else if position.edge != nil {
                    // The pull has landed: drop its target, or a later jump to a row would snap back to the bottom
                    // on the next content change.
                    position = ScrollPosition()
                }
            }
    }
}
