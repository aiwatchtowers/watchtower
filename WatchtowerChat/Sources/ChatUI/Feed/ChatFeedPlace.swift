import ChatWire
import Foundation
import SwiftUI

/// One feed's reading place: `ChatPlaceRestore` says where the feed opens, `ChatReadingPlaceKeeper` notes where its
/// reader is. `ChatFollowingScroll` tells it of each change and carries out the answer.
@MainActor
final class ChatFeedPlace {
    /// What a feed with a place watches.
    struct Shown: Equatable {
        struct Message: Equatable {
            /// Nil for a row with a name of its own.
            let id: Int64?
            let writtenAt: Date?
            private let ownName: String?

            init(id: Int64, writtenAt: Date?) {
                self.id = id
                self.writtenAt = writtenAt
                ownName = nil
            }

            init(name: String, writtenAt: Date?) {
                id = nil
                self.writtenAt = writtenAt
                ownName = name
            }

            /// Made only when it is read: a feed compares its messages on every update.
            var name: String { ownName ?? id.map(ChatFeedLayout.rowID) ?? "" }
        }

        let key: String
        let store: ObjectIdentifier
        let isInSight: Bool
        /// A search hit; the pager's focus is none.
        let focus: Int64?
        /// The messages that have a row, oldest first. The approvals row is left out: it is always the last one, so it
        /// says nothing of what is new.
        let messages: [Message]
        let hasEarlier: Bool
        let isTurnRunning: Bool
        let liveReplyName: String?
        var hasOrderedIDs = true
    }

    enum Answer: Equatable {
        /// What the feed does without a place.
        case asUsual
        case nothing
        /// What it does on opening without a place.
        case end
        case place(item: String, hidden: CGFloat)
        /// The feed stands at its place already.
        case here
        case focus(Int64)
    }

    /// What the keeper reads the place against.
    private final class Content {
        var names: Set<String> = []
        var newest: String?
        var isTurnRunning = false
        /// The feed went to a search hit and has not rested since. A scroll of the reader's does not end it: SwiftUI
        /// lands its jump once more, which looks the same.
        var isFreshAtHit = false
    }

    private let scroll: BottomUpPlace
    private let now: () -> Date
    private let content: Content
    private let keeper: ChatReadingPlaceKeeper
    private let read: () -> ChatReadingPlaceKeeper.Reading?
    private var place: ChatReadingPlace?
    /// The opening under way or done; nil for a feed nobody sees.
    private var restore: ChatPlaceRestore?
    /// The record `restore` opened with.
    private var openedRecord: ChatReadingPlaceRecord?
    /// The hold the keeper was given last: it may end an unfinished one by itself.
    private var hold = ChatReadingPlaceKeeper.Hold.none
    /// The row the feed is on its way to. Until it is there nothing is captured, whatever the restore allows then.
    private var landingOn: String? {
        didSet { if oldValue != nil, landingOn == nil { endedLanding = true } }
    }
    /// A landing ended and the keeper does not know yet.
    private var endedLanding = false
    var isLanding: Bool { landingOn != nil }
    /// The feed may still go to a place: its end on screen is not yet what the chat opens at.
    var isRestoring: Bool { isLanding || restore?.isOnItsWay == true }
    private var isAtEnd = false
    /// The feed opened away from its end (at a place, at a search hit, or with pages on their way to a place) and has
    /// not stood at its end since, the landing over (decision 455): the newest reply stays unread until the reader gets
    /// there. An opening at the end holds nothing.
    private(set) var holdsRead = false {
        didSet { if holdsRead != oldValue { onHoldsRead?(holdsRead) } }
    }
    /// Told each change of `holdsRead` (`ChatFeedContext.onReadHold`).
    var onHoldsRead: ((Bool) -> Void)?
    /// Told when `isRestoring` may have changed with no change of the feed: a loading still on its way at the 3 s (#3463).
    var onRestoringChanged: (() -> Void)?
    private let schedule: ChatPlaceSchedule
    /// When the current opening began, and the end of its 3 s while a loading is on its way.
    private var openedAt: Date?
    private var cancelDeadline: (() -> Void)?
    /// Loads the page a place further back needs (`ChatFeedContext.loadEarlierPage`).
    var loadPage: (@MainActor () async -> ChatEarlierOutcome)?
    /// Counts the openings: a page asked for by an earlier one, or before the feed left, moves nothing.
    private var opening = 0
    /// What the feed showed last: a page's answer is stepped against it.
    private var shown: Shown?

