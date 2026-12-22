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
                // One column over the whole feed: a band alone in the safe area is not moved out of it on iOS 26.
                VStack(spacing: 0) {
                    Rectangle().fill(.background).frame(height: insets.top)
                    Spacer(minLength: 0)
                    Rectangle().fill(.background).frame(height: insets.bottom)
                }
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
    /// The content's own space: an item's frame there changes with the layout, not with scrolling.
    static let contentSpace = "bottom-up-content"

    /// The offset and the items on screen before a layout, the best one to hold first: the topmost with a name (a
    /// message), then the topmost of the others (a button, a card).
    private struct Place {
        struct Item {
            let id: UUID
            let name: String?
            let frame: CGRect
        }

        let offset: CGFloat
        let onScreen: [Item]
    }

    /// One layout pass: the place before it, and the offset that holds it.
    private struct Pass {
        let before: Place
        var target: CGFloat
        /// The lazy stack moved the offset, and it was put right.
        var putRight = false
        /// A jump to the newest end landed short of it.
        var lands = false
    }

    /// How far layout changes below the reader have moved the offset in all; the reader's scrolling is not in it.
    private(set) var shifted: CGFloat = 0
    private var frames: [UUID: CGRect] = [:]
    /// The items that have a name, by it.
    private var named: [String: UUID] = [:]
    private var pass: Pass?
    private var isMoving = false
    private var isJumping = false
    private var jumps = 0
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
    #endif
    private var relayouts = BottomUpRelayoutLimit()
    private var selfMoves = BottomUpSelfMoves()
    private var lastOffset: CGFloat?
    /// Seconds that only go up, and where a report of a feed that keeps moving goes. Tests set both.
    var clock: () -> TimeInterval = { ProcessInfo.processInfo.systemUptime }
    var report: (String) -> Void = BottomUpMovesLog.write

    /// What a view may watch: it changes when the awaited item comes into view, not with every scroll.
    @Observable
    final class Returns {
        fileprivate(set) var count = 0
    }

    let returns = Returns()
    private var awaited: String?

    /// Counts a return once the named item is in view; nil waits for none.
    func awaitReturn(to name: String?) {
        awaited = name
    }

    /// The offset is a guess: the awaited item has not come into view, and the items on screen are rows of the lazy
    /// stack. With only items that have no name on screen (a footer taller than the view) it is exact: they stand
    /// between the newest end and the rows.
    var endIsGuessed: Bool {
        guard awaited != nil else { return false }
        guard let offset else { return true }
        let onScreen = placeNow(at: offset).onScreen
        return onScreen.isEmpty || onScreen.contains { $0.name != nil }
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
    private var observer: NSObjectProtocol?
    private var liveObservers: [NSObjectProtocol] = []
    /// When the scroll under way (a trackpad gesture, its momentum, steps of a mouse wheel) last moved the feed; nil
    /// with none.
    private var liveSince: TimeInterval?
    /// A gesture silent for so long is taken for over, should its end never be told.
    static let liveLasts: TimeInterval = 5
    var offset: CGFloat? { scroll?.contentView.bounds.origin.y }
    private var viewHeight: CGFloat { scroll?.contentView.bounds.height ?? 0 }
    private var contentHeight: CGFloat { scroll?.documentView?.frame.height ?? 0 }

    private func observe() {
        observer.map(NotificationCenter.default.removeObserver)
        observer = nil
        observeGestures()
        guard let clip = scroll?.contentView else { return }
        clip.postsBoundsChangedNotifications = true
        observer = NotificationCenter.default.addObserver(
            forName: NSView.boundsDidChangeNotification, object: clip, queue: nil
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.offsetChanged() }
        }
    }

    private func observeGestures() {
        let center = NotificationCenter.default
        liveObservers.forEach(center.removeObserver)
        liveObservers = []
        liveSince = nil
        guard let scroll else { return }
        func on(_ name: Notification.Name, _ work: @escaping @MainActor (BottomUpPlace) -> Void) {
            liveObservers.append(center.addObserver(forName: name, object: scroll, queue: nil) { [weak self] _ in
                MainActor.assumeIsolated { self.map(work) }
            })
        }
        on(NSScrollView.willStartLiveScrollNotification) { $0.liveSince = $0.clock() }
        // Alone it starts nothing, nor brings back a gesture taken for over: no end might follow.
        on(NSScrollView.didLiveScrollNotification) { if $0.isScrolledByReader { $0.liveSince = $0.clock() } }
        on(NSScrollView.didEndLiveScrollNotification) { $0.liveSince = nil }
    }

    /// The feed left its window: a gesture there is over, whether or not its end is told.
    func leftWindow() { liveSince = nil }

    deinit { ([observer].compactMap { $0 } + liveObservers).forEach(NotificationCenter.default.removeObserver) }
    #else
    weak var scroll: UIScrollView? {
        didSet { if scroll !== oldValue { observe() } }
    }
    private var observer: NSKeyValueObservation?
    var offset: CGFloat? { scroll?.contentOffset.y }
    private var viewHeight: CGFloat { scroll?.bounds.height ?? 0 }
    private var contentHeight: CGFloat { scroll?.contentSize.height ?? 0 }

    private func observe() {
        observer = scroll?.observe(\.contentOffset) { [weak self] _, _ in
            MainActor.assumeIsolated { self?.offsetChanged() }
        }
    }
    #endif

    func itemAppeared(_ id: UUID, frame: CGRect, name: String? = nil) {
        if frames[id] == nil { frames[id] = frame }
        if let name { named[name] = id }
        layOutAgainSoon(for: frame)
        checkReturn()
        // The lazy stack may build the rows on screen anew in the middle of a pass.
        follow(id)
    }

    func itemDisappeared(_ id: UUID, name: String? = nil) {
        frames[id] = nil
        if let name, named[name] == id { named[name] = nil }
    }

    /// How far the named item is from what is in view, in view heights: 0 in view, nil when it is not laid out.
    func screensAway(_ name: String) -> CGFloat? {
        guard viewHeight > 0, let offset, let frame = named[name].flatMap({ frames[$0] }) else { return nil }
        return distance(frame, from: offset) / viewHeight
    }

    func itemMoved(_ id: UUID, to frame: CGRect) {
        if pass == nil { openPass() }
        frames[id] = frame
        layOutAgainSoon(for: frame)
        checkReturn()
        follow(id)
    }

    private func placeNow(at offset: CGFloat) -> Place {
        let edge = offset + viewHeight
        let names = Dictionary(named.map { ($0.value, $0.key) }) { first, _ in first }
        let onScreen = frames.filter { $0.value.minY < edge && $0.value.maxY > offset }
            .map { Place.Item(id: $0.key, name: names[$0.key], frame: $0.value) }
            .sorted { ($0.name != nil ? 1 : 0, $0.frame.minY) > ($1.name != nil ? 1 : 0, $1.frame.minY) }
        return Place(offset: offset, onScreen: onScreen)
    }

    /// The item to hold: the first one still laid out, by the view it has now, and how far it went.
    private func anchor(of place: Place) -> (id: UUID, moved: CGFloat)? {
        for item in place.onScreen {
            let id = item.name.map { named[$0] } ?? item.id
            if let id, let frame = frames[id] { return (id, frame.maxY - item.frame.maxY) }
        }
        return nil
    }

    /// Moves the place with the item held, if that is `id` (nil: whichever it is). At the newest end it stays there.
    private func follow(_ id: UUID? = nil) {
        guard let before = pass?.before, before.offset > 1, let anchor = anchor(of: before) else { return }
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
        // The item held last may have gone since.
        follow()
        let moved = pass.map { $0.lands || $0.target != $0.before.offset || ($0.putRight && $0.target > 1) } ?? false
        if moved || pass?.putRight == true { note(.pass) }
        pass = nil
        if moved { showOffset() }
        rest()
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
            DispatchQueue.main.asyncAfter(deadline: .now() + wait) { [weak self] in self?.layOutAgainWhenStill() }
            return
        }
        layOutAgain()
        isLayingOutAgain = false
        rest()
    }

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
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.05) { [weak self] in
            guard let self, let work = afterRelease else { return }
            guard !isScrolledByReader else { return awaitRelease() }
            afterRelease = nil
            work()
        }
    }
    #endif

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
        frames.values.min { $0.minY < $1.minY }.map(layOutAgainSoon)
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
        let atEnd = offset <= 1 && !isScrolled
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
        if pass == nil, afterPass == nil { work() } else { afterPass = work }
    }

    private func setTarget(_ target: CGFloat) {
        guard let pass else { return }
        shifted += target - pass.target
        self.pass?.target = target
        move(to: target)
    }

    /// The caller is about to scroll somewhere on purpose: for this turn of the run loop, or as long as the scroll's
    /// animation lasts, the offset is its own. `toEnd`: to the newest end, where it then stays.
    func willJump(toEnd: Bool, lasting seconds: TimeInterval = 0) {
        pass = nil
        isJumping = true
        isScrolled = !toEnd
        isLanding = toEnd
        landsBy = Date().addingTimeInterval(seconds + landing)
        jumps += 1
        note(.jump)
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds) { [weak self, jumps] in
            guard let self, self.jumps == jumps else { return }
            isJumping = false
            yieldToReader()
            // A busy main thread may have come here late.
            if landsBy > .distantPast { landsBy = max(landsBy, Date().addingTimeInterval(landing)) }
            landAtEnd()
            if isScrolledByReader || relayouts.wait(at: clock()) > 0 { putStartRight() } else { layOutAgain() }
            rest()
        }
    }

    /// A move inside a pass is the lazy stack's: the reader's scrolling comes in a later turn, and a jump is announced.
    private func offsetChanged() {
        defer { checkReturn() }
        noteTurn()
        yieldToReader()
        landAtEnd()
        if pass == nil, !isMoving, !isJumping { scrolled() }
        guard !isMoving, let pass, let offset, abs(offset - pass.target) > 0.5 else { return }
        self.pass?.putRight = true
        move(to: pass.target)
    }

    private func noteTurn() {
        defer { lastOffset = offset }
        guard !isMoving, let offset, let lastOffset, selfMoves.turns(from: lastOffset, to: offset) else { return }
        note(.turn)
    }

    /// On the iPhone SwiftUI, with rows never drawn on the way, may leave a jump to the newest end short of it, where the
    /// newest row is not even laid out. The Mac does not, and cannot tell its reader's scrolling from that.
    private func landAtEnd() {
        #if !os(macOS)
        guard isLanding, !isJumping, !isMoving, Date() < landsBy, let offset, offset > 1 else { return }
        if pass == nil { DispatchQueue.main.async { [weak self] in self?.closePass() } }
        pass = Pass(before: placeNow(at: 0), target: 0, lands: true)
        move(to: 0)
        #endif
    }

    /// The reader's finger ends a jump to the newest end, and the pass that takes the feed there. Not one that only
    /// rests on the feed, nor momentum: it is left from before the jump, or from a drag that ended it already.
    private func yieldToReader() {
        #if !os(macOS)
        guard isLanding, !isMoving, isJumping || Date() < landsBy, scroll?.isDragging == true else { return }
        isLanding = false
        landsBy = .distantPast
        if pass?.lands == true { pass = nil }
        if let offset, offset > 1 { isScrolled = true }
        #endif
    }

    private func scrolled() {
        if let offset, offset > 1, Date() > landsBy { isScrolled = true }
        rest()
    }

    /// At the newest end, however the feed got there, it is soon at rest. Not at once: rows laid out for this place may
    /// still come before the start, and the text is held then. What is under way at that time calls this when done.
    private func rest() {
        guard isScrolled, let offset, offset <= 1 else { return }
        DispatchQueue.main.asyncAfter(deadline: .now() + max(0.1, landsBy.timeIntervalSinceNow)) { [weak self, jumps] in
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
            if window != nil { place?.putStartRight() }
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
    /// Not an object's address: a later item could get the same one while the place still looks for this.
    @State private var id = UUID()
    let name: String?

    func body(content: Content) -> some View {
        let id = id
        content
            .scaleEffect(y: -1)
            .background(GeometryReader { geo in
                let frame = geo.frame(in: .named(BottomUpPlace.contentSpace))
                Color.clear
                    .onAppear { place?.itemAppeared(id, frame: frame, name: name) }
                    .onDisappear { place?.itemDisappeared(id, name: name) }
                    .onChange(of: frame) { _, frame in place?.itemMoved(id, to: frame) }
            })
    }
}

/// The views of `content` as items of their own, last one first: a footer of several views in a newest-first stack.
struct BottomUpItems<Content: View, Item: View>: View {
    let content: Content
    @ViewBuilder let item: (AnyView) -> Item

    private struct Root: _VariadicView_MultiViewRoot {
        let item: (AnyView) -> Item
        func body(children: _VariadicView.Children) -> some View {
            ForEach(children.reversed()) { item(AnyView($0)) }
        }
    }

    var body: some View {
        _VariadicView.Tree(Root(item: item)) { content }
    }
}

extension View {
    /// Turns an item of a `BottomUpScroll` the right way up; `flipped` off leaves it alone. A message has a `name`: the
    /// feed holds the place of one on screen rather than that of a button or a card (`BottomUpPlace`).
    @ViewBuilder
    public func bottomUpItem(_ flipped: Bool = true, name: String? = nil) -> some View {
        if flipped { modifier(BottomUpItem(name: name)) } else { self }
    }
}
