import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// The feed's scroll: it follows the newest content (a new row, streamed text, a tool step) while the reader is at the
/// bottom, stops when they scroll up and offers "Jump to latest", lands at the bottom on a switch of conversation and on
/// the reader's own send, and on a focused message once it is loaded (`ChatFollowTracker`, `ChatAutoScrollPolicy`). A
/// turn the reader did not start here leaves one above the end in place.
struct ChatFollowingScroll: View {
    static let jumpLabel = "Jump to latest"
    /// The strip the way down stands in where the style asks for one (`ChatUIStyle.jumpButtonInStrip`): a touch target high.
    static let jumpStripHeight: CGFloat = 44
    private static let jumpCircle: CGFloat = 36
    static let loadingEarlierLabel = "Loading earlier messages…"

    let rows: [ChatFeedLayout.Row]
    let messages: [ChatFeed.Message]
    let context: ChatFeedContext
    let follow: ChatFeedFollow
    let reader: ChatReaderSignals

    /// Mirrors `box.tracker.following`; starts `true` so opening a conversation lands at the bottom.
    @State private var isFollowing = true
    @State private var box = TrackerBox()
    /// The loading row at the top is on screen (`follow.loadsEarlierAtTop`).
    @State private var earlierRowVisible = false
    @Environment(\.chatFeedBlankHooks) private var blankHooks
    @Environment(\.chatPlaceClock) private var placeClock
    @Environment(\.chatUIStyle) private var style
    @State private var activations = 0
    private static let bottomID = "chat-feed-bottom"
    private static let scrollSpace = "chat-feed-scroll"
    /// How long a following feed may show none of its rows before it jumps to the bottom again (#2543).
    static let blankRepairDelay: Duration = .milliseconds(250)
    /// Jumps per blank spell: a feed that stays blank after them is left alone (no scroll loop).
    static let maxBlankRepairs = 3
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

        init(cap: Int = ChatFollowingScroll.maxBlankRepairs, settle: Duration = ChatFollowingScroll.blankSpellSettle) {
            self.cap = cap
            self.settle = settle
        }

        var canRepair: Bool { repairs < cap }

        /// One check of the feed: blank (a following feed showing none of its rows) or clear.
        mutating func observe(blank: Bool, at now: ContinuousClock.Instant) {
            guard blank else {
                if clearSince == nil { clearSince = now }
                return
            }
            if let clearSince, now - clearSince >= settle { repairs = 0 }
            clearSince = nil
        }

        mutating func repaired() {
            repairs += 1
        }

