import AppKit
import ChatUI
import SwiftUI
import WatchtowerCore

/// The names the Mac's kept chats have in the store of reading places. A chat that is not kept has none, and its feed
/// opens at the end.
enum ChatReadingPlaceKey {
    /// A stored conversation, whichever screen shows it.
    static func conversation(_ id: Int64) -> String { "chat:\(id)" }

    /// `isKept`: the chat's rows outlive its engine (`ChatSurfaceSpec.persistence`).
    static func embedded(_ key: EmbeddedChatKey, isKept: Bool) -> String? {
        guard isKept else { return nil }
        return key.conversationID.map(conversation) ?? "context:\(key.contextType):\(key.contextID)"
    }

    static func session(_ id: Int64) -> String { "session:\(id)" }
}

extension AppState {
    /// The open workspace's reading places; nil before its database is open, or without its scope.
    var readingPlaceStore: ChatReadingPlaceStore? {
        databaseManager?.savedStateScope.map { readingPlaces.store(scope: $0) }
    }
}

/// Whether the reader can see a feed (spec 2026-12-20-chat-reading-place §5.7).
enum ChatFeedSight {
    struct Window: Equatable {
        var isVisible: Bool
        var isMiniaturized: Bool
        /// `occlusionState` has `.visible`: some part of the window is not covered.
        var isUncovered: Bool
    }

    static func isInSight(window: Bool, underHelper: Bool) -> Bool { window && !underHelper }

    static func isInSight(_ window: Window, appHidden: Bool) -> Bool {
        window.isVisible && !window.isMiniaturized && window.isUncovered && !appHidden
    }
}

/// Where a feed's window state is read from (tests give the state by hand).
struct ChatFeedWindowReading {
    var center = NotificationCenter.default
    var window: @MainActor (NSWindow) -> ChatFeedSight.Window = {
        .init(isVisible: $0.isVisible, isMiniaturized: $0.isMiniaturized, isUncovered: $0.occlusionState.contains(.visible))
    }
    var isAppHidden: @MainActor () -> Bool = { NSApp?.isHidden ?? false }
}

private struct ChatFeedWindowReadingKey: EnvironmentKey {
    static let defaultValue = ChatFeedWindowReading()
}

extension EnvironmentValues {
    var chatFeedWindowReading: ChatFeedWindowReading {
        get { self[ChatFeedWindowReadingKey.self] }
        set { self[ChatFeedWindowReadingKey.self] = newValue }
    }
}

extension View {
    /// Tells whether the window this feed is in can be seen. Unlike `UIVisibilityCenter` it asks one window: a feed under
    /// a full-screen window is not read because another window of the app is.
    func feedInSight(_ inSight: Binding<Bool>) -> some View { modifier(ChatFeedInSight(inSight: inSight)) }
}

private struct ChatFeedInSight: ViewModifier {
    @Binding var inSight: Bool
    @Environment(\.chatFeedWindowReading) private var reading

    func body(content: Content) -> some View {
        content.background(ChatFeedWindowProbe(reading: reading) { if inSight != $0 { inSight = $0 } })
    }
}

private struct ChatFeedWindowProbe: NSViewRepresentable {
    let reading: ChatFeedWindowReading
    let report: (Bool) -> Void

    func makeNSView(context: Context) -> ChatFeedWindowProbeView { ChatFeedWindowProbeView(reading: reading, report: report) }
    func updateNSView(_ view: ChatFeedWindowProbeView, context: Context) { view.report = report }
}

private final class ChatFeedWindowProbeView: NSView {
    private let reading: ChatFeedWindowReading
    var report: (Bool) -> Void
    private var isScheduled = false

    init(reading: ChatFeedWindowReading, report: @escaping (Bool) -> Void) {
        self.reading = reading
        self.report = report
        super.init(frame: .zero)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) has not been implemented") }

    override func hitTest(_ point: NSPoint) -> NSView? { nil }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        reading.center.removeObserver(self)
        guard let window else { return }
        let ofWindow = [NSWindow.didChangeOcclusionStateNotification, NSWindow.didMiniaturizeNotification,
                        NSWindow.didDeminiaturizeNotification,
                        // A closed window need not tell of its occlusion; one shown again becomes key.
                        NSWindow.willCloseNotification, NSWindow.didBecomeKeyNotification]
        for name in ofWindow {
            reading.center.addObserver(self, selector: #selector(changed), name: name, object: window)
        }
        for name in [NSApplication.didHideNotification, NSApplication.didUnhideNotification] {
            reading.center.addObserver(self, selector: #selector(changed), name: name, object: nil)
        }
        changed()
    }

    /// On the next turn: AppKit may tell in the middle of a view update, and of a closing before the window is gone.
    @objc private func changed() {
        guard !isScheduled else { return }
        isScheduled = true
        Task { @MainActor [weak self] in self?.evaluate() }
    }

    private func evaluate() {
        isScheduled = false
        guard let window else { return }
        report(ChatFeedSight.isInSight(reading.window(window), appHidden: reading.isAppHidden()))
    }
}
