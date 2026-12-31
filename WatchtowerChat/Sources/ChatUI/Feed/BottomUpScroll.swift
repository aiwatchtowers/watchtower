import Observation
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
    @State private var ownPlace = BottomUpPlace()
    private let sharedPlace: BottomUpPlace?
    private var place: BottomUpPlace { sharedPlace ?? ownPlace }

    public init(
        endID: String = "bottom-up-scroll-end",
        shortAtBottom: Bool = true,
        scrollSpace: String = "bottom-up-scroll",
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.init(endID: endID, shortAtBottom: shortAtBottom, scrollSpace: scrollSpace, place: nil, content: content)
    }

    /// `place` is the caller's own, to read the scroll's offset and moves from.
    init(
        endID: String,
        shortAtBottom: Bool,
        scrollSpace: String,
        place: BottomUpPlace?,
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.sharedPlace = place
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
                .coordinateSpace(name: BottomUpPlace.contentSpace)
                .environment(\.bottomUpPlace, place)
                .frame(minHeight: shortAtBottom ? nil : geo.size.height + insets.top + insets.bottom, alignment: .bottom)
                .modifier(ScrollBarStrip(width: geo.size.width))
            }
            .coordinateSpace(name: scrollSpace)
            .contentMargins(.top, insets.bottom, for: .scrollIndicators)
            .contentMargins(.bottom, insets.top, for: .scrollIndicators)
            .ignoresSafeArea(edges: .vertical)
            .modifier(UprightBarEdges(insets: insets))
        }
    }
}

/// Flips the scroll view, and on the iPhone lays the page's colour over both its ends, under the navigation bar and
/// under the composer or the tab bar.
///
/// From iOS 26 on the system blurs a scroll view's edges under the bars. It takes the navigation bar for a bar over the
/// flipped view's own top, which is drawn at the screen's bottom: the blur reached from the bar down to the composer,
/// over the whole feed. Hiding that one edge is enough; the other draws nothing here, so all are off and neither can come
/// back. The colour is what the app's opaque bottom bars have: without it messages are read through the title, and, on a
/// screen with no composer, through the tab bar's labels.
private struct UprightBarEdges: ViewModifier {
    /// The safe area's: the bars and what hangs on them.
    let insets: EdgeInsets

    #if os(macOS)
    func body(content: Content) -> some View { content.scaleEffect(y: -1) }
    #else
    func body(content: Content) -> some View {
        withoutSystemEdges(content)
            .scaleEffect(y: -1)
            .overlay {
                // Each band is held to its own end of the screen. In one column they pushed each other over the messages
                // once the keyboard and the composer were taller than what they left of the feed. The clear view fills
                // the screen for them: a band alone in the safe area is not moved out of it on iOS 26.
                Color.clear
                    .overlay(alignment: .top) { Rectangle().fill(.background).frame(height: insets.top) }
                    .overlay(alignment: .bottom) { Rectangle().fill(.background).frame(height: insets.bottom) }
                    .ignoresSafeArea(edges: .vertical)
                    .allowsHitTesting(false)
            }
    }

    @ViewBuilder
    private func withoutSystemEdges(_ content: Content) -> some View {
        if #available(iOS 26, *) { content.scrollEdgeEffectHidden() } else { content }
    }
    #endif
}

/// Leaves a scroll bar that is always shown (a mouse is connected, or the system setting says so) its strip of the view
/// even while the content fits and there is no bar: the rows then keep one width. Otherwise the bar changes it, and on
/// macOS 26 a chat exactly as tall as its view went back and forth between the two widths without end.
private struct ScrollBarStrip: ViewModifier {
    /// The scroll view's.
    let width: CGFloat

    #if os(macOS)
    @State private var bar = Self.systemBar

    private static var systemBar: CGFloat {
        guard NSScroller.preferredScrollerStyle == .legacy else { return 0 }
        return NSScroller.scrollerWidth(for: .regular, scrollerStyle: .legacy)
    }

    func body(content: Content) -> some View {
        content
            .frame(width: max(0, width - bar))
            .frame(maxWidth: .infinity, alignment: .leading)
            .onReceive(NotificationCenter.default.publisher(for: NSScroller.preferredScrollerStyleDidChangeNotification)) { _ in
                bar = Self.systemBar
            }
    }
    #else
    func body(content: Content) -> some View { content }
    #endif
}

/// Keeps the reader's place in a `BottomUpScroll`: the topmost item on screen stays where it is, whatever arrives,
/// grows, shrinks or goes below it. At the newest end the feed stays at the end instead.
///
/// The scroll view holds the distance to the newest end, so a change there pushes the text being read. In one layout
/// pass the items report their new frames first, with the offset still the old one; then the lazy stack may move the
/// offset to hold the lowest item on screen, which is wrong when that item itself grew or went. So the first frame
/// that changes opens a pass, the place moves as soon as the topmost item has its new frame, and a move by the lazy
/// stack in the same pass is put right.
@MainActor
final class BottomUpPlace {
    init() {
        #if DEBUG
        FeedWorkDue.watch(self) { $0.hasWorkDue }
        #endif
    }

    /// The content's own space: an item's frame there changes with the layout, not with scrolling.
    static let contentSpace = "bottom-up-content"
    /// A row's own space, the right way up: a bubble's distance from its row's top.
    static let rowSpace = "bottom-up-row"

    /// The offset and the items on screen before a layout, the best one to hold first: the topmost with a name (a
    /// message), then the topmost of the others (a button, a card).
    private struct Place {
        struct Item {
            let id: UUID
            let name: String?
            let frame: CGRect
        }

        /// A bubble inside a row (`bubbles`), and where its top was in the content.
        struct Bubble {
            let row: String
            let piece: String
            let top: CGFloat
        }

        let offset: CGFloat
        let onScreen: [Item]
        /// Held before `onScreen`: the bubble across the top edge of the view.
        var bubble: Bubble?
    }

    /// One layout pass: the place before it, and the offset that holds it.
    private struct Pass {
        let before: Place
        var target: CGFloat
        /// The lazy stack moved the offset, and it was put right.
        var putRight = false
        /// A jump to the newest end landed short of it.
        var lands = false
        /// Opened as the feed came back into a window (`contentSizeChanged`): the reader's finger ends it.
        var comesBack = false
    }

