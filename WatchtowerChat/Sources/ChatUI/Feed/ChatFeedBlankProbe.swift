import SwiftUI
import WatchtowerChatText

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
        /// The follow tracker's last measurement, for `unfollowed`.
        var scroll: ChatAutoScrollPolicy.Metrics?

        var isBlank: Bool { ChatFeedBlankProbe.isBlank(viewport: viewport, items: items) }

        var line: String {
            let laidOut = items.isEmpty
                ? "none"
                : "\(Int(items.map(\.minY).min() ?? 0))…\(Int(items.map(\.maxY).max() ?? 0))"
            return "event=\(event.rawValue) blank=\(isBlank) follows=\(follows) anchors=\(anchorsBottom) "
                + "compact=\(compact) messages=\(messageCount) items=\(items.count) "
                + "viewport=\(Int(viewport.minY))…\(Int(viewport.maxY))x\(Int(viewport.width)) laidOut=\(laidOut)"
                + (scroll.map {
                    " top=\(Int($0.contentTop)) height=\(Int($0.contentHeight)) distance=\(Int($0.distanceFromBottom))"
                } ?? "")
        }

        /// Stored by default: a blank, or the feed letting the bottom go.
        var isNotice: Bool { isBlank || event == .unfollowed }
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
        /// A following feed stayed blank with nothing laid out and its scroll was built again (`ChatFollowingScroll`);
        /// the line shows what it saw before.
        case rebuilt
        /// A following feed let the bottom go (`ChatFollowingScroll`): the reader scrolled up, a jump to a message, or
        /// content that moved under the scroll and read as one.
        case unfollowed
    }

    struct Trigger: Hashable {
        var conversation: Int64?
        var hasMessages: Bool
        var activations: Int
    }

    /// Feeds the check its geometry and the newest count without invalidating the view.
    final class Box {
        var viewport: CGRect = .zero
        var items: [CGRect] = []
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
            .onPreferenceChange(ChatFeedItemFramesKey.self) { frames in box.items = frames }
            .onChange(of: messageCount, initial: true) { _, count in box.messageCount = count }
            .onAppActivation { activations += 1 }
            .onDisappear { box.lastTrigger = nil }
            .task(id: trigger) {
                let event = Self.event(from: box.lastTrigger, lastEvent: box.lastEvent, to: trigger)
                box.lastTrigger = trigger
                box.lastEvent = event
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
        // A pane too small to hold a row past the feed's margins (collapsed, or still animating in) is not checked.
        guard box.messageCount > 0, box.viewport.width > 0, box.viewport.height >= Self.minimumViewport else {
            return
        }
        let report = Report(event: event, messageCount: box.messageCount, follows: follows,
                            anchorsBottom: anchorsBottom, compact: compact, viewport: box.viewport, items: box.items)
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

/// The global frames of the feed's laid-out items, for `ChatFeedBlankProbe`.
struct ChatFeedItemFramesKey: PreferenceKey {
    static let defaultValue: [CGRect] = []
    static func reduce(value: inout [CGRect], nextValue: () -> [CGRect]) {
        value.append(contentsOf: nextValue())
    }
}

/// Publishes an item's global frame, only inside a `ChatFeedView` (its rows also draw in panes with no probe).
private struct ChatFeedItemFrame: ViewModifier {
    @Environment(\.chatFeedMeasuresItems) private var measures

    func body(content: Content) -> some View {
        if measures {
            content.background(GeometryReader { geo in
                Color.clear.preference(key: ChatFeedItemFramesKey.self, value: [geo.frame(in: .global)])
            })
        } else {
            content
        }
    }
}

extension View {
    func chatFeedItemFrame() -> some View {
        modifier(ChatFeedItemFrame())
    }
}

/// Replaces the probe's wait and its log, and the repair's (`ChatFollowingScroll`) wait and log too (tests).
struct ChatFeedBlankHooks {
    var delay: Duration
    var sink: (ChatFeedBlankProbe.Report) -> Void
    /// Replaces `ChatFollowingScroll.reflowSettle`.
    var reflowSettle: Duration?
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
