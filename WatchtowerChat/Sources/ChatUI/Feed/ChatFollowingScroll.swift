import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The feed's scroll with `ChatFeedContext.follow` set: it follows the newest content (a new row, streamed text, a
/// tool step) while the reader is at the bottom, stops when they scroll up and offers "Jump to latest", lands at the
/// bottom on a switch of conversation and on a turn's start, and on a focused message once it is loaded
/// (`ChatFollowTracker`, `ChatAutoScrollPolicy`).
struct ChatFollowingScroll: View {
    static let jumpLabel = "Jump to latest"
    static let loadingEarlierLabel = "Loading earlier messages…"

    let rows: [ChatFeedLayout.Row]
    let messages: [ChatFeed.Message]
    let context: ChatFeedContext
    let follow: ChatFeedFollow

    /// Mirrors `box.tracker.following`; starts `true` so opening a conversation lands at the bottom.
    @State private var isFollowing = true
    @State private var box = TrackerBox()
    /// The loading row at the top is on screen (`follow.loadsEarlierAtTop`).
    @State private var earlierRowVisible = false
    @Environment(\.chatFeedBlankHooks) private var blankHooks
    @State private var activations = 0
    /// Bumped by a blank repair that finds nothing laid out: the scroll is built again (#2543).
    @State private var layoutEpoch = 0
    private static let bottomID = "chat-feed-bottom"
    private static let scrollSpace = "chat-feed-scroll"
    /// How long a following feed may show none of its rows before it jumps to the bottom again (#2543).
    static let blankRepairDelay: Duration = .milliseconds(250)
    /// Jumps per blank spell: a feed that stays blank after them is left alone (no scroll loop).
    static let maxBlankRepairs = 3
    /// How long after its rows or its width change a following feed reads moves of its content as layout, not as
    /// the reader scrolling away (#2543: Workchat's window sliding as an answer arrived, or the pane widening as an
    /// ask's drawer closed, left the feed unfollowed behind "Jump to latest").
    static let reflowSettle: Duration = .milliseconds(500)
    /// How long rows must stay on screen before a blank that follows is a new spell with a whole budget.
    static let blankSpellSettle: Duration = .milliseconds(250)

    /// The jumps one blank spell may still make. A spell ends only once the feed has stayed clear (rows on screen,
    /// or nothing to repair) for `settle`: a lazy stack reports passing frame sets while it lays out, and a jump's own
    /// layout can flash a row before the feed is blank again — ending the spell on such a flash would let every jump
    /// refill the budget, a scroll loop the cap exists to prevent.
    struct BlankRepairBudget {
        let cap: Int
        let settle: Duration
        private(set) var repairs = 0
        private var clearSince: ContinuousClock.Instant?
        /// Since when rows have been on screen (not merely "nothing to repair": a pane collapsed below the checked
        /// height is clear with no row shown) — what gives the rebuilds back.
        private var rowsSince: ContinuousClock.Instant?

        init(cap: Int = ChatFollowingScroll.maxBlankRepairs, settle: Duration = ChatFollowingScroll.blankSpellSettle) {
            self.cap = cap
            self.settle = settle
        }

        var canRepair: Bool { repairs < cap }

        /// One check of the feed: blank (a following feed showing none of its rows) or clear, and whether rows are
        /// actually on screen.
        mutating func observe(blank: Bool, rowsShown: Bool = true, at now: ContinuousClock.Instant) {
            guard blank else {
                if clearSince == nil { clearSince = now }
                if rowsShown {
                    if rowsSince == nil { rowsSince = now }
                    creditSettledRows(at: now)
                } else {
                    paneHidRows(at: now)
                }
                return
            }
            if let clearSince, now - clearSince >= settle { repairs = 0 }
            creditSettledRows(at: now)
            clearSince = nil
            rowsSince = nil
        }

        /// Rows that have stayed on screen past `settle` give the rebuilds back, whether the next event is a blank,
        /// another clear check or a restart (which forgets how long they stayed).
        private mutating func creditSettledRows(at now: ContinuousClock.Instant) {
            if let rowsSince, now - rowsSince >= settle { rebuilds = 0 }
        }