    /// How far layout changes below the reader have moved the offset in all; the reader's scrolling is not in it.
    private(set) var shifted: CGFloat = 0
    private var frames: [UUID: CGRect] = [:]
    /// The items that have a name, by it.
    private var named: [String: UUID] = [:]
    /// Items that left with the whole feed (`isCovered`): their frames tell what grew once they are back.
    private var covered: Set<UUID> = []
    /// The bubbles of the rows, by the row's name and the piece's id, for a look that draws a reply's steps above its
    /// text: what folds there moves the text inside its row. Each is known by its frame in the row's own space, counted
    /// from the row's top: an animated layout tells a row its last frame at once, but a view inside it every step, and
    /// so a row that only moves takes its bubbles along. They are no items: only the place held looks at them.
    private var bubbles: [String: [String: (id: UUID, inRow: CGRect)]] = [:]
    /// The items between the newest end and the rows (a footer, or a host's cards). A lazy stack takes its own off
    /// this list as it drops them.
    private var belowRows: Set<UUID> = []
    private var pass: Pass?
    private var isMoving = false
    private var isJumping = false
    private var jumps = 0
    #if os(iOS)
    fileprivate let frameAsks = BottomUpFrameAsks()
    #endif
    /// Where the jump under way began, and whether the offset ever left it.
    private var jumpStart: CGFloat?
    private var jumpMoved = false
    private var lastOffset: CGFloat?
    private var isLayingOutAgain = false
    /// The reader scrolled, or a jump went to a message, since the feed opened or last rested at its newest end. At
    /// that end it tells one who ran out of room on the way there, and whose text is held, from a feed that stays.
    private var isScrolled = false
    /// SwiftUI may land a jump some layouts after it was asked to: what moves the feed until then is not the reader,
    /// unless it is their finger.
    private var landsBy = Date.distantPast
    /// A jump to the newest end is under way or has just ended, and the reader did not take the feed over.
    private var isLanding = false
    /// How long that may take.
    var landing: TimeInterval = 0.3
    /// How many view heights of rows `layOutAgain` goes through at most, a bound on the time it takes.
    private static let walk = 200
    private var afterPass: (() -> Void)?
    #if os(macOS)
    private var afterRelease: (() -> Void)?
    /// `show` moved nothing for a gesture, nor had the caller bring the row: its landing yields.
    private var yieldsAtLanding = false
    #endif
    private var relayouts = BottomUpRelayoutLimit()
    private var selfMoves = BottomUpSelfMoves()
    /// Work of `after` not run yet; the polls that wait for the reader's gesture to end are counted apart.
    private var due = 0
    private var readerWaits = 0
    /// Seconds that only go up, and where a report of a feed that keeps moving goes. Tests set both.
    var clock: () -> TimeInterval = { FeedClock.uptime }
    var report: (String) -> Void = BottomUpMovesLog.write

    /// What a view may watch: it changes when the awaited item comes into view, not with every scroll.
    @Observable
    final class Returns {
        fileprivate(set) var count = 0
    }

    /// After a scroll step, a layout change, another height of the view or a jump. It runs on every step, so it may only note the time.
    var onChange: (() -> Void)?
    /// In place of `onChange` for a scroll step of the reader's own.
    var onReaderScroll: (() -> Void)?
    /// Also at the newest end the text on screen is held: nobody sees what comes there.
    var holdsAtEnd = false
    /// The row a jump to a place is going to, how much of it is to be above the view, the rows it is among, oldest
    /// first (none: not known), and the caller's `scrollTo` for a row the phone's own search did not find (once).
    private var wanted: (name: String, hidden: CGFloat, rows: [String], bring: ((String) -> Void)?)?
    #if DEBUG
    /// How jumps to a row that was not laid out found it, for tests: the phone's seek, the walk from the newest end, the
    /// caller's `scrollTo` once both missed (`brought`), or the caller's `scrollTo` in the update of `show`.
    struct Finds: Equatable {
        var seek = 0
        var walk = 0
        var brought = 0
        var scrolledTo = 0
    }
    private(set) var finds = Finds()
    /// Tests: the seek and the walk find nothing, as when both miss a row that is loaded.
    static var seekAndWalkMiss = false
    /// Tests: the landing's first turn finds the feed not ready, as when it gets its size only by the second.
    static var firstTurnNotReady = false
    #endif

    /// How a jump to a row ended.
    enum Landing {
        case landed
        /// The row was nowhere to be found.
        case failed
        /// Another jump took the feed over.
        case interrupted
        /// The reader's finger or gesture took the feed before it got there: it stands where they hold it, which is no
        /// place of theirs until they move it.
        case yielded
    }

    /// Told once how the jump to a row under way ends.
    private var onLanding: ((Landing) -> Void)?
    /// The jump to a place could not land: the view has no window or no height yet.
    private var waitsForSize = false
    /// The look at a row the caller scrolled to (`willJump(to:)`), queued until SwiftUI has landed its scroll.
    private var rowCheck: DispatchWorkItem?

    let returns = Returns()
    private var awaited: String?

    /// Counts a return once the named item is in view; nil waits for none.
    func awaitReturn(to name: String?) {
        awaited = name
    }

    /// The offset is a guess: the awaited item has not come into view, and the items on screen are rows of the lazy
    /// stack. With only other items on screen (a footer taller than the view) it is exact: they stand between the
    /// newest end and the rows. The answer being written is one of them, though it has a name.
    var endIsGuessed: Bool {
        guard awaited != nil else { return false }
        guard let offset else { return true }
        let onScreen = placeNow(at: offset).onScreen
        return onScreen.isEmpty || onScreen.contains { $0.name != nil && !belowRows.contains($0.id) }
    }

    private func checkReturn() {
        guard let name = awaited, screensAway(name) == 0 else { return }
        awaited = nil
        // Not in the middle of a layout.
        DispatchQueue.main.async { [returns] in returns.count += 1 }
    }

    #if os(macOS)
    weak var scroll: NSScrollView? {
        didSet { if scroll !== oldValue { observe() } }
    }
    private var observers: [NSObjectProtocol] = []
    private var liveObservers: [NSObjectProtocol] = []
    /// When the scroll under way (a trackpad gesture, its momentum, steps of a mouse wheel) last moved the feed; nil
    /// with none.
    private var liveSince: TimeInterval?
    /// A gesture silent for so long is taken for over, should its end never be told.
    static let liveLasts: TimeInterval = 5
    /// When the opening that a gesture began before (`newOpening`) came; nil with none. Its momentum may go on, but it is
    /// no scrolling of this chat's reader: the feed stands where the opening put it. For `liveLasts` from the opening at
    /// most, steps put back or not: an input that tells no start of its own is not held off for longer.
    private var leftoverSince: TimeInterval?
    /// Where the feed was before a step nothing has claimed yet: one in the caller's own scroll to a row, or in a
    /// leftover gesture. The live scroll notice that AppKit posts right after a step of the reader's claims it
    /// (`liveScrolled`); a step of SwiftUI's has none.
    private var unclaimedFrom: CGFloat?
    private var unclaimedSteps = 0
    /// A leftover step whose claim a later step of the same turn took over (#3466): nothing puts it back, so it stays and
    /// is reported.
    private var isLeftoverKept = false
    private var unclaimedIsLeftover = false
    var offset: CGFloat? { scroll?.contentView.bounds.origin.y }
    private var viewHeight: CGFloat { scroll?.contentView.bounds.height ?? 0 }
    private var contentHeight: CGFloat { scroll?.documentView?.frame.height ?? 0 }

