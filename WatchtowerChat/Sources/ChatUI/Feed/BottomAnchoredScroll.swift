import SwiftUI

public extension View {
    /// Opens a scroll view at its content's bottom, keeps the bottom in place while the content grows: what
    /// `.defaultScrollAnchor(.bottom)` does, without its scroll cost. Content shorter than the view sits at the view's
    /// bottom only when it carries `bottomAlignedInScroll`: every caller puts it on the scroll view's content.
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
    /// followed; a feed the reader is moving when it overflows is not held, and the reader's touch, drag or wheel, or
    /// a caller's animated jump to a row, ends a hold; a screen closed mid-open takes its state with it.
    ///
    /// `FitShift` (undoing the macOS 26 move back after the overflow) is only a safety net now: content that carries
    /// `bottomAlignedInScroll`, as every caller's does, has no offset while it fits, so there is no move to undo. It
    /// stays for content without the box, where a `followsGrowth: false` caller would open short of its bottom.
    ///
    /// `followsGrowth` false leaves the growth to the caller: a feed with its own follow logic, or one showing a
    /// focused row that a growth must not pull away from.
    func bottomAnchoredScroll(_ enabled: Bool = true, followsGrowth: Bool = true) -> some View {
        modifier(BottomAnchoredScroll(enabled: enabled, followsGrowth: followsGrowth))
    }

    /// Sits a scroll view's content shorter than the view at the view's bottom: the content of a
    /// `bottomAnchoredScroll` carries it, outermost, inside the `ScrollView`.
    ///
    /// The content is laid out in a box at least as tall as the view, so a short chat's scroll offset stays 0. The
    /// scroll anchor's `.alignment` role moves the offset instead, and over a lazy stack on macOS 26 that can repeat
    /// for seconds and block the main thread (#3234, traced: content 347 and 346 pt tall in turn, offset 0 and -73,
    /// about a layout a millisecond).
    ///
    /// A frame read for the real content (a follow tracker's) goes inside, before this.
    func bottomAlignedInScroll(_ enabled: Bool = true) -> some View {
        modifier(BottomAlignedInScroll(enabled: enabled))
    }
}

private struct BottomAlignedInScroll: ViewModifier {
    let enabled: Bool

    func body(content: Content) -> some View {
        if enabled {
            ZStack(alignment: .bottom) {
                // The visible height, less the scroll view's insets, kept in no state. When the view itself is resized
                // the box follows one layout pass late (measured, 420 to 400 pt: a passing 20 pt overflow, then none).
                Color.clear.containerRelativeFrame(.vertical)
                content
            }
        } else {
            content
        }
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

    /// The offset the view had while the content last fitted (negative: a short chat drawn at the bottom), and until
    /// when, once the content overflowed, a move may still be the system's (nil while it still fits).
    struct Watch: Equatable {
        var offset: CGFloat
        var until: Date?
    }

    /// Whether a move of `move` points, the first with the content unchanged since the feed overflowed, is the
    /// system's: the view sat at the bottom and moved up by the whole offset it had while the content fitted.
    static func isSystemMove(fitOffset: CGFloat, wasAtBottom: Bool, by move: CGFloat) -> Bool {
        wasAtBottom && fitOffset <= -minimum && abs(move - fitOffset) <= 1
    }
}

@available(macOS 15, iOS 18, *)
extension FitShift {
    /// The shift is undone only while the view is at rest: a reader's drag, flick or wheel, or a caller's animated
    /// jump, is never pulled back to the bottom.
    static func watches(in phase: ScrollPhase) -> Bool { phase == .idle }

    /// The watch after the view enters `phase`: a scroll phase ends a watch already running (the content overflowed,
    /// its window started); one still waiting while the content fits is kept, since only a later fitting layout
    /// would seed it again and a phase over fitting content may bring none.
    static func watch(_ watch: Watch?, enteringPhase phase: ScrollPhase) -> Watch? {
        watches(in: phase) || watch?.until == nil ? watch : nil
    }