        /// The rows went out of sight (the pane collapsed or left): what they stayed counts, the time after it not.
        mutating func paneHidRows(at now: ContinuousClock.Instant = .now) {
            creditSettledRows(at: now)
            rowsSince = nil
        }

        mutating func repaired() {
            repairs += 1
        }

        /// Times the scroll was built again (a repair that found nothing laid out) since rows last stayed on screen
        /// for `settle` or the conversation changed. `restart` leaves it alone: a rebuild may or may not fire the
        /// pane's appear and disappear, in either order (the iPhone may differ from the Mac), so a feed that stays
        /// empty must not rebuild forever.
        private(set) var rebuilds = 0
        var canRebuild: Bool { rebuilds < cap }

        mutating func rebuilt() {
            rebuilds += 1
        }

        /// Another conversation: a whole budget, rebuilds included.
        mutating func newConversation() {
            restart()
            rebuilds = 0
        }

        /// Another conversation, the pane shown again or the app coming back: a new spell whatever came before. Rows
        /// that had stayed past `settle` by now still give the rebuilds back.
        mutating func restart(at now: ContinuousClock.Instant = .now) {
            creditSettledRows(at: now)
            repairs = 0
            clearSince = nil
            rowsSince = nil
        }
    }

    /// A reference box: feeding the tracker a measurement does not invalidate the view.
    final class TrackerBox {
        var tracker = ChatFollowTracker()
        /// What the blank check reads: the viewport's and the laid-out items' global frames, the message count.
        var viewport: CGRect = .zero
        var items: [CGRect] = []
        var messageCount = 0
        var blankCheck: Task<Void, Never>?
        var blankBudget = BlankRepairBudget()
        /// The rows and the width the last measurement saw; a change is a reflow (`noteShape`).
        var shape: FeedShape?
        var reflowEnd: Task<Void, Never>?
    }

    private var state: ChatAutoScrollPolicy.ThreadState {
        .init(conversationID: follow.conversationID, lastMessageID: messages.last?.id,
              scrollTarget: context.focusMessageID, liveMessageID: follow.liveMessageID)
    }

    var body: some View {
        ScrollViewReader { proxy in
            GeometryReader { viewport in
                ScrollView {
                    ChatFeedColumn(context: context) {
                        if follow.loadsEarlierAtTop, context.hasEarlier {
                            loadingEarlierRow.chatFeedItemFrame()
                        }
                        ChatFeedRows(rows: rows, messages: messages, context: rowsContext)
                        // The bottom margin: scrolling to it lands at the content's true bottom.
                        Color.clear.frame(height: Spacing.tight).id(Self.bottomID)
                    }
                    // Measured on the whole content: a lazy row off screen may never publish.
                    .background(
                        GeometryReader { geo in
                            Color.clear.preference(key: ContentFrameKey.self, value: geo.frame(in: .named(Self.scrollSpace)))
                        }
                    )
                }
                .id(layoutEpoch)
                .coordinateSpace(name: Self.scrollSpace)
                .environment(\.chatFeedMeasuresItems, true)
                .onPreferenceChange(ChatFeedItemFramesKey.self) { frames in
                    box.items = frames
                    scheduleBlankCheck(proxy: proxy)
                }
                .onChange(of: viewport.frame(in: .global), initial: true) { _, frame in
                    box.viewport = frame
                    scheduleBlankCheck(proxy: proxy)
                }
                .onChange(of: messages.count, initial: true) { _, count in
                    box.messageCount = count
                    scheduleBlankCheck(proxy: proxy)
                }
                // `following` is part of the blank rule: coming back to the bottom (Jump to latest) checks again.
                .onChange(of: isFollowing) { scheduleBlankCheck(proxy: proxy) }
                // A pane shown again (it may keep its box) or the app coming back starts a new blank spell.
                .onAppear { restartBlankSpell(proxy: proxy) }
                // A counter, as in the probe: the activation stream keeps its closure from the first render, so it
                // holds only the counter's binding, not this view's messages.
                .onAppActivation { [activations = $activations] in activations.wrappedValue += 1 }
                .onChange(of: activations) { restartBlankSpell(proxy: proxy) }
                // A swap of rows that keeps the content's height changes no frame: catch it here too.
                .onChange(of: FeedShape(rows: messages, width: viewport.size.width)) { _, shape in
                    noteShape(shape, proxy: proxy)
                }
                .onDisappear {
                    box.blankCheck?.cancel()
                    box.blankCheck = nil
                    box.blankBudget.paneHidRows()
                    endReflow()
                }
                .defaultScrollAnchor(follow.anchorsBottom ? .bottom : nil)
                .onPreferenceChange(ContentFrameKey.self) { frame in
                    guard let frame else { return }
                    measure(.init(contentTop: frame.minY, contentHeight: frame.height,
                                  viewportHeight: viewport.size.height), width: viewport.size.width, proxy: proxy)
                }
                // A height-only resize leaves the content frame unchanged in the scroll space.
                .onChange(of: viewport.size.height) { _, height in
                    guard let last = box.tracker.lastMetrics else { return }
                    measure(.init(contentTop: last.contentTop, contentHeight: last.contentHeight, viewportHeight: height),
                            width: viewport.size.width, proxy: proxy)
                }
                .overlay(alignment: .bottom) { jumpButton(proxy: proxy) }
                // One handler for switch, focus, turn start and new row, whatever order separate ones would fire in.
                .onChange(of: state, initial: true) { old, new in
                    // Another conversation gets whole blank budgets whichever scroll wins (a search hit into it is a
                    // jump to a message, not a switch).
                    if old.conversationID != new.conversationID { box.blankBudget.newConversation() }
                    let change = old == new
                        ? ChatAutoScrollPolicy.mountChange(new)
                        : ChatAutoScrollPolicy.threadChange(from: old, to: new)
                    handle(change, proxy: proxy)
                }
            }
        }
    }

