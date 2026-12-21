import SwiftUI

/// Catches a feed that shows none of its content (#2543: a chat opened, switched to or come back to sometimes stays
/// blank until the reader scrolls up). A moment after each of those it compares the frames of what the feed laid out
/// with the feed's visible frame and, when nothing is on screen, writes one line to the unified log (subsystem
/// `WatchtowerChat`, category `FeedBlank`; `ChatFeedBlankLog`). A temporary probe: it comes out with the fix of #2543.
struct ChatFeedBlankProbe: ViewModifier {
    /// What one check found.
    struct Report: Equatable {
        var event: Event
        var messageCount: Int
        var follows: Bool
        var anchorsBottom: Bool
        var compact: Bool
        var viewport: CGRect
        /// The items SwiftUI has laid out (a lazy stack lays out only those near the visible part).
        var items: [CGRect]

        var isBlank: Bool { ChatFeedBlankProbe.isBlank(viewport: viewport, items: items) }

        var line: String {
            let laidOut = items.isEmpty
                ? "none"
                : "\(Int(items.map(\.minY).min() ?? 0))…\(Int(items.map(\.maxY).max() ?? 0))"
            return "event=\(event.rawValue) blank=\(isBlank) follows=\(follows) anchors=\(anchorsBottom) "
                + "compact=\(compact) messages=\(messageCount) items=\(items.count) "
                + "viewport=\(Int(viewport.minY))…\(Int(viewport.maxY))x\(Int(viewport.width)) laidOut=\(laidOut)"
        }
    }

    enum Event: String {
        /// The feed appeared (a chat opened, or its tab or pane came back).
        case appear
        /// The feed's first messages arrived after it appeared.
        case loaded
        /// Another conversation in a feed already on screen.
        case switched
        /// The app came back to the foreground.
        case active
        /// A following feed stayed blank and jumped to the bottom again (`ChatFollowingScroll`); the line shows what
        /// it saw before the jump.
        case repaired
    }

    struct Trigger: Hashable {
        var conversation: Int64?
        var hasMessages: Bool
        var activations: Int
    }

    /// Feeds the check its geometry and the newest count without invalidating the view.
    final class Box {
        var viewport: CGRect = .zero
        let shown = ChatFeedShownItems()
        var messageCount = 0
        /// The trigger of the last check while the feed stayed on screen; nil after it left.
        var lastTrigger: Trigger?
        /// The event of that trigger (an empty feed is not checked, so a switch to a conversation still loading
        /// passes its event on to the check its messages bring).
        var lastEvent = Event.appear
    }

    static let delay: Duration = .milliseconds(1500)
    static let minimumViewport: CGFloat = 60

    /// The conversation: the follow's id or the context's when the feed has one (Workchat's window and the phone's
    /// snapshots move their first message on every append), else the first message's id.
    let conversation: Int64?
    /// The conversation the feed's items are drawn for (`ChatFeedContext.shownConversationID`).
    let itemsConversation: Int64?
    let messageCount: Int
    let follows: Bool
    let anchorsBottom: Bool
    let compact: Bool
    @State private var box = Box()
    @State private var activations = 0
    @Environment(\.chatFeedBlankHooks) private var hooks

    func body(content: Content) -> some View {
        let trigger = Trigger(conversation: conversation, hasMessages: messageCount > 0, activations: activations)
        return content
            .environment(\.chatFeedMeasuresItems, true)
            .background(GeometryReader { geo in
                Color.clear
                    .onAppear { box.viewport = geo.frame(in: .global) }
                    .onChange(of: geo.frame(in: .global)) { _, frame in box.viewport = frame }
            })
            .modifier(ChatFeedItemsReader(shown: box.shown, conversation: itemsConversation))
            .onChange(of: messageCount, initial: true) { _, count in box.messageCount = count }
            .onAppActivation { activations += 1 }
            .onDisappear { box.lastTrigger = nil }
            .task(id: trigger) {
                let event = Self.event(from: box.lastTrigger, lastEvent: box.lastEvent, to: trigger)
                box.lastTrigger = trigger
                box.lastEvent = event
                hooks?.started?(event)
                try? await Task.sleep(for: hooks?.delay ?? Self.delay)
                guard !Task.isCancelled else { return }
                check(event)
            }
    }

    static func event(from last: Trigger?, lastEvent: Event = .appear, to trigger: Trigger) -> Event {
        guard let last else { return .appear }
        if last.activations != trigger.activations { return .active }
        // Only a change between two known conversations is a switch (a new chat adopts its id while still empty).
        if last.conversation != nil, last.conversation != trigger.conversation { return .switched }
        // An empty feed was never checked: its messages arriving carry the event that left it empty (a feed whose
        // key is its first message id only gets one once messages arrive).
        if !last.hasMessages, trigger.hasMessages { return lastEvent == .appear ? .loaded : lastEvent }
        return .loaded
    }