        /// Another conversation, the pane shown again or the app coming back: a new spell whatever came before.
        mutating func restart() {
            repairs = 0
            clearSince = nil
        }
    }

    /// A reference box: feeding the tracker a measurement does not invalidate the view.
    @MainActor
    final class TrackerBox {
        var tracker = ChatFollowTracker()
        /// What the blank check reads: the viewport's and the laid-out items' global frames, the message count.
        var viewport: CGRect = .zero
        let shown = ChatFeedShownItems()
        var messageCount = 0
        var blankCheck: Task<Void, Never>?
        var blankBudget = BlankRepairBudget()
        /// The scroll's offset (the distance to the newest end) and what layout changes moved it by.
        let place = BottomUpPlace()
        let newest = NewestRows()
        /// Nil for a feed whose host keeps no reading place.
        var reading: ChatFeedPlace?
        /// Nobody sees the feed: nothing moves it but its host.
        var isOutOfSight: Bool { reading?.isInSight == false }
        /// The distance last measured, and the height the tracker is told.
        var distance: CGFloat = 0
        var trackedHeight: CGFloat = 1_000_000
        var contentHeight: CGFloat = 0

        init() {
            #if DEBUG
            FeedWorkDue.watch(self) { $0.blankCheck != nil }
            #endif
        }

        private var shifted: CGFloat = 0
        private var viewportHeight: CGFloat?
        private var bubble = Bubble.none

        /// Whether the reader is where a jump to the bubble of an own send took them.
        private enum Bubble: Equatable {
            case none
            case landing
            /// The content's top there.
            case landed(CGFloat)
        }

        /// The view goes to the bubble of an own send, short of the end.
        func willJumpToBubble() {
            place.willJump(toEnd: false)
            tracker.restartTracking(following: false)
            bubble = .landing
        }

        func leaveBubble() {
            bubble = .none
        }

        /// What moves the view while the jump lands is the jump, what moves it later is the reader, who leaves.
        func noteBubble() {
            guard bubble != .none, let top = tracker.lastMetrics?.contentTop else { return }
            if bubble == .landing || place.isJumpLanding {
                bubble = .landed(top)
            } else if case let .landed(at) = bubble, abs(top - at) > ChatAutoScrollPolicy.scrollEpsilon {
                bubble = .none
            }
        }

        /// They wait there for what answers their send.
        var isAtBubble: Bool { bubble != .none }

        /// The upright metrics of a flipped feed `distance` away from its newest end, where `shifted` is the part of
        /// that distance layout changes made (`BottomUpPlace.shifted`). The content's own height is no use to the
        /// tracker: older rows change it as they are first laid out. It grows here by that part and by what the
        /// viewport grew, so only the reader's own scrolling moves `contentTop`.
        func metrics(distance: CGFloat, shifted: CGFloat, viewportHeight: CGFloat) -> ChatAutoScrollPolicy.Metrics {
            trackedHeight += shifted - self.shifted + viewportHeight - (self.viewportHeight ?? viewportHeight)
            self.shifted = shifted
            self.viewportHeight = viewportHeight
            self.distance = distance
            return .init(contentTop: distance + viewportHeight - trackedHeight, contentHeight: trackedHeight,
                         viewportHeight: viewportHeight)
        }
    }

    /// What the feed answers: the thread, and with a reading place what that looks at.
    private struct FeedState: Equatable {
        let thread: ChatAutoScrollPolicy.ThreadState
        let shown: ChatFeedPlace.Shown?
    }

    private var state: FeedState {
        // With a reading place a search hit is its restore's to go to.
        let target = context.readingPlace == nil || follow.focusIsPager ? loadedFocus : nil
        return FeedState(
            thread: .init(conversationID: follow.conversationID, lastMessageID: messages.last?.id,
                          scrollTarget: target, liveMessageID: follow.liveMessageID),
            shown: context.readingPlace.map(shown(at:))
        )
    }

    private func shown(at place: ChatReadingPlace) -> ChatFeedPlace.Shown {
        .init(
            key: place.key, store: ObjectIdentifier(place.store), isInSight: context.isInSight,
            focus: follow.focusIsPager ? nil : context.focusMessageID,
            messages: rows.compactMap { row in
                guard case let .message(message, _) = row else { return nil }
                return .init(id: message.id, writtenAt: message.createdAt)
            },
            hasEarlier: context.hasEarlier || context.earlierPageFailed,
            // A turn nobody knows of yet may be writing the newest row: no end is kept over it.
            isTurnRunning: context.isTurnRunning || !context.isTurnKnown, liveReplyName: context.liveReplyName,
            hasOrderedIDs: follow.hasOrderedIDs
        )
    }

    /// The focused message, once it is loaded: its row is what the feed can scroll to.
    private var loadedFocus: Int64? {
        guard let focus = context.focusMessageID else { return nil }
        let id = ChatFeedLayout.rowID(focus)
        return rows.contains { $0.id == id } ? focus : nil
    }

    /// The reader's own sends, and the bubble drawn for one (some time after the press on the Mac).
    private struct Sends: Equatable {
        let conversationID: Int64?
        let count: Int
        let bubble: String?
        let isInSight: Bool
    }

    private var sends: Sends {
        Sends(conversationID: follow.conversationID, count: reader.ownSends, bubble: context.provisional?.turn.clientKey,
              isInSight: context.isInSight)
    }

    /// The host's counter of jumps to the end is not the chat's own: it may differ from chat to chat.
    private struct HostJump: Equatable {
        let conversationID: Int64?
        let count: Int
        let isInSight: Bool
    }

    private var hostJump: HostJump {
        HostJump(conversationID: follow.conversationID, count: context.jumpToEnd, isInSight: context.isInSight)
    }

    var body: some View {
        let newest = box.newest.count(of: rows.map(\.id), at: box.place)
        ScrollViewReader { proxy in
            GeometryReader { viewport in
                BottomUpScroll(endID: Self.bottomID, shortAtBottom: follow.anchorsBottom, scrollSpace: Self.scrollSpace,
                               place: box.place) {
                    ChatFeedColumn(context: context, hasOlder: rows.count > newest,
                                   extraBottom: Spacing.tight + (context.compact ? Spacing.cozy : Spacing.large)) {
                        ChatFeedRows(rows: rows, messages: messages, context: rowsContext, part: .newest(newest))
                    } older: {
                        ChatFeedRows(rows: rows, messages: messages, context: rowsContext, part: .older(than: newest))
                        if follow.loadsEarlierAtTop, context.hasEarlier {
                            loadingEarlierRow.bottomUpItem().chatFeedItemFrame(of: context.shownConversationID)
                        }
                    }
                    // Measured on the whole content: a lazy row off screen may never publish.
                    .background(
                        GeometryReader { geo in
                            Color.clear.preference(key: ContentFrameKey.self, value: geo.frame(in: .named(Self.scrollSpace)))
                        }
                    )
                }
                .environment(\.chatFeedMeasuresItems, true)
                .modifier(ChatFeedItemsReader(shown: box.shown, conversation: context.shownConversationID) {
                    scheduleBlankCheck(proxy: proxy)
                })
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
                .onDisappear {
                    box.blankCheck?.cancel()
                    box.blankCheck = nil
                    box.place.dropRelease()
                    box.reading?.leave()
                }
                .onPreferenceChange(ContentFrameKey.self) { frame in
                    guard let frame else { return }
                    box.contentHeight = frame.height
                    // In the flipped space the newest end is the frame's top.
                    box.place.whenSettled { measure(distance: -frame.minY, viewportHeight: viewport.size.height, proxy: proxy) }
                }
                // A height-only resize leaves the content frame unchanged in the scroll space.
                .onChange(of: viewport.size.height) { _, height in
                    guard box.tracker.lastMetrics != nil else { return }
                    box.place.whenSettled { measure(distance: box.distance, viewportHeight: height, proxy: proxy) }
                }
                // The newest row is back in view: now the end is known. A safeguard: in every case tried, the layout that
                // brings the row measures by itself, so no test fails without this.
                .onChange(of: box.place.returns.count) {
                    guard box.tracker.lastMetrics != nil else { return }
                    box.place.whenSettled { measure(distance: box.distance, viewportHeight: viewport.size.height, proxy: proxy) }
                }
                .overlay(alignment: .bottom) { if !style.jumpButtonInStrip { jumpButton(proxy: proxy) } }
                // One handler for switch, focus, turn start and new row, whatever order separate ones would fire in.
                .onChange(of: state, initial: true) { old, new in update(from: old, to: new, proxy: proxy) }
                .onChange(of: sends) { old, new in followSend(from: old, to: new, proxy: proxy) }
                // After `state`, so a focus of the same update gives way to it.
                .onChange(of: hostJump) { old, new in
                    guard old.conversationID == new.conversationID, old.count != new.count else { return }
                    readerWentToEnd(.jumped, wasInSight: old.isInSight)
                    followToEnd(proxy)
                }
                .background {
                    // Another chat has a composer, and a count, of its own.
                    if let place = context.readingPlace {
                        ChatEditsWatcher(reader: reader) { readerDid(.typed) }.id(place.key)
                    }
                }
            }
            // The strip's own space: the feed ends above it.
            .padding(.bottom, showsJumpStrip ? Self.jumpStripHeight : 0)
            .overlay(alignment: .bottom) { if showsJumpStrip { jumpStrip(proxy: proxy) } }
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
    /// After a page failed with nobody told (`earlierPageFailed`, #3458) it is the reader's button: a short feed's
    /// row never comes on screen again, and asking by layout once more would only fail the same way. In a long feed the
    /// row comes on screen only by the reader's scroll, which is the reader's ask, told if it fails (fix round 2: F4
    /// taken back, `ChatReadingPlaceMacTests.testTheReadersOwnPageOfASessionTellsOfItsFailure`).
    private var loadingEarlierRow: some View {
        Group {
            if context.earlierPageFailed {
                SystemRow(kind: .earlier(onLoad: context.rowActions.loadEarlier))
            } else {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.mini)
                    Text(Self.loadingEarlierLabel)
                }
                .font(.caption)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity)
            }
        }
        .onAppear {
            earlierRowVisible = true
            if !isFollowing {
                context.rowActions.loadEarlier()
            } else if isShort(viewportHeight: box.tracker.lastMetrics?.viewportHeight ?? 0) {
                loadEarlierForLayout()
            }
        }
        .onDisappear { earlierRowVisible = false }
    }

    /// A page nobody scrolled for (#3458): the host's quiet load, else its usual one.
    private func loadEarlierForLayout() {
        guard !context.earlierPageFailed else { return }
        (context.rowActions.loadEarlierForLayout ?? context.rowActions.loadEarlier)()
    }

    /// Content shorter than the viewport keeps the loading row on screen, so it never appears again: load from here.
    private func isShort(viewportHeight: CGFloat) -> Bool {
        viewportHeight > 0 && box.contentHeight < viewportHeight
    }

    /// `old == new`: the feed is mounted or shown again.
    private func update(from old: FeedState, to new: FeedState, proxy: ScrollViewProxy) {
        let change = old == new
            ? ChatAutoScrollPolicy.mountChange(new.thread)
            : ChatAutoScrollPolicy.threadChange(from: old.thread, to: new.thread)
        // Another conversation opens, however the change is answered (a search hit in it comes as a jump): a gesture
        // begun in the last one is not this reader's. Only here, not at every jump to the end: one in the same chat (an
        // `.end` answer, a landing that failed) leaves the reader's gesture theirs.
        if old.thread.conversationID != new.thread.conversationID { box.place.newOpening() }
        guard let shown = new.shown, let place = context.readingPlace else {
            // A feed with no place holds no read.
            if box.reading?.holdsRead == true { context.onReadHold?(false) }
            box.reading?.end()
            box.reading = nil
            return handle(change, proxy: proxy)
        }
        let reading = box.reading ?? ChatFeedPlace(
            scroll: box.place, clock: placeClock ?? ChatPlaceClock(schedule: ChatPlaceTimer.main, now: Date.init)
        )
        box.reading = reading
        reading.loadPage = context.loadEarlierPage
        reading.onHoldsRead = context.onReadHold
        // Not through `readerDid`: this view holds the box, and the box would hold this view.
        box.place.onReaderScroll = { [weak reading, abandoned = context.onFocusAbandoned] in
            if reading?.reader(.scrolled) == true { abandoned?() }
        }
        let answer = reading.change(from: old.shown, to: shown, at: place, isOpening: old == new)
        switch answer {
        case .asUsual: handle(change, proxy: proxy)
        case .nothing: break
        case .end:
            handle(.switchedConversation, proxy: proxy)
            measureWhereItStands(proxy)
        case let .focus(id): handle(.jumpToMessage(id), proxy: proxy)
        case let .place(item, hidden):
            standAtPlace(proxy) {
                let isLaidOut = box.place.show(
                    item, hidden: hidden, among: rowNames(shown), bring: { proxy.scrollTo($0, anchor: .bottom) },
                    onLanding: { landingEnded($0, proxy: proxy) }
                )
                if !isLaidOut { proxy.scrollTo(item, anchor: .bottom) }
            }
        case .here: standAtPlace(proxy) {}
        }
        // The pager's focus holds the text over a page. The feed held it or went elsewhere, so the focus is done with; kept,
        // it would be a jump at some later change.
        if answer != .asUsual, follow.focusIsPager, loadedFocus != nil { context.onFocusApplied?() }
    }

    /// The rows a place may be on, oldest first.
    private func rowNames(_ shown: ChatFeedPlace.Shown) -> [String] {
        var names = shown.messages.map(\.name)
        if let live = shown.liveReplyName, !names.contains(live) { names.append(live) }
        return names
    }

    private func standAtPlace(_ proxy: ScrollViewProxy, going go: () -> Void) {
        box.place.dropRelease()
        box.leaveBubble()
        box.tracker.restartTracking(following: false)
        sync()
        go()
        measureWhereItStands(proxy)
    }

    /// A jump that moves nothing brings no measurement of its own. Without one a place at the end is not followed, and a
    /// feed at its end takes the reader's first step up for its own growth and undoes it.
    private func measureWhereItStands(_ proxy: ScrollViewProxy) {
        box.place.whenSettled { measure(distance: box.distance, viewportHeight: box.viewport.height, proxy: proxy) }
    }

    private func landingEnded(_ landing: BottomUpPlace.Landing, proxy: ScrollViewProxy) {
        if box.reading?.ended(landing) == true { handle(.switchedConversation, proxy: proxy) }
    }

    /// The host's jump or the reader's send takes the feed to its end. A feed nobody saw until this update drops its
    /// place too: the chat may close before the end is captured.
    private func readerWentToEnd(_ act: ChatPlaceRestore.ReaderAct, wasInSight: Bool) {
        if box.isOutOfSight || !wasInSight { box.reading?.forget() }
        readerDid(act)
    }

    private func readerDid(_ act: ChatPlaceRestore.ReaderAct) {
        if box.reading?.reader(act) == true { context.onFocusAbandoned?() }
    }

    private func handle(_ change: ChatAutoScrollPolicy.ThreadChange, proxy: ScrollViewProxy) {
        switch change {
        case let .jumpToMessage(target):
            box.place.dropRelease()
            box.leaveBubble()
            box.tracker.restartTracking(following: false)
            sync()
            // A hit whose landing is watched is done with once the landing ends, however it ends (#3460): landed, taken
            // by the reader's hold, cut short by a send or Jump to latest, or not found. Only a feed covered on the way
            // keeps it for the next return: covering drops the landing with no end told (`BottomUpPlace.stopLanding`).
            // A hit not found or taken by the reader's hold was given up, not applied (fix round 2 G4).
            let watchesLanding = box.reading?.isLanding == true
            if watchesLanding {
                let (applied, abandoned) = (context.onFocusApplied, context.onFocusAbandoned)
                box.place.willJump(to: ChatFeedLayout.rowID(target)) { landing in
                    landingEnded(landing, proxy: proxy)
                    switch landing {
                    case .landed, .interrupted: applied?()
                    case .failed, .yielded: abandoned?()
                    }
                }
            } else {
                box.place.willJump(toEnd: false)
            }
            proxy.scrollTo(ChatFeedLayout.rowID(target), anchor: follow.loadsEarlierAtTop ? .bottom : .center)
            if !watchesLanding { context.onFocusApplied?() }
        case .switchedConversation:
            // A move held for the gesture was the last conversation's, or the last opening's. The gesture is ended only by
            // a real switch (`update`, `ChatFeedPlace.change`): this case also carries an `.end` in the same chat.
            box.place.dropRelease()
            box.tracker.restartTracking(following: true)
            sync()
            jumpToEnd(proxy)
            // Another conversation starts its own blank spell (a blank feed's frames may not change on a switch).
            box.blankCheck?.cancel()
            box.blankCheck = nil
            box.blankBudget.restart()
            scheduleBlankCheck(proxy: proxy)
        case .turnStarted, .newLastRow:
            // The reader's own press is `followSend`'s: a turn started elsewhere moves only a reader at the end.
            if isFollowing || box.isAtBubble {
                followWhenReleased(proxy, ifStill: { box.tracker.following || box.isAtBubble },
                                   move: { followToEnd(proxy) })
            }
        case .none:
            break
        }
    }

    /// The reader's own send takes them to it from wherever they were; the bubble of a queued message that goes by
    /// itself only a reader at the end.
    private func followSend(from old: Sends, to new: Sends, proxy: ScrollViewProxy) {
        guard old.conversationID == new.conversationID else { return }
        let isNewBubble = new.bubble != nil && new.bubble != old.bubble
        if new.count > old.count { readerWentToEnd(.sent, wasInSight: old.isInSight) }
        guard new.count > old.count || (isNewBubble && isFollowing && !box.isOutOfSight) else { return }
        // A footer under the bubble may be taller than the view: then the bubble, not the end, is what they look for.
        if new.bubble != nil, context.footer != nil {
            box.willJumpToBubble()
            sync()
            proxy.scrollTo(ChatProvisionalBubble.rowID, anchor: .top)
        } else {
            followToEnd(proxy)
        }
    }

    /// To the newest end at once, following again: the reader's own act (Send, the host's jump, the jump button) or a
    /// move `followWhenReleased` let through.
    private func followToEnd(_ proxy: ScrollViewProxy) {
        box.tracker.repinToLatest()
        sync()
        jumpToEnd(proxy)
    }

    private func jumpToEnd(_ proxy: ScrollViewProxy, lasting seconds: TimeInterval = 0) {
        box.leaveBubble()
        box.place.willJump(toEnd: true, lasting: seconds, ifStalled: seconds > 0 ? { followToEnd(proxy) } : nil)
        proxy.scrollTo(Self.bottomID, anchor: .top)
    }

    /// A move to the end the feed makes by itself (a new row, a turn started elsewhere, growth under a following feed).
    /// Under a gesture on the Mac the feed waits: pulled past its end it would be thrown back at every new row. Once let
    /// go it moves, if the reader is still one it moves (`stillWanted`) and it is not at its end. A switch, a restore, a
    /// focus or the feed going out of sight drops the move (`BottomUpPlace.dropRelease`); nothing queues one while it is
    /// out of sight (`update` answers nothing then, and `measure` skips it). The reader's own acts never wait: they go
    /// through `followToEnd`.
    private func followWhenReleased(
        _ proxy: ScrollViewProxy,
        ifStill stillWanted: @escaping () -> Bool,
        move: @escaping () -> Void
    ) {
        #if os(macOS)
        if box.place.isScrolledByReader {
            return box.place.whenReleased {
                if stillWanted(), (box.place.offset ?? 0) > 1 { move() }
            }
        }
        #endif
        move()
    }

    /// Feeds one measurement to the tracker and pulls a following view down when the content grew under it.
    private func measure(distance: CGFloat, viewportHeight: CGFloat, proxy: ScrollViewProxy) {
        guard viewportHeight > 0, !box.isOutOfSight else { return }
        // The scroll's own offset: the measured one may be from before a move `shifted` already counts.
        let current = box.metrics(distance: box.place.offset ?? distance, shifted: box.place.shifted,
                                  viewportHeight: viewportHeight)
        let wasFollowing = box.tracker.following
        // With the newest row still to be laid out the offset near the end is a guess (`NewestRows`).
        let pull = box.tracker.observeMeasurement(current, endIsKnown: !box.place.endIsGuessed)
        box.noteBubble()
        sync()
        if pull { followWhenReleased(proxy, ifStill: { box.tracker.following }, move: { jumpToEnd(proxy) }) }
        guard follow.loadsEarlierAtTop, context.hasEarlier else { return }
        // The loading row appeared before this scroll registered, or the content is still short.
        if wasFollowing && !box.tracker.following && earlierRowVisible {
            context.rowActions.loadEarlier()
        } else if isShort(viewportHeight: viewportHeight) {
            loadEarlierForLayout()
        }
    }

    private var isBlankWhileFollowing: Bool {
        Self.isBlankWhileFollowing(following: box.tracker.following && !box.isOutOfSight, messageCount: box.messageCount,
                                   viewport: box.viewport, items: box.shown.frames)
    }

    /// A following feed whose viewport shows none of its laid-out rows: a lazy stack's jump to the bottom by guessed
    /// row heights can leave the offset where no row exists until the reader scrolls (#2543, seen on Workchat's open).
    /// A feed the reader scrolled up in is theirs: it is never pulled down.
    static func isBlankWhileFollowing(following: Bool, messageCount: Int, viewport: CGRect, items: [CGRect]) -> Bool {
        following && messageCount > 0 && viewport.width > 0 && viewport.height >= ChatFeedBlankProbe.minimumViewport
            && ChatFeedBlankProbe.isBlank(viewport: viewport, items: items)
    }

    private func restartBlankSpell(proxy: ScrollViewProxy) {
        box.blankBudget.restart()
        scheduleBlankCheck(proxy: proxy)
    }

    /// Jumps to the bottom again when the feed stays blank for `blankRepairDelay`, at most `maxBlankRepairs` times a
    /// spell (`BlankRepairBudget`), and logs each jump (`event=repaired`).
    private func scheduleBlankCheck(proxy: ScrollViewProxy) {
        let blank = isBlankWhileFollowing
        defer {
            blankHooks?.repairChecked?(.init(
                following: box.tracker.following, viewport: box.viewport, items: box.shown.frames, blank: blank,
                pending: box.blankCheck != nil, canRepair: box.blankBudget.canRepair
            ))
        }
        box.blankBudget.observe(blank: blank, at: FeedClock.instant)
        guard blank else {
            box.blankCheck?.cancel()
            box.blankCheck = nil
            return
        }
        guard box.blankCheck == nil, box.blankBudget.canRepair else { return }
        let hooks = blankHooks
        box.blankCheck = Task { @MainActor in
            await FeedClock.sleep(for: hooks?.delay ?? Self.blankRepairDelay)
            // A cancelled check may already have a successor in `blankCheck`: leave its handle alone.
            guard !Task.isCancelled else { return }
            box.blankCheck = nil
            guard isBlankWhileFollowing else { return }
            box.blankBudget.repaired()
            jumpToEnd(proxy)
            let report = ChatFeedBlankProbe.Report(
                event: .repaired, messageCount: box.messageCount, follows: true, anchorsBottom: follow.anchorsBottom,
                compact: context.compact, viewport: box.viewport, items: box.shown.frames
            )
            (hooks?.sink ?? ChatFeedBlankLog.write)(report)
            // A jump that lands blank again changes nothing the checks watch: look once more.
            scheduleBlankCheck(proxy: proxy)
        }
    }

    private func sync() {
        guard box.tracker.following != isFollowing else { return }
        isFollowing = box.tracker.following
        follow.onFollowingChange?(isFollowing)
    }

    /// Shown once the reader has scrolled away from the bottom; jumping follows again.
    @ViewBuilder
    private func jumpButton(proxy: ScrollViewProxy) -> some View {
        if !isFollowing {
            Button { jumpToLatest(proxy) } label: {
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

    /// The same way down in space of its own under the feed (`ChatUIStyle.jumpButtonInStrip`). The strip changes the
    /// feed's height alone: the distance to the end, and with it `isFollowing`, stays as it was.
    private func jumpStrip(proxy: ScrollViewProxy) -> some View {
        Button { jumpToLatest(proxy) } label: {
            Image(systemName: "arrow.down")
                .font(.body.weight(.medium))
                .foregroundStyle(Color.accentColor)
                .frame(width: Self.jumpCircle, height: Self.jumpCircle)
                .background(Fill.card, in: Circle())
                .overlay { Circle().strokeBorder(.separator, lineWidth: 0.5) }
                .frame(width: Self.jumpStripHeight, height: Self.jumpStripHeight)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(Self.jumpLabel)
        .padding(.trailing, Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .trailing)
        .frame(height: Self.jumpStripHeight)
    }

    private var showsJumpStrip: Bool { style.jumpButtonInStrip && !isFollowing }

    private func jumpToLatest(_ proxy: ScrollViewProxy) {
        readerDid(.jumped)
        box.tracker.repinToLatest()
        sync()
        // A little longer than the animation.
        withAnimation(Motion.panel) { jumpToEnd(proxy, lasting: 0.3) }
    }

    private struct ContentFrameKey: PreferenceKey {
        static let defaultValue: CGRect? = nil
        static func reduce(value: inout CGRect?, nextValue: () -> CGRect?) {
            value = value ?? nextValue()
        }
    }
}
