import SwiftUI

/// Catches a feed that shows none of its rows (#2543: a chat opened, switched to or come back to sometimes stays blank
/// until the reader scrolls up). A moment after each of those it compares the rows SwiftUI laid out with the feed's
/// visible frame and, when none of them is on screen, writes one line to the unified log (subsystem `WatchtowerChat`,
/// category `FeedBlank`): what happened, how many rows exist and where they sit against the viewport.
/// Read it with `log show --last 1d --predicate 'subsystem == "WatchtowerChat" AND category == "FeedBlank"'`.
struct ChatFeedBlankProbe: ViewModifier {
    /// What the check found; the log keeps a blank one at `notice` (an ok one at `info`, not stored by default).
    struct Report: Equatable {
        var event: Event
        var messageCount: Int
        var follows: Bool
        var viewport: CGRect
        /// The rows SwiftUI has laid out (a lazy stack lays out only those near the visible part).
        var rows: [CGRect]

        var isBlank: Bool { ChatFeedBlankProbe.isBlank(viewport: viewport, rows: rows) }

        var line: String {
            let laidOut = rows.isEmpty
                ? "none"
                : "\(Int(rows.map(\.minY).min() ?? 0))…\(Int(rows.map(\.maxY).max() ?? 0))"
            return "event=\(event.rawValue) blank=\(isBlank) follows=\(follows) messages=\(messageCount) "
                + "rows=\(rows.count) viewport=\(Int(viewport.minY))…\(Int(viewport.maxY))x\(Int(viewport.width)) "
                + "laidOut=\(laidOut)"
        }
    }

    enum Event: String {
        /// The feed appeared (a chat opened, or its tab or pane came back).
        case appear
        /// Another conversation, or its first messages, arrived in a feed already on screen.
        case switched
        /// The app came back to the foreground.
        case active
    }

    /// Feeds the check its geometry without invalidating the view.
    final class Box {
        var viewport: CGRect = .zero
        var rows: [CGRect] = []
        /// The trigger of the last check while the feed stayed on screen; nil after it left.
        var lastTrigger: Trigger?
    }

    static let delay: Duration = .milliseconds(1500)

    /// The conversation shown (nil when the feed does not say) and its first message: a change of either is a switch
    /// (the first message also changes when a conversation's messages arrive after the feed opened).
    let conversationID: Int64?
    let firstMessageID: Int64?
    let messageCount: Int
    let follows: Bool
    @State private var box = Box()
    @State private var activations = 0
    @Environment(\.scenePhase) private var scenePhase
    @Environment(\.chatFeedBlankHooks) private var hooks

    struct Trigger: Hashable {
        var conversationID: Int64?
        var firstMessageID: Int64?
        var activations: Int
    }

    func body(content: Content) -> some View {
        content
            .background(GeometryReader { geo in
                Color.clear
                    .onAppear { box.viewport = geo.frame(in: .global) }
                    .onChange(of: geo.frame(in: .global)) { _, frame in box.viewport = frame }
            })
            .onPreferenceChange(ChatFeedRowFramesKey.self) { frames in box.rows = frames }
            .onChange(of: scenePhase) { _, phase in
                if phase == .active { activations += 1 }
            }
            .onDisappear { box.lastTrigger = nil }
            .task(id: Trigger(conversationID: conversationID, firstMessageID: firstMessageID, activations: activations)) {
                let trigger = Trigger(conversationID: conversationID, firstMessageID: firstMessageID,
                                      activations: activations)
                let event: Event = switch box.lastTrigger {
                case nil: .appear
                case let last? where last.activations != trigger.activations: .active
                default: .switched
                }
                box.lastTrigger = trigger
                try? await Task.sleep(for: hooks?.delay ?? Self.delay)
                guard !Task.isCancelled else { return }
                check(event)
            }
    }

    private func check(_ event: Event) {
        guard messageCount > 0, box.viewport.height > 0 else { return }
        let report = Report(event: event, messageCount: messageCount, follows: follows, viewport: box.viewport,
                            rows: box.rows)
        (hooks?.sink ?? ChatFeedBlankLog.write)(report)
    }

    /// No laid-out row reaches into the visible frame (a thin sliver of a row does not count as content).
    static func isBlank(viewport: CGRect, rows: [CGRect]) -> Bool {
        !rows.contains { row in
            let shared = row.intersection(viewport)
            return !shared.isNull && shared.height >= 4
        }
    }
}

/// The global frames of the feed's laid-out rows, for `ChatFeedBlankProbe`.
struct ChatFeedRowFramesKey: PreferenceKey {
    static let defaultValue: [CGRect] = []
    static func reduce(value: inout [CGRect], nextValue: () -> [CGRect]) {
        value.append(contentsOf: nextValue())
    }
}

extension View {
    /// Publishes this row's global frame to `ChatFeedBlankProbe`.
    func chatFeedRowFrame() -> some View {
        background(GeometryReader { geo in
            Color.clear.preference(key: ChatFeedRowFramesKey.self, value: [geo.frame(in: .global)])
        })
    }
}

/// Replaces the probe's wait and its log (tests).
struct ChatFeedBlankHooks {
    var delay: Duration
    var sink: (ChatFeedBlankProbe.Report) -> Void
}

private struct ChatFeedBlankHooksKey: EnvironmentKey {
    static let defaultValue: ChatFeedBlankHooks? = nil
}

extension EnvironmentValues {
    var chatFeedBlankHooks: ChatFeedBlankHooks? {
        get { self[ChatFeedBlankHooksKey.self] }
        set { self[ChatFeedBlankHooksKey.self] = newValue }
    }
}