    /// With the loading row the rows draw no "Load earlier" button of their own.
    private var rowsContext: ChatFeedContext {
        var rows = context
        if follow.loadsEarlierAtTop { rows.hasEarlier = false }
        return rows
    }

    /// Loads earlier messages when it comes on screen while the reader reads older text (a following view keeps the
    /// newest content; the row can lay out at open).
    private var loadingEarlierRow: some View {
        HStack(spacing: Spacing.compact) {
            ProgressView().controlSize(.mini)
            Text(Self.loadingEarlierLabel)
        }
        .font(.caption)
        .foregroundStyle(.secondary)
        .frame(maxWidth: .infinity)
        .onAppear {
            earlierRowVisible = true
            if !isFollowing || isShort(box.tracker.lastMetrics) { context.rowActions.loadEarlier() }
        }
        .onDisappear { earlierRowVisible = false }
    }

    /// Content shorter than the viewport keeps the loading row on screen, so it never appears again: load from here.
    private func isShort(_ metrics: ChatAutoScrollPolicy.Metrics?) -> Bool {
        guard let metrics, metrics.viewportHeight > 0 else { return false }
        return metrics.contentHeight < metrics.viewportHeight
    }

    private func handle(_ change: ChatAutoScrollPolicy.ThreadChange, proxy: ScrollViewProxy) {
        switch change {
        case let .jumpToMessage(target):
            endReflow()
            box.tracker.restartTracking(following: false)
            sync()
            proxy.scrollTo(ChatFeedLayout.rowID(target), anchor: follow.loadsEarlierAtTop ? .top : .center)
            follow.onFocusApplied?()
        case .switchedConversation:
            endReflow()
            box.tracker.restartTracking(following: true)
            sync()
            proxy.scrollTo(Self.bottomID, anchor: .bottom)
            // Another conversation starts its own blank spell (a blank feed's frames may not change on a switch).
            box.blankCheck?.cancel()
            box.blankCheck = nil
            box.blankBudget.newConversation()
            scheduleBlankCheck(proxy: proxy)
        case .turnStarted:
            box.tracker.repinToLatest()
            sync()
            proxy.scrollTo(Self.bottomID, anchor: .bottom)
        case .newLastRow:
            if isFollowing { proxy.scrollTo(Self.bottomID, anchor: .bottom) }
        case .none:
            break
        }
    }