    /// The watch on a layout with the content overflowing in `phase`: a waiting watch starts its window only at rest.
    /// Overflowing under a gesture or a caller's jump drops it, so no window runs on into the rest after it, where a
    /// row jump by the fit offset would be taken for the system's move. A running watch keeps its window.
    static func watch(_ watch: Watch?, overflowingIn phase: ScrollPhase, now: Date) -> Watch? {
        guard let watch else { return nil }
        if watch.until != nil { return watch }
        return watches(in: phase) ? Watch(offset: watch.offset, until: now.addingTimeInterval(window)) : nil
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
/// Writers while held: the modifier's pull (`scrollTo(edge: .bottom)`, unanimated) wins over the system's moves and the
/// lazy stack's resizes. Any other scroll wins over the modifier: the reader's touch, drag or wheel, and a caller's
/// animated jump to a row, end the hold at once (it is not taken up again), and a feed the reader is already moving
/// when it overflows is not held at all. The hold ends by itself `window` after the overflow (a scheduled end, not the
/// next layout), when the content fits again, or when the caller turns `followsGrowth` off. Its bottom target stays
/// while the hold is live (a lazy row resizing under the landed view is held at once) and is dropped whenever the
/// hold ends, so a later jump to a row is never snapped back. Later growth at the bottom is followed by
/// `followsGrowth(from:to:)`.
enum BottomHold {
    static let window: TimeInterval = 1

    enum Step: Equatable {
        /// Scroll to the bottom.
        case pull
        /// At the bottom: keep holding, the pull's target kept.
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
    /// Whether a feed that just grew past its view is held, given the scroll phase it is in: only a view at rest (a
    /// reader dragging, flicking or wheeling, or a caller's jump still animating, keeps their scroll).
    static func arms(in phase: ScrollPhase) -> Bool {
        phase == .idle
    }

    /// Whether a phase change ends a hold: every phase but rest. The modifier's own pull is unanimated and does not
    /// move the view through a phase, so `.animating` is a caller's jump.
    static func ends(at phase: ScrollPhase) -> Bool {
        phase != .idle
    }
}

/// The hold's clock, and what the hold is doing, for tests: production has none and holds on the wall clock for
/// `BottomHold.window`. A test opens the feed under a seam with a long window, then moves its clock past the deadline
/// (`advance`), so no layout of a loaded machine can outrun the hold and its end is the test's own step.
@MainActor @Observable
final class BottomHoldSeam {
    let window: TimeInterval
    private(set) var now = Date(timeIntervalSinceReferenceDate: 0)
    /// Reported by the modifier after each change: a hold is live, a bottom target is pending.
    var held = false
    var targeted = false
    @ObservationIgnored private var sleepers: [UUID: (until: Date, wake: CheckedContinuation<Void, Never>)] = [:]

    init(window: TimeInterval) {
        self.window = window
    }

    /// Moves the clock on, waking every sleep whose deadline passed.
    func advance(by seconds: TimeInterval) {
        now = now.addingTimeInterval(seconds)
        for (id, sleeper) in sleepers where sleeper.until <= now {
            sleepers[id] = nil
            sleeper.wake.resume()
        }
    }

    /// Returns at `until` on this clock, or at once when the task is cancelled.
    func sleep(until: Date) async {
        guard until > now else { return }
        let id = UUID()
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled { continuation.resume() } else { sleepers[id] = (until, continuation) }
            }
        } onCancel: {
            Task { @MainActor in self.sleepers.removeValue(forKey: id)?.wake.resume() }
        }
    }
}

private struct BottomHoldSeamKey: EnvironmentKey {
    static let defaultValue: BottomHoldSeam? = nil
}

extension EnvironmentValues {
    var bottomHoldSeam: BottomHoldSeam? {
        get { self[BottomHoldSeamKey.self] }
        set { self[BottomHoldSeamKey.self] = newValue }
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
    @Environment(\.bottomHoldSeam) private var seam
    /// The content is taller than the view: read after a layout, so the initial offset is applied by then.
    @State private var overflows = false
    @State private var position = ScrollPosition()
    @State private var fitWatch: FitShift.Watch?
    /// The view's scroll phase, kept so a hold is not armed under a reader's moving finger.
    @State private var phase = ScrollPhase.idle
    /// Until when a feed that grew past its view is held at its bottom (`BottomHold`).
    @State private var holdUntil: Date?

    func body(content: Content) -> some View {
        let whileFits: UnitPoint? = overflows ? nil : .bottom
        content
            // No `.alignment` role: it loops over a lazy stack on macOS 26 (#3234, `bottomAlignedInScroll`).
            .defaultScrollAnchor(whileFits, for: .initialOffset)
            .defaultScrollAnchor(.bottom, for: .sizeChanges)
            .scrollPosition($position)
            .onScrollPhaseChange { _, new in
                phase = new
                if BottomHold.ends(at: new) { endHold() }
                // A reader's gesture (or a caller's jump) wins over the fit shift too: its move is never undone.
                fitWatch = FitShift.watch(fitWatch, enteringPhase: new)
            }
            .onChange(of: followsGrowth) { _, follows in
                if !follows { endHold() }
            }
            // The hold's own end: without it the hold and its bottom target would outlive the window until the next
            // layout.
            .task(id: holdUntil) {
                guard let until = holdUntil else { return }
                if let seam {
                    await seam.sleep(until: until)
                } else {
                    try? await Task.sleep(for: .seconds(max(0, until.timeIntervalSinceNow)))
                }
                if !Task.isCancelled, holdUntil == until { endHold() }
            }
            // Read only under a test's seam: in production the body never depends on `position`, so a pull or a drop
            // during a followed stream does not re-run it.
            .onChange(
                of: HoldReport(held: seam != nil && holdUntil != nil, targeted: seam != nil && position.edge != nil),
                initial: true
            ) { _, report in
                seam?.held = report.held
                seam?.targeted = report.targeted
            }
            .onScrollGeometryChange(for: BottomScrollMetrics.self, of: BottomScrollMetrics.init) { old, new in
                if overflows != new.overflows { overflows = new.overflows }
                if undoesFitShift(from: old, to: new) {
                    pullToBottom()
                    return
                }
                if followsGrowth, !old.overflows, new.overflows, BottomHold.arms(in: phase) {
                    // Grew past the view: the size-change role does not carry a fitting feed's bottom over.
                    holdUntil = now.addingTimeInterval(seam?.window ?? BottomHold.window)
                }
                if let until = holdUntil {
                    switch followsGrowth ? BottomHold.step(new, now: now, until: until) : .release {
                    case .pull:
                        pullToBottom()
                        return
                    case .stay:
                        // The target stays while the hold is live: a lazy row resizing under it is held at once. Every
                        // end of the hold (its deadline, any scroll phase, `followsGrowth` off) drops it. A view that
                        // was already at the bottom when the hold armed (seen on macOS 26 CI) had no pull, so the
                        // target is set here; at the bottom it moves nothing.
                        if position.edge == nil { pullToBottom() }
                        return
                    case .release:
                        holdUntil = nil
                    }
                }
                // A lazy stack's size-change role alone lets a growing last row push the bottom out of view (it is
                // the initial-offset role that held it): a view that sat at the bottom follows the growth.
                if followsGrowth, BottomScrollMetrics.followsGrowth(from: old, to: new) {
                    pullToBottom()
                } else {
                    dropTarget()
                }
            }
    }

    /// Watches the system's move back by the fit offset after the content overflowed, and says whether `new` is it.
    /// The watch ends at the first move with the content unchanged, or shortly after the overflow (the system's move
    /// comes in the same burst of layouts): a reader's later scroll is never taken for it. A held feed
    /// (`followsGrowth`) needs none of this; it is for the callers that follow on their own.
    private func undoesFitShift(from old: BottomScrollMetrics, to new: BottomScrollMetrics) -> Bool {
        if !new.overflows {
            fitWatch = FitShift.Watch(offset: new.offset)
            return false
        }
        let now = Date()
        guard let watch = FitShift.watch(fitWatch, overflowingIn: phase, now: now), let until = watch.until else {
            fitWatch = nil
            return false
        }
        let settled = old.overflows && new.content == old.content && new.offset != old.offset
        fitWatch = settled || now > until ? nil : FitShift.Watch(offset: watch.offset, until: until)
        return settled && now <= until && FitShift.watches(in: phase)
            && FitShift.isSystemMove(fitOffset: watch.offset, wasAtBottom: old.atBottom, by: new.offset - old.offset)
    }

    private struct HoldReport: Equatable {
        var held: Bool
        var targeted: Bool
    }

    private var now: Date { seam?.now ?? Date() }

    /// Unanimated, so it moves the view through no scroll phase and is never taken for a caller's jump.
    private func pullToBottom() {
        var transaction = Transaction()
        transaction.disablesAnimations = true
        withTransaction(transaction) { position.scrollTo(edge: .bottom) }
    }

    /// The pull has landed: drop its target, or a later jump to a row would snap back to the bottom on the next
    /// content change.
    private func dropTarget() {
        if position.edge != nil { position = ScrollPosition() }
    }

    private func endHold() {
        holdUntil = nil
        dropTarget()
    }
}