    private func check(_ event: Event) {
        hooks?.checked?(event)
        // A pane too small to hold a row past the feed's margins (collapsed, or still animating in) is not checked.
        guard box.messageCount > 0, box.viewport.width > 0, box.viewport.height >= Self.minimumViewport else {
            return
        }
        let report = Report(event: event, messageCount: box.messageCount, follows: follows,
                            anchorsBottom: anchorsBottom, compact: compact, viewport: box.viewport, items: box.shown.frames)
        (hooks?.sink ?? ChatFeedBlankLog.write)(report)
    }

    /// No laid-out item reaches into the visible frame (a thin sliver of one does not count as content).
    static func isBlank(viewport: CGRect, items: [CGRect]) -> Bool {
        !items.contains { item in
            let shared = item.intersection(viewport)
            return !shared.isNull && shared.height >= 4 && shared.width > 0
        }
    }
}

/// A laid-out item of the feed: its global frame, and the conversation it was drawn for.
struct ChatFeedItem: Equatable {
    var conversation: Int64?
    var frame: CGRect
}

extension [ChatFeedItem] {
    /// The frames of the items drawn for `conversation`. After a switch macOS 26 keeps some rows of the last
    /// conversation in the lazy stack, hidden, and they go on publishing: a blank feed would pass for a full one.
    func frames(of conversation: Int64?) -> [CGRect] {
        compactMap { $0.conversation == conversation ? $0.frame : nil }
    }
}

/// What a blank check reads: the items last published, and the conversation on screen. They are matched when the check
/// looks: a switch to a conversation that lays nothing out may publish nothing new.
final class ChatFeedShownItems {
    fileprivate var published: [ChatFeedItem] = []
    fileprivate var conversation: Int64?

    var frames: [CGRect] { published.frames(of: conversation) }
}

/// Keeps `shown` up to date with the items inside; `changed` runs after each change.
struct ChatFeedItemsReader: ViewModifier {
    let shown: ChatFeedShownItems
    let conversation: Int64?
    var changed: () -> Void = {}

    func body(content: Content) -> some View {
        content
            .onPreferenceChange(ChatFeedItemFramesKey.self) { items in
                shown.published = items
                shown.conversation = conversation
                changed()
            }
            .onChange(of: conversation, initial: true) { _, conversation in
                shown.conversation = conversation
                changed()
            }
    }
}

/// The feed's laid-out items, for `ChatFeedBlankProbe`.
struct ChatFeedItemFramesKey: PreferenceKey {
    static let defaultValue: [ChatFeedItem] = []
    static func reduce(value: inout [ChatFeedItem], nextValue: () -> [ChatFeedItem]) {
        value.append(contentsOf: nextValue())
    }
}

/// Publishes an item's global frame, only inside a `ChatFeedView` (its rows also draw in panes with no probe).
private struct ChatFeedItemFrame: ViewModifier {
    /// Handed to the row, not read from the environment: that also changes for a row the stack has dropped.
    let conversation: Int64?
    @Environment(\.chatFeedMeasuresItems) private var measures

    func body(content: Content) -> some View {
        if measures {
            content.background(GeometryReader { geo in
                Color.clear.preference(key: ChatFeedItemFramesKey.self,
                                       value: [ChatFeedItem(conversation: conversation, frame: geo.frame(in: .global))])
            })
        } else {
            content
        }
    }
}

extension View {
    func chatFeedItemFrame(of conversation: Int64?) -> some View {
        modifier(ChatFeedItemFrame(conversation: conversation))
    }
}

/// Replaces the probe's wait and its log, and the repair's (`ChatFollowingScroll`) wait and log too (tests).
struct ChatFeedBlankHooks {
    var delay: Duration
    var sink: (ChatFeedBlankProbe.Report) -> Void
    /// A probe check started (its event decided, its wait begun), on the main actor in trigger order.
    var started: ((ChatFeedBlankProbe.Event) -> Void)?
    /// A probe check's wait ended and it looked at the feed, whether or not it wrote a report.
    var checked: ((ChatFeedBlankProbe.Event) -> Void)?
    /// A repair check (`ChatFollowingScroll`) ended.
    var repairChecked: ((RepairCheck) -> Void)?

    /// What a repair check saw and left behind.
    struct RepairCheck {
        var following: Bool
        var viewport: CGRect
        var items: [CGRect]
        /// The feed is blank and follows: the spell goes on.
        var blank: Bool
        /// A repair is pending.
        var pending: Bool
        /// The spell's budget has a jump left.
        var canRepair: Bool
    }
}

private struct ChatFeedBlankHooksKey: EnvironmentKey {
    static let defaultValue: ChatFeedBlankHooks? = nil
}

private struct ChatFeedMeasuresItemsKey: EnvironmentKey {
    static let defaultValue = false
}

extension EnvironmentValues {
    var chatFeedBlankHooks: ChatFeedBlankHooks? {
        get { self[ChatFeedBlankHooksKey.self] }
        set { self[ChatFeedBlankHooksKey.self] = newValue }
    }

    var chatFeedMeasuresItems: Bool {
        get { self[ChatFeedMeasuresItemsKey.self] }
        set { self[ChatFeedMeasuresItemsKey.self] = newValue }
    }
}