    /// Feeds one measurement to the tracker and pulls a following view down when the content grew under it.
    private func measure(_ current: ChatAutoScrollPolicy.Metrics, width: CGFloat, proxy: ScrollViewProxy) {
        guard current.viewportHeight > 0 else { return }
        noteShape(FeedShape(rows: messages, width: width), proxy: proxy)
        let wasFollowing = box.tracker.following
        let pull = box.tracker.observeMeasurement(current)
        sync()
        if pull { proxy.scrollTo(Self.bottomID, anchor: .bottom) }
        guard follow.loadsEarlierAtTop, context.hasEarlier else { return }
        // The loading row appeared before this scroll registered, or the content is still short.
        if (wasFollowing && !box.tracker.following && earlierRowVisible) || isShort(current) {
            context.rowActions.loadEarlier()
        }
    }

    /// Rows that came or went or another width move the content under a still scroll: for `reflowSettle` the
    /// tracker reads it as layout (`ChatFollowTracker.reflowStarted`). Checked on each measurement, before it is fed,
    /// so the first one after the change already counts.
    private func noteShape(_ shape: FeedShape, proxy: ScrollViewProxy) {
        guard shape != box.shape else { return }
        let first = box.shape == nil
        box.shape = shape
        // A reflow under way is not stretched: rows arriving in a burst never hold off the reader past `reflowSettle`.
        guard !first, box.reflowEnd == nil else { return }
        startReflow(proxy: proxy)
    }

    /// One bounded reflow (`reflowSettle`), if the view follows: a change of rows or width, or a rebuilt scroll laying
    /// itself out again.
    private func startReflow(proxy: ScrollViewProxy) {
        guard box.tracker.reflowStarted() else { return }
        let settle = blankHooks?.reflowSettle ?? Self.reflowSettle
        box.reflowEnd = Task { @MainActor in
            try? await Task.sleep(for: settle)
            // Cancelled only by `onDisappear`, which ends the reflow itself.
            guard !Task.isCancelled else { return }
            box.reflowEnd = nil
            // Settled off the bottom with its pulls spent: one more pull, so a following feed ends at the latest row.
            if box.tracker.reflowEnded() { proxy.scrollTo(Self.bottomID, anchor: .bottom) }
        }
    }

    private func endReflow() {
        box.reflowEnd?.cancel()
        box.reflowEnd = nil
        _ = box.tracker.reflowEnded()
    }

    private var isBlankWhileFollowing: Bool {
        Self.isBlankWhileFollowing(following: box.tracker.following, messageCount: box.messageCount,
                                   viewport: box.viewport, items: box.items)
    }

    /// A following feed whose viewport shows none of its laid-out rows: a lazy stack's jump to the bottom by guessed
    /// row heights can leave the offset where no row exists until the reader scrolls (#2543, seen on Workchat's open).
    /// A feed the reader scrolled up in is theirs: it is never pulled down.
    static func isBlankWhileFollowing(following: Bool, messageCount: Int, viewport: CGRect, items: [CGRect]) -> Bool {
        following && messageCount > 0 && viewport.width > 0 && viewport.height >= ChatFeedBlankProbe.minimumViewport
            && ChatFeedBlankProbe.isBlank(viewport: viewport, items: items)
    }

    /// Nothing laid out and a rebuild left.
    private var canRebuild: Bool { box.items.isEmpty && box.blankBudget.canRebuild }

    private func restartBlankSpell(proxy: ScrollViewProxy) {
        box.blankBudget.restart()
        scheduleBlankCheck(proxy: proxy)
    }