    init(scroll: BottomUpPlace, clock: ChatPlaceClock) {
        let content = Content()
        self.scroll = scroll
        self.content = content
        now = clock.now
        schedule = clock.schedule
        let read = { [weak scroll] () -> ChatReadingPlaceKeeper.Reading? in
            guard let newest = content.newest, let scroll, let offset = scroll.offset,
                  let top = scroll.topmost(among: content.names, newest: newest) else { return nil }
            return .init(item: top.name, hidden: top.hidden, newest: newest, atEnd: offset <= 1 && !content.isTurnRunning)
        }
        self.read = read
        keeper = ChatReadingPlaceKeeper(schedule: clock.schedule, now: clock.now) {
            content.isFreshAtHit = false
            return read()
        }
        scroll.onChange = { [weak self] in
            self?.keeper.changed()
            self?.noteEnd()
        }
    }

    var isInSight: Bool { keeper.isInSight }

    /// The feed was mounted, shown again or changed. `isOpening`: it has no state before this one.
    func change(from old: Shown?, to new: Shown, at place: ChatReadingPlace, isOpening: Bool) -> Answer {
        let isNewChat = isOpening || old?.key != new.key || old?.store != new.store
        // Before `note`: the place is read against the rows its reader saw. When others come in the same update, the
        // frames may be theirs already, and the last place noted stays. A hit is no place until the feed has rested there.
        if !isNewChat, !new.isInSight, !content.isFreshAtHit,
           old?.messages == new.messages, old?.liveReplyName == new.liveReplyName {
            keeper.captureWaiting()
        }
        // The iPhone mounts a covered feed again on the way back, a moment before it is in sight: it stands where it did.
        let wasShown = shown?.key == new.key && shown?.store == new.store
        self.place = place
        note(new)
        shown = new
        guard new.isInSight else {
            keeper.isInSight = false
            scroll.holdsAtEnd = true
            restore = nil
            opening += 1
            dropDeadline()
            landingOn = nil
            // A covered pane does not move, nor waits to; the next return decides afresh.
            scroll.stopLanding()
            scroll.dropRelease()
            guard isNewChat, !wasShown else { return .nothing }
            // Another chat, at its end: the last one's hold is not its own.
            holdsRead = false
            keeper.show(place)
            return .end
        }
        scroll.holdsAtEnd = false
        let isFresh = isNewChat || restore == nil
        guard isFresh || (new.focus != nil && new.focus != old?.focus) else {
            keeper.changed()
            let rows = input(new, at: now())
            let wasLoading = restore?.isLoading == true
            // A capture may have replaced the record since the opening: the pages look for its place, and a page must find
            // this one unchanged (#3462).
            let current = place.store.record(for: place.key)
            if !wasLoading, let current { restore?.aim(at: current) }
            var step = restore?.step(rows)
            // The rows that came no longer reach back to the place.
            let startsLoading = step == .loadEarlier && !wasLoading
            if startsLoading { openedRecord = current }
            // Its row went on the way: the feed goes to its end, also while the page that may bring it back loads.
            let rowWent = !startsLoading && landingOn.map { !content.names.contains($0) } ?? false
            if rowWent { step = restore?.rowWent(rows) }
            defer {
                giveHold()
                noteRead()
                armDeadline()
            }
            return answer(step, isFresh: rowWent || startsLoading)
        }
        // A gesture of the last chat's is over for this one: its restore does not give way to it. Its hold is not this
        // chat's either: this opening tells its own.
        if isNewChat {
            scroll.newOpening()
            holdsRead = false
        }
        keeper.show(place)
        keeper.isInSight = true
        // It also drops a capture that is waiting: the feed is leaving that place.
        keeper.hold = .restoring
        hold = .restoring
        let openedAt = now()
        opening += 1
        self.openedAt = openedAt
        dropDeadline()
        content.isFreshAtHit = false
        openedRecord = place.store.record(for: place.key)
        restore = ChatPlaceRestore(record: openedRecord, openedAt: openedAt)
        let step = restore?.step(input(new, at: openedAt))
        var answer = answer(step, isFresh: isFresh)
        // The same feed back in sight, and nothing moved it. In a tall footer the place does not tell how far down the
        // reader was, so a restore would move the text.
        if !isNewChat, case let .place(item, hidden) = answer, let now = read(), now.item == item, abs(now.hidden - hidden) < 1 {
            answer = .here
            landingOn = nil
        }
        isAtEnd = answer == .end || (scroll.offset ?? 0) <= 1
        keeper.atEndChanged(isAtEnd)
        giveHold()
        noteRead()
        armDeadline()
        return answer
    }

