import SwiftUI

/// One row of a `BottomUpRowsScroll`: the name its item has (`bottomUpItem(name:)`) and when it was written.
public struct BottomUpRow: Equatable, Sendable {
    public let name: String
    public let writtenAt: Date?

    public init(name: String, writtenAt: Date?) {
        self.name = name
        self.writtenAt = writtenAt
    }
}

/// A `BottomUpScroll` of rows a host draws itself (the phone's session chats) that opens where its reader left it, by
/// the same rules as `ChatFeedView` (`ChatFeedPlace`). With no `readingPlace` it opens at its newest end and keeps no
/// place. A place outside its rows opens the end.
public struct BottomUpRowsScroll<Content: View>: View {
    let readingPlace: ChatReadingPlace?
    let isInSight: Bool
    let reader: ChatReaderSignals
    let rows: [BottomUpRow]
    let isPartial: Bool
    let isTurnRunning: Bool
    let onPlaceReached: () -> Void
    let onRestoring: (Bool) -> Void
    let content: () -> Content

    @State private var box = Box()
    @Environment(\.chatPlaceClock) private var placeClock
    private static var endID: String { "bottom-up-rows-end" }

    @MainActor
    private final class Box {
        let place = BottomUpPlace()
        /// Nil for a feed whose host keeps no reading place.
        var reading: ChatFeedPlace?
        /// What `onRestoring` was told last.
        private var isRestoring = false

        func tellRestoring(_ onRestoring: (Bool) -> Void) {
            let isRestoring = reading?.isRestoring == true
            guard isRestoring != self.isRestoring else { return }
            self.isRestoring = isRestoring
            onRestoring(isRestoring)
        }
    }

    /// `rows` oldest first, without the host's own items around them (cards, lines on their way). `isPartial`: only the
    /// newest ones so far, and the earlier ones follow by themselves. `isTurnRunning`: the newest row's text may still
    /// grow, so a reader at its end has not read it all. `onPlaceReached`: the feed opened at a place, so its newest
    /// row may never come on screen. `onRestoring`: the feed is on its way to a place, or that is over; a place that is
    /// reached is told first.
    public init(
        readingPlace: ChatReadingPlace?,
        isInSight: Bool,
        reader: ChatReaderSignals,
        rows: [BottomUpRow],
        isPartial: Bool = false,
        isTurnRunning: Bool = false,
        onPlaceReached: @escaping () -> Void,
        onRestoring: @escaping (Bool) -> Void = { _ in },
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.readingPlace = readingPlace
        self.isInSight = isInSight
        self.reader = reader
        self.rows = rows
        self.isPartial = isPartial
        self.isTurnRunning = isTurnRunning
        self.onPlaceReached = onPlaceReached
        self.onRestoring = onRestoring
        self.content = content
    }

    public var body: some View {
        ScrollViewReader { proxy in
            BottomUpScroll(endID: Self.endID, shortAtBottom: true, scrollSpace: "bottom-up-rows", place: box.place, content: content)
                .onChange(of: shown, initial: true) { old, new in update(from: old, to: new, proxy: proxy) }
                .onChange(of: Sends(key: readingPlace?.key, count: reader.ownSends, isInSight: isInSight)) { old, new in
                    guard old.key == new.key, new.count > old.count else { return }
                    // A feed nobody saw until this update: the chat may close before the end is captured.
                    if !old.isInSight || !new.isInSight { box.reading?.forget() }
                    box.reading?.reader(.sent)
                    box.tellRestoring(onRestoring)
                    goToEnd(proxy)
                }
                .onDisappear {
                    box.reading?.leave()
                    box.tellRestoring(onRestoring)
                }
                .background {
                    // Another chat has a composer, and a count, of its own.
                    if let place = readingPlace {
                        ChatEditsWatcher(reader: reader) {
                            box.reading?.reader(.typed)
                            box.tellRestoring(onRestoring)
                        }
                        .id(place.key)
                    }
                }
        }
    }

    private struct Sends: Equatable {
        let key: String?
        let count: Int
        let isInSight: Bool
    }

    private var shown: ChatFeedPlace.Shown? {
        readingPlace.map { place in
            .init(
                key: place.key, store: ObjectIdentifier(place.store), isInSight: isInSight, focus: nil,
                messages: rows.map { .init(name: $0.name, writtenAt: $0.writtenAt) },
                hasEarlier: isPartial, isTurnRunning: isTurnRunning, liveReplyName: nil, hasOrderedIDs: false
            )
        }
    }

    /// `old == new`: the feed is mounted or shown again.
    private func update(from old: ChatFeedPlace.Shown?, to new: ChatFeedPlace.Shown?, proxy: ScrollViewProxy) {
        defer { box.tellRestoring(onRestoring) }
        guard let new, let readingPlace else {
            box.reading?.end()
            box.reading = nil
            return
        }
        let reading = box.reading ?? ChatFeedPlace(
            scroll: box.place, clock: placeClock ?? ChatPlaceClock(schedule: ChatPlaceTimer.main, now: Date.init)
        )
        box.reading = reading
        // Nothing to ask for: the earlier rows are on their way, and the restore waits for them as for a page.
        reading.loadPage = { .loaded }
        box.place.onReaderScroll = { [weak box, onRestoring] in
            box?.reading?.reader(.scrolled)
            box?.tellRestoring(onRestoring)
        }
        // A loading that stalls is over at the 3 s with no change to tell it (#3463).
        reading.onRestoringChanged = { [weak box, onRestoring] in box?.tellRestoring(onRestoring) }
        switch reading.change(from: old, to: new, at: readingPlace, isOpening: old == new) {
        case .asUsual, .nothing, .focus: break
        case .end: goToEnd(proxy)
        case .here: onPlaceReached()
        case let .place(item, hidden):
            let isLaidOut = box.place.show(item, hidden: hidden) { [weak reading] landing in
                defer { box.tellRestoring(onRestoring) }
                if reading?.ended(landing) == true { return goToEnd(proxy) }
                if landing == .landed { onPlaceReached() }
            }
            if !isLaidOut { proxy.scrollTo(item, anchor: .bottom) }
        }
    }

    private func goToEnd(_ proxy: ScrollViewProxy) {
        box.place.willJump(toEnd: true)
        proxy.scrollTo(Self.endID, anchor: .top)
    }
}