    private func observe() {
        observers.forEach(NotificationCenter.default.removeObserver)
        observers = []
        lastOffset = offset
        observeGestures()
        guard let clip = scroll?.contentView else { return }
        goToWanted()
        clip.postsBoundsChangedNotifications = true
        clip.postsFrameChangedNotifications = true
        observers = [
            NotificationCenter.default.addObserver(
                forName: NSView.boundsDidChangeNotification, object: clip, queue: nil
            ) { [weak self] _ in
                MainActor.assumeIsolated { self?.offsetChanged() }
            },
            // Another size posts no change of the bounds.
            NotificationCenter.default.addObserver(
                forName: NSView.frameDidChangeNotification, object: clip, queue: nil
            ) { [weak self] _ in
                MainActor.assumeIsolated {
                    self?.landWhenSized()
                    self?.onChange?()
                }
            }
        ]
        guard let content = scroll?.documentView else { return }
        content.postsFrameChangedNotifications = true
        observers.append(NotificationCenter.default.addObserver(
            forName: NSView.frameDidChangeNotification, object: content, queue: nil
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.goToWanted() }
        })
    }

    private func observeGestures() {
        let center = NotificationCenter.default
        liveObservers.forEach(center.removeObserver)
        liveObservers = []
        liveSince = nil
        leftoverSince = nil
        guard let scroll else { return }
        func on(_ name: Notification.Name, _ work: @escaping @MainActor (BottomUpPlace) -> Void) {
            liveObservers.append(center.addObserver(forName: name, object: scroll, queue: nil) { [weak self] _ in
                MainActor.assumeIsolated { self.map(work) }
            })
        }
        on(NSScrollView.willStartLiveScrollNotification) {
            $0.liveSince = $0.clock()
            $0.leftoverSince = nil
        }
        on(NSScrollView.didLiveScrollNotification) { $0.liveScrolled() }
        on(NSScrollView.didEndLiveScrollNotification) {
            $0.liveSince = nil
            $0.leftoverSince = nil
        }
    }

    /// A step of a gesture or a wheel, posted right after it moved the feed.
    private func liveScrolled() {
        let from = unclaimedFrom
        unclaimedFrom = nil
        if isLeftover {
            if let from { move(to: from) }
            return
        }
        // Alone it starts nothing, nor brings back a gesture taken for over: no end might follow.
        if isScrolledByReader { liveSince = clock() }
        // The reader's step in the caller's own scroll to a row: what `offsetChanged` left open is theirs.
        guard from != nil else { return }
        if isGoingToRow, readerHoldsFeed { yieldToReadersHold() }
        if pass == nil, !isMoving, !isJumping { scrolled(isStep: true) }
    }

    private var isLeftover: Bool { leftoverSince.map { clock() - $0 < Self.liveLasts } ?? false }

    /// A leftover step of the last gesture's momentum waits for its notice to put it back, or for the next turn.
    private var isLeftoverPending: Bool { unclaimedFrom != nil && unclaimedIsLeftover }

    /// The feed left its window: a gesture there is over, whether or not its end is told, and what waited for it is
    /// dropped.
    func leftWindow() {
        liveSince = nil
        leftoverSince = nil
        afterRelease = nil
    }

    deinit { (observers + liveObservers).forEach(NotificationCenter.default.removeObserver) }
    #else
    weak var scroll: UIScrollView? {
        didSet { if scroll !== oldValue { observe() } }
    }
    private var observers: [NSKeyValueObservation] = []
    var offset: CGFloat? { scroll?.contentOffset.y }
    /// The iPhone has no leftover step: a finger tells its own start.
    private var isLeftoverPending: Bool { false }
    private var viewHeight: CGFloat { scroll?.bounds.height ?? 0 }
    private var contentHeight: CGFloat { scroll?.contentSize.height ?? 0 }

    private func observe() {
        observers = []
        lastOffset = offset
        guard let scroll else { return }
        // Another height is reported here too: the offset is the bounds' origin, and setting the bounds sets it.
        observers = [
            scroll.observe(\.contentOffset) { [weak self] _, _ in
                MainActor.assumeIsolated { self?.offsetChanged() }
            },
            scroll.observe(\.contentSize) { [weak self] _, _ in
                MainActor.assumeIsolated { self?.contentSizeChanged() }
            }
        ]
    }

    /// The feed came back into a window in this turn of the run loop.
    private var isComingBack = false

    /// The feed is back in a window, as after a screen pushed over it.
    func cameBack() {
        isComingBack = true
        DispatchQueue.main.async { [weak self] in self?.isComingBack = false }
        putStartRight()
    }

    /// On the way back from a screen pushed over the feed, iOS 26 lays it out to another height and moves the offset
    /// right after, with no item moved: the reader's text went down by some 100 points. The pass opened here puts the
    /// offset back. Only then: a pass left open into the next turn would take back the next scroll step.
    private func contentSizeChanged() {
        if isComingBack, pass == nil, !isJumpLanding, !isScrolledByReader {
            openPass()
            pass?.comesBack = true
        }
        goToWanted()
    }
    #endif

    func itemAppeared(_ id: UUID, frame: CGRect, name: String? = nil, isBelowRows: Bool = false) {
        if covered.remove(id) != nil, let old = frames[id], old != frame { itemMoved(id, to: frame) }
        let isNew = frames[id] == nil
        if isBelowRows { belowRows.insert(id) }
        if isNew { frames[id] = frame }
        // `itemMoved` may have brought the frame first.
        let isNamed = name.map { named[$0] != id } ?? false
        if let name { named[name] = id }
        layOutAgainSoon(for: frame)
        checkReturn()
        goToWanted(movedBy: id)
        // The lazy stack may build the rows on screen anew in the middle of a pass.
        follow(id)
        if isNew || isNamed { onChange?() }
    }

    /// The footer's first view becomes the answer being written, or stops being it.
    func itemRenamed(_ id: UUID, from old: String?, to new: String?) {
        if let old, named[old] == id { named[old] = nil }
        if let new { named[new] = id }
        onChange?()
    }

    /// Another screen covers the feed: UIKit took it out of the window, and each of its items says that it left.
    private var isCovered: Bool {
        #if os(macOS)
        false
        #else
        scroll.map { $0.window == nil } ?? false
        #endif
    }

    /// The feed is back, and its items with it: the ones that did not come are gone.
    private func dropCovered() {
        guard !covered.isEmpty, !isCovered else { return }
        for id in covered {
            frames[id] = nil
            belowRows.remove(id)
        }
        named = named.filter { !covered.contains($0.value) }
        bubbles = bubbles.filter { named[$0.key] != nil }
        covered = []
        onChange?()
    }

    func itemDisappeared(_ id: UUID, name: String? = nil) {
        if isCovered, frames[id] != nil {
            covered.insert(id)
            return
        }
        let wasThere = frames.removeValue(forKey: id) != nil
        belowRows.remove(id)
        if let name, named[name] == id { named[name] = nil }
        if wasThere { onChange?() }
    }

    /// A bubble came, or has another place in its row.
    func bubblePlaced(_ id: UUID, row: String, piece: String, inRow frame: CGRect) {
        if pass == nil, let old = bubbles[row]?[piece], old.inRow != frame { openPass() }
        bubbles[row, default: [:]][piece] = (id, frame)
        if let item = named[row] { follow(item) }
    }

    /// One that left with the whole feed (`isCovered`) is kept, as its row is.
    func bubbleDisappeared(_ id: UUID, row: String, piece: String) {
        guard !isCovered, bubbles[row]?[piece]?.id == id else { return }
        bubbles[row]?[piece] = nil
        if bubbles[row]?.isEmpty == true { bubbles[row] = nil }
    }

    /// How far the named item is from what is in view, in view heights: 0 in view, nil when it is not laid out.
    func screensAway(_ name: String) -> CGFloat? {
        guard viewHeight > 0, let offset, let frame = named[name].flatMap({ frames[$0] }) else { return nil }
        return distance(frame, from: offset) / viewHeight
    }

    /// The named row at the top of the view and how many points of it are above the view, less than 0 when the view's
    /// top is in the gap above the row; only names in `names` count:
    /// macOS 26 keeps hidden rows of the previous conversation that still report frames. When a footer item fills the
    /// view it is the `newest` row, all of it above (`wholeRow`), laid out or not. Any other view without a row is one
    /// the lazy stack has not filled yet: nil.
    func topmost(among names: Set<String>, newest: String) -> (name: String, hidden: CGFloat)? {
        guard viewHeight > 0, let offset else { return nil }
        let top = offset + viewHeight
        let rows = named.compactMap { name, id in names.contains(name) ? frames[id].map { (name: name, frame: $0) } : nil }
        let inView = rows.filter { $0.frame.minY < top && $0.frame.maxY > offset }
        if let row = inView.max(by: { $0.frame.minY < $1.frame.minY }) {
            return (row.name, max(-CGFloat(ChatReadingPlaceRecord.widestGap), row.frame.maxY - top))
        }
        guard names.contains(newest) else { return nil }
        let isUnderNewest = rows.contains { $0.name == newest && $0.frame.minY >= top }
        // Far from the reader the newest row is in the lazy stack, with no frame: then the footer itself tells.
        // The gap next to one of its items is footer too. Only that near: macOS 26 also keeps frames of items that went.
        let gap = CGFloat(ChatReadingPlaceRecord.widestGap)
        let isInFooter = belowRows.contains { id in
            frames[id].map { $0.minY - gap < top && $0.maxY + gap >= top } ?? false
        }
        return isUnderNewest || isInFooter ? (newest, Self.wholeRow) : nil
    }

    /// Above the view by more than any row is tall: the place is the row's end, whatever height it has by then.
    static let wholeRow: CGFloat = 1_000_000

    func itemMoved(_ id: UUID, to frame: CGRect) {
        if pass == nil { openPass() }
        frames[id] = frame
        layOutAgainSoon(for: frame)
        checkReturn()
        goToWanted(movedBy: id)
        follow(id)
        onChange?()
    }

    #if os(iOS)
    /// The answer to `frameAsks`: moves the feed only when the last frame told was a wrong one.
    func itemFrameAsked(_ id: UUID, is frame: CGRect) {
        if frames[id] != frame { itemMoved(id, to: frame) }
    }
    #endif

    private func placeNow(at offset: CGFloat) -> Place {
        let edge = offset + viewHeight
        let names = Dictionary(named.map { ($0.value, $0.key) }) { first, _ in first }
        let onScreen = frames.filter { $0.value.minY < edge && $0.value.maxY > offset }
            .map { Place.Item(id: $0.key, name: names[$0.key], frame: $0.value) }
            .sorted { ($0.name != nil ? 1 : 0, $0.frame.minY) > ($1.name != nil ? 1 : 0, $1.frame.minY) }
        return Place(offset: offset, onScreen: onScreen, bubble: onScreen.first.flatMap { bubble(in: $0, across: edge) })
    }

    /// The bubble across the top edge of the view: nothing of its reply above it is on screen, so no tap can start an
    /// animated change there. Otherwise the row is held. Accepted: with the steps partly on screen as the turn ends, the
    /// text under them moves up as they fold.
    private func bubble(in item: Place.Item, across edge: CGFloat) -> Place.Bubble? {
        guard let row = item.name else { return nil }
        let top = item.frame.maxY
        return bubbles[row]?.first { top - $0.value.inRow.minY > edge && top - $0.value.inRow.maxY < edge }
            .map { Place.Bubble(row: row, piece: $0.key, top: top - $0.value.inRow.minY) }
    }

    /// The item to hold: the first one still laid out, by the view it has now, and how far it went. For a bubble it is
    /// the bubble's row, and how far the bubble went.
    private func anchor(of place: Place) -> (id: UUID, moved: CGFloat)? {
        if let held = place.bubble, let now = bubbles[held.row]?[held.piece], let id = named[held.row], let frame = frames[id] {
            return (id, frame.maxY - now.inRow.minY - held.top)
        }
        for item in place.onScreen {
            let id = item.name.map { named[$0] } ?? item.id
            if let id, let frame = frames[id] { return (id, frame.maxY - item.frame.maxY) }
        }
        return nil
    }

    /// Moves the place with the item held, if that is `id` (nil: whichever it is). At the newest end it stays there.
    private func follow(_ id: UUID? = nil) {
        guard let before = pass?.before, before.offset > 1 || holdsAtEnd, let anchor = anchor(of: before) else { return }
        if let id, id != anchor.id { return }
        setTarget(max(0, before.offset + anchor.moved))
    }

    /// Rows are about to go into the lazy stack or come out of it. The stack moves the offset for them before any item
    /// reports a new frame, and often none does: the content is the same.
    func rowsWillChangePlaces() {
        if pass == nil { openPass() }
    }

    private func openPass() {
        guard !isJumping, let offset else { return }
        pass = Pass(before: placeNow(at: offset), target: offset)
        // The pass is over once the run loop comes round: the next event may be the reader's.
        DispatchQueue.main.async { [weak self] in self?.closePass() }
    }

    private func closePass() {
        // A jump dropped the pass: what waits for the feed to settle waits for the landing (`endWanted`).
        if pass == nil, wanted != nil { return }
        // The item held last may have gone since.
        follow()
        let moved = pass.map { $0.lands || $0.target != $0.before.offset || ($0.putRight && $0.target > 1) } ?? false
        if moved || pass?.putRight == true { note(.pass) }
        pass = nil
        if moved { showOffset() }
        rest()
        onChange?()
        let work = afterPass
        afterPass = nil
        work?()
    }

    /// SwiftUI does not see a move made inside its own layout: it would go on laying rows out for the old offset until
    /// the next scroll. A layout one point away and the move back, both before anything is drawn, show it the place.
    /// That layout may bring the next change with it: the place moves by it too.
    private func showOffset() {
        guard let offset else { return }
        let before = placeNow(at: offset)
        let (wasJumping, jump) = (isJumping, jumps)
        isJumping = true
        move(to: offset + 1)
        layOut()
        // A jump that layout brought goes where it goes.
        guard jumps == jump else { return }
        isJumping = wasJumping
        let target = offset > 1 ? max(0, offset + (anchor(of: before)?.moved ?? 0)) : offset
        shifted += target - offset
        move(to: target)
    }

    private func layOut() {
        #if os(macOS)
        scroll?.window?.contentView?.layoutSubtreeIfNeeded()
        #else
        scroll?.window?.layoutIfNeeded()
        #endif
    }

    private func layOutAgainSoon(for frame: CGRect) {
        guard frame.minY < -1, !isLayingOutAgain else { return }
        isLayingOutAgain = true
        DispatchQueue.main.async { [weak self] in self?.layOutAgainWhenStill() }
    }

    /// Not under the reader's finger or momentum, which would go on from where they were, and not without end.
    private func layOutAgainWhenStill() {
        let wait = isScrolledByReader ? 0.1 : relayouts.wait(at: clock())
        if wait > 0 {
            if !isScrolledByReader, startIsPassed { note(.held) }
            after(wait, forReader: isScrolledByReader) { [weak self] in self?.layOutAgainWhenStill() }
            return
        }
        layOutAgain()
        isLayingOutAgain = false
        rest()
    }

    /// What moves the feed now is the jump it was last asked for, not the reader. The Mac lands a jump in the turn it was
    /// asked in; on the iPhone, where that may take some layouts more, the reader's finger tells.
    var isJumpLanding: Bool {
        #if os(macOS)
        isJumping
        #else
        (isJumping || FeedClock.now < landsBy) && scroll?.isDragging != true
        #endif
    }

    /// The reader's own scrolling is under way: on the Mac a trackpad gesture or its momentum (`liveSince`), on the
    /// iPhone the finger or its momentum. The one answer to "is the reader scrolling" for the feed and its callers.
    var isScrolledByReader: Bool {
        #if os(macOS)
        liveSince.map { clock() - $0 < Self.liveLasts } ?? false
        #else
        scroll.map { $0.window != nil && ($0.isTracking || $0.isDragging || $0.isDecelerating) } ?? false
        #endif
    }

    #if os(macOS)
    /// Runs `work` once the reader's gesture is over: a move meanwhile would fight it. Only the last `work` of a
    /// gesture runs. On the iPhone a jump goes ahead, and the finger takes the feed back (`yieldToReader`).
    func whenReleased(_ work: @escaping () -> Void) {
        let isWaiting = afterRelease != nil
        afterRelease = work
        if !isWaiting { awaitRelease() }
    }

    private func awaitRelease() {
        after(0.05, forReader: true) { [weak self] in
            guard let self, let work = afterRelease else { return }
            guard !isScrolledByReader else { return awaitRelease() }
            afterRelease = nil
            work()
        }
    }
    #endif

    /// What waits for the gesture's end is dropped: the feed went out of sight, to another conversation or to a place.
    func dropRelease() {
        #if os(macOS)
        afterRelease = nil
        #endif
    }

    /// Another chat opens in the feed (a switch, a new chat's place or focus). On the Mac a gesture begun before it is
    /// over, as when the feed leaves its window: the opening does not give way to it, and what is left of its momentum
    /// does not move the new chat (`leftoverSince`). Only a gesture begun after it is this reader's.
    func newOpening() {
        #if os(macOS)
        if isScrolledByReader { leftoverSince = clock() }
        liveSince = nil
        #endif
        dropRelease()
    }

    private func note(_ move: BottomUpSelfMoves.Move) {
        #if os(macOS)
        // Rows that wrap anew while the window is dragged wider move the feed at every frame. A pane's divider does it
        // too and is reported: a width that changes by itself would look the same, and the line tells the width.
        if scroll?.inLiveResize == true { return }
        #endif
        guard let counts = selfMoves.made(move, at: clock()) else { return }
        report("\(counts) offset=\(Int(offset ?? 0)) width=\(Int(scroll?.bounds.width ?? 0)) "
            + "view=\(Int(viewHeight)) content=\(Int(contentHeight)) "
            + "items=\(frames.count) start=\(Int(frames.values.map(\.minY).min() ?? 0)) gesture=\(isScrolledByReader)")
    }

    /// The feed is on screen again: what came meanwhile may wait for `layOutAgain`. Also after a jump under the finger.
    func putStartRight() {
        landWhenSized()
        frames.values.min { $0.minY < $1.minY }.map(layOutAgainSoon)
        if !covered.isEmpty { DispatchQueue.main.async { [weak self] in self?.dropCovered() } }
    }

    /// Rows laid out before the content's start.
    private var startIsPassed: Bool { frames.values.contains { $0.minY < -1 } }

    /// The lazy stack guesses rows it has never drawn, and a reader who comes back over taller ones runs out of room:
    /// the stack puts them before the content's start, and the newest rows cannot be reached. Laid out from the newest
    /// end on, every row has its true place: so go there and walk back until a row that was on screen is laid out, all
    /// before anything is drawn. A feed that was to be at that end (`isScrolled`) stays there.
    private func layOutAgain() {
        // A pass still open would hold its own place on the way; a jump under way ends with this (`willJump`).
        if pass != nil { closePass() }
        guard !isJumping, let offset, scroll?.window != nil, viewHeight > 0,
              startIsPassed else { return }
        relayouts.made(at: clock())
        note(.relayout)
        let before = placeToFind(at: offset)
        let atEnd = offset <= 1 && !isScrolled && !holdsAtEnd
        let jump = jumps
        isJumping = true
        // From somewhere without the rows laid out now: the stack would go on from them.
        move(to: max(0, contentHeight - viewHeight))
        layOut()
        // Still laid out that far away: only a move tells its new frame from the old one.
        let stayed = anchor(of: before) != nil
        var target: CGFloat?
        for step in 0..<Self.walk where target == nil && jumps == jump {
            let next = CGFloat(step) * viewHeight
            guard next < contentHeight else { break }
            move(to: next)
            layOut()
            if atEnd { break }
            target = anchor(of: before).flatMap { !stayed || abs($0.moved) > 1 ? max(0, offset + $0.moved) : nil }
        }
        guard jumps == jump else { return }
        isJumping = false
        let end = target ?? (stayed && !atEnd ? offset : 0)
        shifted += end - offset
        move(to: end)
        showOffset()
    }

    /// The place to look for once the rows are built anew, when only an item with a name is sure to be known again: with
    /// a card without one on screen, the nearest named items stand in for it.
    private func placeToFind(at offset: CGFloat) -> Place {
        let place = placeNow(at: offset)
        guard place.onScreen.first?.name == nil else { return place }
        let nearest = named.compactMap { name, id in frames[id].map { Place.Item(id: id, name: name, frame: $0) } }
            .sorted { distance($0.frame, from: offset) < distance($1.frame, from: offset) }
        return Place(offset: offset, onScreen: place.onScreen + nearest)
    }

    private func distance(_ frame: CGRect, from offset: CGFloat) -> CGFloat {
        max(0, offset - frame.maxY, frame.minY - offset - viewHeight)
    }

    /// Runs `work` now, or after the layout pass under way: in the middle of one the offset may be a passing value.
    /// Only the last `work` of a pass runs.
    func whenSettled(_ work: @escaping () -> Void) {
        if pass == nil, afterPass == nil, wanted == nil { work() } else { afterPass = work }
    }

    /// Puts the top of the view `hidden` points below the row's top, or at its end when the row is shorter, before the
    /// next frame is drawn. A row that is not laid out is brought in by the caller's `scrollTo` in the same update, or
    /// looked for from the newest end; false then. On the iPhone a feed already on screen looks for it itself, near
    /// where `rows` (oldest first) put it, at the landing's first turn, and true says there is nothing to bring: iOS 26
    /// lays out every row on the way of a `scrollTo`. Only when that search and the walk from the newest end both miss
    /// is the row brought by `bring`, the caller's `scrollTo`. `onLanding` is told how it ended, unless another jump to a row
    /// takes its place or the feed leaves (`stopLanding`). A view with no height yet lands as soon as it has one.
    /// Under the reader's gesture on the Mac nothing moves: the landing yields at its first turn (`land`), also when the
    /// gesture ends before it, and true says there is nothing for the caller to bring.
    @discardableResult
    func show(
        _ name: String,
        hidden: CGFloat,
        among rows: [String] = [],
        bring: ((String) -> Void)? = nil,
        onLanding: ((Landing) -> Void)? = nil
    ) -> Bool {
        self.onLanding = nil
        willJump(toEnd: false)
        wanted = (name, hidden, rows, bring)
        self.onLanding = onLanding
        #if os(macOS)
        if readerHoldsFeed {
            // The caller brings nothing: the landing yields even if the gesture is over by then.
            yieldsAtLanding = true
            return true
        }
        #endif
        goToWanted()
        #if !os(macOS)
        if wantedOffset == nil, canLand, rows.contains(name) { return true }
        #endif
        #if DEBUG
        if wantedOffset == nil { finds.scrolledTo += 1 }
        #endif
        return wantedOffset != nil
    }

    /// The caller scrolls to the named row by itself: `onLanding` is told once the row is on screen. A row that the
    /// scroll did not bring there is shown as a place.
    func willJump(to name: String, onLanding: @escaping (Landing) -> Void) {
        self.onLanding = nil
        willJump(toEnd: false)
        self.onLanding = onLanding
        let check = DispatchWorkItem { [weak self, jumps] in
            guard let self, self.jumps == jumps else { return }
            // The scroll may be waiting for the next layout, which may cover the feed: the check is under way until then.
            if !isOnScreen(name) { layOut() }
            guard self.jumps == jumps else { return }
            rowCheck = nil
            if isOnScreen(name) { return endLanding(.landed) }
            // UIKit may tell of the finger before it has moved the feed; on the Mac the gesture may not have moved it yet.
            if readerHoldsFeed { return yieldToReadersHold() }
            show(name, hidden: 0, onLanding: onLanding)
        }
        rowCheck = check
        // `after` counts the check as due until it runs or is dropped.
        after(Self.landsAgain(landing)) { if !check.isCancelled { check.perform() } }
    }

    /// Some of the row is in the view; one that only touches its edge is not.
    private func isOnScreen(_ name: String) -> Bool {
        guard viewHeight > 0, let offset, let frame = named[name].flatMap({ frames[$0] }) else { return false }
        return frame.maxY > offset && frame.minY < offset + viewHeight
    }

    /// A jump to a row is under way: to a place, or the caller's own scroll to it.
    private var isGoingToRow: Bool { wanted != nil || rowCheck != nil }

    /// Nobody waits for the landing any more, and the feed stays where it is.
    func stopLanding() {
        onLanding = nil
        guard isGoingToRow else { return }
        dropRowCheck()
        (wanted, afterPass, waitsForSize) = (nil, nil, false)
        #if os(macOS)
        yieldsAtLanding = false
        #endif
        jumps += 1
        isJumping = false
    }

    private func dropRowCheck() {
        rowCheck?.cancel()
        rowCheck = nil
    }

    private func endLanding(_ landing: Landing) {
        let told = onLanding
        onLanding = nil
        told?(landing)
    }

    private var canLand: Bool { scroll?.window != nil && viewHeight > 0 }

    private func landWhenSized() {
        guard waitsForSize, canLand else { return }
        waitsForSize = false
        // Not in the middle of a layout.
        DispatchQueue.main.async { [weak self, jumps] in self?.land(jumps) }
    }

    /// Runs `work` in `seconds` on the main queue, counted in `hasWorkDue` until then. A wait `forReader` is due only
    /// once the reader's gesture is over.
    private func after(
        _ seconds: TimeInterval,
        forReader: Bool = false,
        isAnimation: Bool = false,
        _ work: @escaping () -> Void
    ) {
        if forReader { readerWaits += 1 } else { due += 1 }
        FeedClock.after(seconds, isAnimation: isAnimation) { [weak self] in
            if forReader { self?.readerWaits -= 1 } else { self?.due -= 1 }
            work()
        }
    }

    /// The feed will move or change by itself on time alone: a jump is landing, or a check, a relayout, a rest or what
    /// waited for a gesture now over is scheduled. Read only by tests, which take no step until it is false.
    var hasWorkDue: Bool {
        due > 0 || FeedClock.now < landsBy || (readerWaits > 0 && !isScrolledByReader)
    }

    /// SwiftUI lands its own jump to a row once more: the Mac in the next turn, the iPhone maybe some layouts later.
    private static func landsAgain(_ landing: TimeInterval) -> TimeInterval {
        #if os(macOS)
        0
        #else
        landing
        #endif
    }

    private func land(_ jump: Int) {
        guard jumps == jump else { return }
        #if os(macOS)
        // The reader's gesture has the feed: the landing would fight it, so it yields, here and at every later pass. On
        // the iPhone the finger's first move does (`offsetChanged`).
        if readerHoldsFeed || yieldsAtLanding { return yieldToReadersHold() }
        #endif
        #if DEBUG
        let brought = Self.firstTurnNotReady ? false : landOnWanted()
        #else
        let brought = landOnWanted()
        #endif
        #if os(iOS)
        frameAsks.count += 1
        #endif
        after(Self.landsAgain(landing)) { [weak self] in self?.landAgain(jump, settlesBring: true, afterBring: brought) }
    }

    /// The landing's later turn: lands once more and tells how it ended. The caller's `scrollTo` issued only at this
    /// turn (the feed was not ready at the first) gets one more turn of its own to settle before that.
    /// `afterBring`: the turn before this one issued it.
    private func landAgain(_ jump: Int, settlesBring: Bool, afterBring: Bool) {
        guard jumps == jump else { return }
        #if os(macOS)
        if readerHoldsFeed { return yieldToReadersHold() }
        #endif
        if afterBring {
            // A main thread slower than the wait gets here before SwiftUI laid out what the `scrollTo` brought.
            layOut()
            guard jumps == jump else { return }
        }
        let brought = landOnWanted()
        guard jumps == jump else { return }
        if brought, settlesBring {
            return after(Self.landsAgain(landing)) { [weak self] in
                self?.landAgain(jump, settlesBring: false, afterBring: true)
            }
        }
        guard canLand else { return waitsForSize = true }
        let hasLanded = wantedOffset != nil
        endJump()
        if jumps == jump { endLanding(hasLanded ? .landed : .failed) }
    }

    /// The offset of the wanted place; nil while its row is not laid out.
    private var wantedOffset: CGFloat? {
        guard let wanted, scroll != nil, viewHeight > 0, let frame = named[wanted.name].flatMap({ frames[$0] }) else { return nil }
        // A point of the row stays in view: the lazy stack drops one that is all above it.
        let offset = frame.maxY - min(wanted.hidden, frame.height - 1) - viewHeight
        return max(0, min(offset, contentHeight - viewHeight))
    }

    private func goToWanted(movedBy id: UUID? = nil) {
        guard isJumping, let wanted, id == nil || named[wanted.name] == id, let target = wantedOffset else { return }
        #if os(macOS)
        // A layout under the gesture, or after `show` gave way to one: `land` yields at its next pass.
        if readerHoldsFeed || yieldsAtLanding { return }
        #endif
        move(to: target)
    }

    /// Ends a jump to a place: in the layouts that brought the row its frame may have been a guess, and SwiftUI did not
    /// see the moves made inside them. True: the caller's `scrollTo` was issued, and the row comes in a later layout.
    @discardableResult
    private func landOnWanted() -> Bool {
        guard wanted != nil, canLand else { return false }
        let jump = jumps
        let wasMissing = wantedOffset == nil
        #if !os(macOS)
        seekWanted()
        #endif
        #if DEBUG
        if wasMissing, wantedOffset != nil { finds.seek += 1 }
        let walks = !Self.seekAndWalkMiss
        #else
        let walks = true
        #endif
        let seekFound = wantedOffset != nil
        for step in 0..<Self.walk where walks && wantedOffset == nil && jumps == jump {
            let next = CGFloat(step) * viewHeight
            guard next < contentHeight else { break }
            move(to: next)
            layOut()
        }
        #if DEBUG
        if wasMissing, !seekFound, wantedOffset != nil { finds.walk += 1 }
        #endif
        #if !os(macOS)
        // The row is loaded but neither found it: the caller's `scrollTo` brings it, once, and a later turn of the
        // landing puts it in place.
        if wantedOffset == nil, jumps == jump, let wanted, wanted.rows.contains(wanted.name), let bring = wanted.bring {
            self.wanted?.bring = nil
            #if DEBUG
            finds.brought += 1
            #endif
            bring(wanted.name)
            return true
        }
        #endif
        // The rows around it get their true heights there, which may move it: a few rounds at most.
        for _ in 0..<5 {
            guard jumps == jump, let target = wantedOffset else { return false }
            move(to: target + 1)
            layOut()
            guard jumps == jump, let now = wantedOffset else { return false }
            move(to: now)
            layOut()
            if abs(now - target) < 0.5, wantedOffset == offset { return false }
        }
        return false
    }

    #if !os(macOS)
    /// Looks for the wanted row that is not laid out near where its place among the rows puts it, then a view height at
    /// a time toward it, by the rows that come on screen; what it cannot find is looked for from the newest end.
    private func seekWanted() {
        guard wantedOffset == nil, let wanted, let index = wanted.rows.firstIndex(of: wanted.name) else { return }
        #if DEBUG
        if Self.seekAndWalkMiss { return }
        #endif
        let jump = jumps
        let order = Dictionary(wanted.rows.enumerated().map { ($1, $0) }) { first, _ in first }
        // The newest end is at 0: the rows after it are below it.
        let below = CGFloat(wanted.rows.count - 1 - index) / CGFloat(wanted.rows.count)
        var next = min(max(0, contentHeight - viewHeight), max(0, contentHeight * below - viewHeight / 2))
        var lastDirection: CGFloat = 0
        var reversals = 0
        for _ in 0..<Self.walk where jumps == jump {
            move(to: next)
            layOut()
            guard jumps == jump, wantedOffset == nil, let offset else { return }
            let seen = placeNow(at: offset).onScreen.compactMap { $0.name.flatMap { order[$0] } }
            let direction: CGFloat
            if seen.isEmpty {
                // Only rows without a name: the loading row at the oldest end, or cards under the rows at the newest.
                direction = offset + viewHeight / 2 > contentHeight / 2 ? -1 : 1
            } else if seen.allSatisfy({ $0 > index }) {
                // Only rows newer than it: it is further from the newest end.
                direction = 1
            } else if seen.allSatisfy({ $0 < index }) {
                direction = -1
            } else {
                return
            }
            // Turned back: the heights moved under the steps and it went past the row. Half the step corrects that, twice
            // at most; after that it would go to and fro, and the walk, or the caller's `scrollTo`, finds it.
            if lastDirection != 0, direction != lastDirection {
                reversals += 1
                if reversals > 2 { return }
            }
            lastDirection = direction
            let step = direction * viewHeight / CGFloat(1 << reversals)
            // The laid out rows may have changed the content's height.
            next = min(max(0, contentHeight - viewHeight), max(0, offset + step))
            if abs(next - offset) < 0.5 { return }
        }
    }
    #endif

    /// The jump to a place is over: from here on the row is held like any other, and what was put off meanwhile is done.
    private func endWanted() {
        guard wanted != nil else { return }
        wanted = nil
        let work = afterPass
        afterPass = nil
        work?()
    }

    private func setTarget(_ target: CGFloat) {
        guard let pass else { return }
        shifted += target - pass.target
        self.pass?.target = target
        move(to: target)
    }

    /// The caller is about to scroll somewhere on purpose: for this turn of the run loop, or as long as the scroll's
    /// animation lasts, the offset is its own. `toEnd`: to the newest end, where it then stays.
    /// `ifStalled`: nothing moved the offset at any moment of that time, as without a display to run it, so the jump to the end is
    /// still to be made.
    func willJump(toEnd: Bool, lasting seconds: TimeInterval = 0, ifStalled: (() -> Void)? = nil) {
        jumpStart = offset
        jumpMoved = false
        pass = nil
        if wanted != nil { (wanted, afterPass) = (nil, nil) }
        waitsForSize = false
        dropRowCheck()
        #if os(macOS)
        yieldsAtLanding = false
        #endif
        isJumping = true
        isScrolled = !toEnd
        isLanding = toEnd
        landsBy = FeedClock.now.addingTimeInterval(seconds + landing)
        jumps += 1
        note(.jump)
        after(seconds, isAnimation: seconds > 0) { [weak self, jumps] in
            guard let self, self.jumps == jumps else { return }
            if wanted != nil { land(jumps) } else { endJump(ifStalled: ifStalled) }
        }
        endLanding(.interrupted)
    }

    private func endJump(ifStalled: (() -> Void)? = nil) {
        isJumping = false
        endWanted()
        yieldToReader()
        // A busy main thread may have come here late.
        if landsBy > .distantPast { landsBy = max(landsBy, FeedClock.now.addingTimeInterval(landing)) }
        landAtEnd()
        if isLanding, !jumpMoved, let offset, offset > 1 { ifStalled?() }
        // Under the reader's scrolling, or with the relayouts of a row spent, only what still needs it waits for later.
        if isScrolledByReader || relayouts.wait(at: clock()) > 0 { putStartRight() } else { layOutAgain() }
        rest()
        // The steps of a jump do not count as scrolling, and it may have ended with no layout change.
        onChange?()
    }

    /// A move inside a pass is the lazy stack's: the reader's scrolling comes in a later turn, and a jump is announced.
    private func offsetChanged() {
        // On the iPhone another height of the view comes here too, with the offset as it was.
        let previous = lastOffset
        let isStep = offset != previous
        defer {
            lastOffset = offset
            checkReturn()
        }
        noteTurn(from: previous)
        if isJumping, offset != jumpStart { jumpMoved = true }
        // The reader's finger, or on the Mac a step of their gesture (not a move of the place's own under it, nor a step
        // nothing claimed yet), ends a jump to a place or to a row.
        #if os(macOS)
        let isLeftoverStep = isStep && !isMoving && isLeftover
        let isUnclaimed = isLeftoverStep || isStep && !isMoving && isCallersScroll
        if !isMoving { noteUnclaimed(isUnclaimed ? previous : nil, isLeftover: isLeftoverStep) }
        if isGoingToRow, !isMoving, !isUnclaimed, readerHoldsFeed { yieldToReadersHold() }
        #else
        let isUnclaimed = false
        let isLeftoverStep = false
        if isGoingToRow, readerHoldsFeed { yieldToReadersHold() }
        // A finger that came down after the pass opened and drags the feed: its step is the reader's, not iOS's move to
        // put back. A finger that only rests on it keeps the pass, which holds the text under it.
        if pass?.comesBack == true, isStep, scroll?.isDragging == true { pass = nil }
        #endif
        landWhenSized()
        // SwiftUI lands the caller's `scrollTo` at the row's top, and once more after the place was reached.
        if !isMoving { goToWanted() }
        yieldToReader()
        landAtEnd()
        // A leftover step is put back by its notice, so it changed nothing: one that stays is reported in the next turn.
        // Until then a notice with no step reports nothing either: the offset is the leftover's, not the reader's, and a
        // report at an end the reader never reached would read the newest reply (fix round 3 H2).
        if pass == nil, !isMoving, !isJumping, !isLeftoverStep, !isLeftoverPending {
            scrolled(isStep: isStep && !isUnclaimed)
        }
        guard !isMoving, let pass, let offset, abs(offset - pass.target) > 0.5 else { return }
        self.pass?.putRight = true
        move(to: pass.target)
    }

    private func noteTurn(from lastOffset: CGFloat?) {
        guard !isMoving, let offset, let lastOffset, selfMoves.turns(from: lastOffset, to: offset) else { return }
        note(.turn)
    }

    /// The reader has the feed in hand: the iPhone's finger on it (not its momentum: that is left from before a jump),
    /// the Mac's gesture or its momentum, which go on moving the feed under any jump.
    private var readerHoldsFeed: Bool {
        #if os(macOS)
        isScrolledByReader
        #else
        scroll?.isDragging == true
        #endif
    }

    #if os(macOS)
    /// The caller scrolls to a row by itself (`willJump(to:)`), until the row's check is done, the layout it forces
    /// included: SwiftUI's steps are not the reader's. A step of the reader's in that time is claimed by its live scroll
    /// notice (`liveScrolled`).
    private var isCallersScroll: Bool { rowCheck != nil }

    /// A step's claim is only good in the turn of the step: a notice comes right after the step it is for. A leftover
    /// step nothing put back (no notice came, as for a key's scroll) is reported then, as a change: its own report was
    /// held so that a step put back cancels no timer of the place's.
    private func noteUnclaimed(_ from: CGFloat?, isLeftover: Bool) {
        // Only a step overwrites a step: a notice with none (another size, a layout) leaves a pending step, the
        // momentum's leftover included, untouched for its own live-scroll notice to claim or put back (#3466).
        guard from != nil else { return }
        if unclaimedFrom != nil, unclaimedIsLeftover { isLeftoverKept = true }
        unclaimedFrom = from
        unclaimedIsLeftover = isLeftover
        unclaimedSteps += 1
        DispatchQueue.main.async { [weak self, unclaimedSteps] in
            guard let self, self.unclaimedSteps == unclaimedSteps else { return }
            let isKept = unclaimedFrom != nil && unclaimedIsLeftover || isLeftoverKept
            unclaimedFrom = nil
            isLeftoverKept = false
            // A step held while a pass or a jump runs needs no report: the pass puts it back at once, and the jump reports
            // a change when it ends.
            if isKept, pass == nil, !isMoving, !isJumping { scrolled(isStep: false) }
        }
    }
    #endif

    /// The reader took the feed over from a jump to a place or to a row: it ends where they hold it.
    private func yieldToReadersHold() {
        dropRowCheck()
        #if os(macOS)
        yieldsAtLanding = false
        #endif
        jumps += 1
        endJump()
        endLanding(.yielded)
    }

    /// On the iPhone SwiftUI, with rows never drawn on the way, may leave a jump to the newest end short of it, where the
    /// newest row is not even laid out. The Mac does not, and cannot tell its reader's scrolling from that.
    private func landAtEnd() {
        #if !os(macOS)
        guard isLanding, !isJumping, !isMoving, FeedClock.now < landsBy, let offset, offset > 1 else { return }
        if pass == nil { DispatchQueue.main.async { [weak self] in self?.closePass() } }
        pass = Pass(before: placeNow(at: 0), target: 0, lands: true)
        move(to: 0)
        #endif
    }

    /// The reader's finger ends a jump to the newest end, and the pass that takes the feed there. Not one that only
    /// rests on the feed, nor momentum: it is left from before the jump, or from a drag that ended it already.
    private func yieldToReader() {
        #if !os(macOS)
        guard isLanding, !isMoving, isJumping || FeedClock.now < landsBy, scroll?.isDragging == true else { return }
        isLanding = false
        landsBy = .distantPast
        if pass?.lands == true { pass = nil }
        if let offset, offset > 1 { isScrolled = true }
        #endif
    }

    private func scrolled(isStep: Bool) {
        if let offset, offset > 1, FeedClock.now > landsBy { isScrolled = true }
        rest()
        if isStep, let onReaderScroll, !isJumpLanding { onReaderScroll() } else { onChange?() }
    }

    /// At the newest end, however the feed got there, it is soon at rest. Not at once: rows laid out for this place may
    /// still come before the start, and the text is held then. What is under way at that time calls this when done.
    private func rest() {
        guard isScrolled, let offset, offset <= 1 else { return }
        after(max(0.1, landsBy.timeIntervalSince(FeedClock.now))) { [weak self, jumps] in
            // A jump since then rests on its own.
            guard let self, self.jumps == jumps, let offset = self.offset, offset <= 1, !isLayingOutAgain, !isJumping else { return }
            isScrolled = false
        }
    }

    private func move(to offset: CGFloat) {
        guard let scroll, self.offset != offset else { return }
        isMoving = true
        defer { isMoving = false }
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
struct BottomUpScrollFinder: NSViewRepresentable {
    let place: BottomUpPlace

    final class Probe: NSView {
        var place: BottomUpPlace?
        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            place?.scroll = enclosingScrollView
            if window != nil { place?.putStartRight() } else { place?.leftWindow() }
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
struct BottomUpScrollFinder: UIViewRepresentable {
    let place: BottomUpPlace

    final class Probe: UIView {
        var place: BottomUpPlace?
        override func didMoveToWindow() {
            super.didMoveToWindow()
            find()
            if window != nil { place?.cameBack() }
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

#if os(iOS)
/// The place asks its items for their frames once more. The layouts of a landing move a row to a guess and back inside
/// one update, and SwiftUI then leaves out the last `onChange` of the frame: the place would land on the guess.
@Observable
@MainActor
final class BottomUpFrameAsks {
    fileprivate(set) var count = 0
}
#endif

private struct BottomUpItem: ViewModifier {
    @Environment(\.bottomUpPlace) private var place
    /// Not an object's address: a later item could get the same one while the place still looks for this.
    @State private var id = UUID()
    let name: String?
    let isBelowRows: Bool

    func body(content: Content) -> some View {
        let id = id
        content
            #if os(iOS)
            .coordinateSpace(name: BottomUpPlace.rowSpace)
            #endif
            .scaleEffect(y: -1)
            .background(GeometryReader { geo in
                let frame = geo.frame(in: .named(BottomUpPlace.contentSpace))
                Color.clear
                    .onAppear { place?.itemAppeared(id, frame: frame, name: name, isBelowRows: isBelowRows) }
                    .onDisappear { place?.itemDisappeared(id, name: name) }
                    .onChange(of: frame) { _, frame in place?.itemMoved(id, to: frame) }
                    #if os(iOS)
                    .onChange(of: place?.frameAsks.count) { place?.itemFrameAsked(id, is: frame) }
                    #endif
                    .onChange(of: name) { old, new in place?.itemRenamed(id, from: old, to: new) }
            })
    }
}

#if os(iOS)
private struct BottomUpBubble: ViewModifier {
    @Environment(\.bottomUpPlace) private var place
    @State private var id = UUID()
    let row: String
    let piece: String

    func body(content: Content) -> some View {
        let id = id
        content
            .background(GeometryReader { geo in
                let frame = geo.frame(in: .named(BottomUpPlace.rowSpace))
                Color.clear
                    .onAppear { place?.bubblePlaced(id, row: row, piece: piece, inRow: frame) }
                    .onDisappear { place?.bubbleDisappeared(id, row: row, piece: piece) }
                    .onChange(of: frame) { _, frame in place?.bubblePlaced(id, row: row, piece: piece, inRow: frame) }
            })
    }
}
#endif

/// The views of `content` as items of their own, last one first: a footer of several views in a newest-first stack.
struct BottomUpItems<Content: View, Item: View>: View {
    let content: Content
    /// Draws one view; the flag is true for the first one of `content`.
    @ViewBuilder let item: (AnyView, Bool) -> Item

    private struct Root: _VariadicView_MultiViewRoot {
        let item: (AnyView, Bool) -> Item
        func body(children: _VariadicView.Children) -> some View {
            let first = children.first?.id
            ForEach(children.reversed()) { item(AnyView($0), $0.id == first) }
        }
    }

    var body: some View {
        _VariadicView.Tree(Root(item: item)) { content }
    }
}

extension View {
    /// Turns an item of a `BottomUpScroll` the right way up; `flipped` off leaves it alone. A message has a `name`: the
    /// feed holds the place of one on screen rather than that of a button or a card (`BottomUpPlace`).
    public func bottomUpItem(_ flipped: Bool = true, name: String? = nil) -> some View {
        bottomUpItem(flipped, name: name, isBelowRows: false)
    }

    /// `isBelowRows`: it stands between the newest end and the rows (a footer, a card, a line on its way), so a reader
    /// whose view it fills has read the newest row.
    @ViewBuilder
    public func bottomUpItem(_ flipped: Bool = true, name: String? = nil, isBelowRows: Bool) -> some View {
        if flipped { modifier(BottomUpItem(name: name, isBelowRows: isBelowRows)) } else { self }
    }

    /// A bubble inside the row named `row`: the feed holds it while it is across the view's top edge (`BottomUpPlace`).
    /// Only on the iPhone; the Mac holds rows alone.
    func bottomUpBubble(row: String, piece: String) -> some View {
        #if os(iOS)
        modifier(BottomUpBubble(row: row, piece: piece))
        #else
        self
        #endif
    }
}