    /// A loading on its way is over at the 3 s, whether or not its rows come by then (#3463): the host is told, as the
    /// rows would tell it.
    private func armDeadline() {
        guard cancelDeadline == nil, restore?.isOnItsWay == true, let openedAt else { return }
        let armed = opening
        let delay = max(0, openedAt.addingTimeInterval(ChatPlaceRestore.jumpWindow).timeIntervalSince(now()))
        cancelDeadline = schedule(delay) { [weak self] in
            guard let self else { return }
            cancelDeadline = nil
            guard armed == opening, restore?.isOnItsWay == true, let shown else { return }
            if restore?.step(input(shown, at: now())) == .loadEarlier { askPage() }
            giveHold()
            noteRead()
            onRestoringChanged?()
        }
    }

    private func dropDeadline() {
        cancelDeadline?()
        cancelDeadline = nil
    }

    private func answer(_ step: ChatPlaceRestore.Step?, isFresh: Bool) -> Answer {
        switch step {
        case let .place(item, hidden):
            landingOn = item
            holdsRead = true
            return .place(item: item, hidden: hidden)
        case let .focus(id):
            landingOn = ChatFeedLayout.rowID(id)
            content.isFreshAtHit = true
            holdsRead = true
            return .focus(id)
        case .end:
            landingOn = nil
            return .end
        case .loadEarlier:
            landingOn = nil
            holdsRead = true
            askPage()
            // The end stays while the pages load; the rows they bring keep what is shown in place.
            return isFresh ? .end : .asUsual
        case .wait, .stay, nil:
            // A hit whose page is on its way may still take the feed up (fix round 1 F2).
            if restore?.isWaitingForFocus == true { holdsRead = true }
            guard isFresh else { return .asUsual }
            landingOn = nil
            return .end
        }
    }

    /// The jump to the place or the hit is over. True when the feed could not get there and is to go to its end.
    func ended(_ landing: BottomUpPlace.Landing) -> Bool {
        guard landingOn != nil else { return false }
        landingOn = nil
        switch landing {
        case .failed: restore?.failed()
        // Where the reader's hold left the feed is the opening's, not theirs: their first step (`reader`) is. The hold
        // took the feed off the hit, so a cover captures where it is (fix round 2 G3).
        case .yielded:
            restore?.yielded()
            content.isFreshAtHit = false
        case .landed, .interrupted: break
        }
        giveHold()
        noteRead()
        return landing == .failed
    }

    /// True when the reader gave up a focus that was still loading.
    @discardableResult
    func reader(_ act: ChatPlaceRestore.ReaderAct) -> Bool {
        guard let before = restore else { return false }
        // Typing leaves the text where it is.
        if act != .typed {
            landingOn = nil
            keeper.readerActed()
        }
        // A send or Jump to latest is the reader's own move off a hit, unlike a scroll, which may be SwiftUI landing its
        // jump again: where it takes the feed is their place (fix round 1 F1).
        if act == .sent || act == .jumped { content.isFreshAtHit = false }
        restore?.reader(act)
        giveHold()
        noteEnd()
        noteRead()
        return !before.abandonsFocus && restore?.abandonsFocus == true
    }

    /// The host took the feed to its end with nobody looking: there the reader finds it.
    func forget() {
        place.map { $0.store.forget($0.key) }
    }

    /// The feed leaves the screen; `change` opens it again.
    func leave() {
        keeper.leave()
        scroll.stopLanding()
        restore = nil
        landingOn = nil
        opening += 1
        dropDeadline()
    }