    /// Jumps to the bottom again when the feed stays blank for `blankRepairDelay`, at most `maxBlankRepairs` times a
    /// spell (`BlankRepairBudget`), and logs each jump (`event=repaired`).
    private func scheduleBlankCheck(proxy: ScrollViewProxy) {
        let blank = isBlankWhileFollowing
        let rowsShown = !box.items.isEmpty && !ChatFeedBlankProbe.isBlank(viewport: box.viewport, items: box.items)
        box.blankBudget.observe(blank: blank, rowsShown: rowsShown, at: .now)
        guard blank else {
            box.blankCheck?.cancel()
            box.blankCheck = nil
            return
        }
        guard box.blankCheck == nil, box.blankBudget.canRepair || canRebuild else { return }
        let hooks = blankHooks
        box.blankCheck = Task { @MainActor in
            try? await Task.sleep(for: hooks?.delay ?? Self.blankRepairDelay)
            // A cancelled check may already have a successor in `blankCheck`: leave its handle alone.
            guard !Task.isCancelled else { return }
            box.blankCheck = nil
            guard isBlankWhileFollowing else { return }
            // Nothing laid out at all: a jump into the lazy stack lays out nothing either (seen live: three jumps,
            // `items=0` after each). Building the scroll again lays it out at its bottom anchor. Rebuilds and jumps
            // have budgets of their own: once the rebuilds are spent, the jumps are still there.
            let rebuild = canRebuild
            guard rebuild || box.blankBudget.canRepair else { return }
            if !rebuild { box.blankBudget.repaired() }
            let report = ChatFeedBlankProbe.Report(
                event: rebuild ? .rebuilt : .repaired, messageCount: box.messageCount, follows: true,
                anchorsBottom: follow.anchorsBottom, compact: context.compact, viewport: box.viewport, items: box.items
            )
            if rebuild {
                box.blankBudget.rebuilt()
                endReflow()
                box.tracker.restartTracking(following: true)
                // The new scroll lays its rows out by guessed heights: those moves are layout, not the reader.
                startReflow(proxy: proxy)
                layoutEpoch += 1
            } else {
                proxy.scrollTo(Self.bottomID, anchor: .bottom)
            }
            (hooks?.sink ?? ChatFeedBlankLog.write)(report)
            // A jump that lands blank again changes nothing the checks watch: look once more.
            scheduleBlankCheck(proxy: proxy)
        }
    }

    private func sync() {
        guard box.tracker.following != isFollowing else { return }
        isFollowing = box.tracker.following
        if !isFollowing { logUnfollowed() }
        follow.onFollowingChange?(isFollowing)
    }

    /// Logs the feed letting the bottom go (`event=unfollowed`, numbers only), so a blank behind "Jump to latest"
    /// that no reader scroll explains shows what the scroll measured (#2543).
    private func logUnfollowed() {
        let report = ChatFeedBlankProbe.Report(
            event: .unfollowed, messageCount: box.messageCount, follows: true, anchorsBottom: follow.anchorsBottom,
            compact: context.compact, viewport: box.viewport, items: box.items, scroll: box.tracker.lastMetrics
        )
        (blankHooks?.sink ?? ChatFeedBlankLog.write)(report)
    }

    /// Shown once the reader has scrolled away from the bottom; jumping follows again.
    @ViewBuilder
    private func jumpButton(proxy: ScrollViewProxy) -> some View {
        if !isFollowing {
            Button {
                box.tracker.repinToLatest()
                sync()
                withAnimation(Motion.panel) { proxy.scrollTo(Self.bottomID, anchor: .bottom) }
            } label: {
                Label(Self.jumpLabel, systemImage: "arrow.down")
                    .font(.caption.weight(.medium))
                    .foregroundStyle(.white)
                    .padding(.horizontal, Spacing.regular)
                    .padding(.vertical, Spacing.tight)
                    .background(Color.accentColor, in: Capsule())
                    .shadow(color: FloatingShadow.color, radius: FloatingShadow.radius, y: FloatingShadow.y)
            }
            .buttonStyle(.plain)
            .padding(.bottom, Spacing.cozy)
        }
    }

    /// Which rows the feed holds, cheaply (their count and the ids at both ends), and how wide it is.
    struct FeedShape: Equatable {
        let count: Int
        let first: Int64?
        let last: Int64?
        let width: CGFloat

        init(rows messages: [ChatFeed.Message], width: CGFloat) {
            count = messages.count
            first = messages.first?.id
            last = messages.last?.id
            self.width = width
        }
    }

    private struct ContentFrameKey: PreferenceKey {
        static let defaultValue: CGRect? = nil
        static func reduce(value: inout CGRect?, nextValue: () -> CGRect?) {
            value = value ?? nextValue()
        }
    }
}