    /// The restore asked for an earlier page. Its rows reach the feed as a change, which goes to the place in the same
    /// update as the rows are laid out; the answer itself only says whether to ask again or stop.
    private func askPage() {
        guard let loadPage else {
            // A host that cannot page keeps the record for an opening that can.
            restore?.paged(.failed)
            return
        }
        let asked = opening
        Task { [weak self] in
            // The reader may have acted, or the feed left, in the update that asked.
            guard self?.isLoading(for: asked) == true else { return }
            let outcome = await loadPage()
            self?.paged(outcome, opening: asked)
        }
    }

    private func isLoading(for asked: Int) -> Bool { asked == opening && restore?.isLoading == true }

    private func paged(_ outcome: ChatEarlierOutcome, opening asked: Int) {
        guard isLoading(for: asked), let shown else { return }
        restore?.paged(outcome)
        // The page's rows came first, with no answer to ask again on.
        if restore?.step(input(shown, at: now())) == .loadEarlier { askPage() }
        giveHold()
        noteRead()
    }

    /// The host keeps no place any more.
    func end() {
        leave()
        scroll.onChange = nil
        scroll.onReaderScroll = nil
        scroll.holdsAtEnd = false
    }

    private func giveHold() {
        guard let restore else { return }
        let next = landingOn == nil ? restore.hold : .restoring
        let freed = next != hold && next == .none
        if next != hold {
            hold = next
            keeper.hold = next
        }
        // Nothing was scheduled while the hold lasted (a landing, a loading that stopped short of the place).
        if endedLanding || freed { keeper.changed() }
        endedLanding = false
    }

    private func noteEnd() {
        defer { noteRead() }
        guard let offset = scroll.offset, (offset <= 1) != isAtEnd else { return }
        isAtEnd.toggle()
        keeper.atEndChanged(isAtEnd)
    }

    /// The reader is at the end in sight, with no landing, page or search hit on its way that may still take the feed up.
    /// A covered feed laid out at its end is no reader there (fix round 1 F3).
    private func noteRead() {
        if holdsRead, isAtEnd, keeper.isInSight, !isRestoring, restore?.isWaitingForFocus != true { holdsRead = false }
    }

    private func note(_ new: Shown) {
        content.names = Set(new.messages.map(\.name))
        if let name = new.liveReplyName { content.names.insert(name) }
        content.newest = new.liveReplyName ?? new.messages.last?.name
        content.isTurnRunning = new.isTurnRunning
    }

    private func input(_ new: Shown, at now: Date) -> ChatPlaceRestore.Input {
        var rows = new.messages.map { ChatPlaceRestore.Row(name: $0.name, id: $0.id, writtenAt: $0.writtenAt) }
        if let name = new.liveReplyName, !rows.contains(where: { $0.name == name }) {
            rows.append(.init(name: name, id: nil, writtenAt: now))
        }
        // The keeper ends an unfinished hold by itself after 15 s at the end, a moment before it captures.
        let isRecordKept = keeper.hold != .none && place.map { $0.store.record(for: $0.key) } == openedRecord
        return .init(rows: rows, hasEarlier: new.hasEarlier, focus: new.focus, now: now, hasOrderedIDs: new.hasOrderedIDs,
                     isRecordKept: isRecordKept)
    }
}

/// What a feed's reading place takes the time from (tests drive it by hand).
struct ChatPlaceClock {
    var schedule: ChatPlaceSchedule
    var now: () -> Date
}

private struct ChatPlaceClockKey: EnvironmentKey {
    static let defaultValue: ChatPlaceClock? = nil
}

extension EnvironmentValues {
    /// Nil: the main run loop and the system's clock.
    var chatPlaceClock: ChatPlaceClock? {
        get { self[ChatPlaceClockKey.self] }
        set { self[ChatPlaceClockKey.self] = newValue }
    }
}

/// Watches the reader's typing in a view of its own: reading the counter in the feed would draw the feed again on every
/// letter.
struct ChatEditsWatcher: View {
    let reader: ChatReaderSignals
    let onEdit: () -> Void

    var body: some View {
        Color.clear.onChange(of: reader.edits()) { onEdit() }
    }
}
