import AppKit
import Combine
import SwiftUI

/// The onboarding window while the connect run's browser shows beside the
/// assistant (#3904): wide enough for a page, and as it was once the browser
/// is gone, or the app: its next launch opens the window at the saved frame.
/// What the owner did to the window meanwhile stays.
@MainActor
@Observable
final class OnboardingBrowserWidth {
    /// The narrowest window a vendor's page and the assistant fit in.
    static let needed: CGFloat = 1100

    /// The content's least width; nil while no browser shows.
    private(set) var minimum: CGFloat?
    @ObservationIgnored weak var window: NSWindow? {
        didSet {
            guard window !== oldValue else { return }
            listen()
            if isShown { grow() }
        }
    }
    @ObservationIgnored private var isShown = false
    /// What was done to the window: how it was, and how it is since.
    @ObservationIgnored private var change: (former: NSRect, grown: NSRect)?
    /// The part of the window's screen it may take; nil when it is on none.
    @ObservationIgnored private let visible: @MainActor (NSWindow) -> NSRect?

    /// Where the window's and the app's news come from.
    @ObservationIgnored private let news: NotificationCenter
    @ObservationIgnored private var listening: Set<AnyCancellable> = []

    init(
        news: NotificationCenter = .default,
        visible: @escaping @MainActor (NSWindow) -> NSRect? = { $0.screen?.visibleFrame }
    ) {
        self.news = news
        self.visible = visible
    }

    func set(shown: Bool) {
        guard shown != isShown else { return }
        isShown = shown
        if shown { grow() } else { restore() }
    }

    /// Both come on the main thread and take effect before the poster goes on: a
    /// quit waits for nothing that is later.
    private func listen() {
        listening = []
        guard let window else { return }
        news.publisher(for: NSWindow.didChangeScreenNotification, object: window)
            .sink { [weak self] _ in MainActor.assumeIsolated { self?.screenChanged() } }
            .store(in: &listening)
        news.publisher(for: NSApplication.willTerminateNotification)
            .sink { [weak self] _ in MainActor.assumeIsolated { self?.quits() } }
            .store(in: &listening)
    }

    /// The window saves its frame as it changes; the wide one is not for the next launch.
    private func quits() {
        guard isShown else { return }
        set(shown: false)
        guard let window, !window.frameAutosaveName.isEmpty else { return }
        window.saveFrame(usingName: window.frameAutosaveName)
    }

    /// Another screen has room for another width. The window still goes back to the
    /// width it had at first, where the owner moved it to; a width of his own stays.
    private func screenChanged() {
        guard isShown, let window else { return }
        var former: NSRect?
        if let change, window.frame.width == change.grown.width {
            former = change.former
            if window.frame.minX != change.grown.minX { former?.origin.x = window.frame.minX }
        }
        grow(from: former)
    }

    /// `former` is what the window goes back to; nil for how it is now.
    private func grow(from former: NSRect? = nil) {
        let screen = window.flatMap(visible)
        let least = min(Self.needed, screen?.width ?? Self.needed)
        defer { minimum = least }
        guard let window, !window.styleMask.contains(.fullScreen) else { return }
        let current = window.frame
        let missing = least - window.contentRect(forFrameRect: current).width
        guard missing > 0 else {
            change = former.map { ($0, current) }
            return
        }
        var frame = current
        frame.size.width += missing
        if let screen { frame.origin.x = max(screen.minX, min(frame.minX, screen.maxX - frame.width)) }
        window.setFrame(frame, display: true)
        change = (former ?? current, window.frame)
    }

    private func restore() {
        minimum = nil
        defer { change = nil }
        guard let window, let change, !window.styleMask.contains(.fullScreen),
              window.frame.width == change.grown.width else { return }
        // The content lets go of the old least width first, or it would push the window open again.
        window.contentView?.layoutSubtreeIfNeeded()
        var frame = window.frame
        frame.size.width = change.former.width
        if frame.minX == change.grown.minX { frame.origin.x = change.former.minX }
        window.setFrame(frame, display: true)
    }
}

extension View {
    /// Keeps this view's window wide enough while `browserShown`. The window
    /// changes after the update that asked for it, never inside one.
    func onboardingWidth(_ width: OnboardingBrowserWidth, browserShown: Bool) -> some View {
        frame(minWidth: width.minimum)
            .background(WindowReader { width.window = $0 })
            .onChange(of: browserShown, initial: true) { _, shown in
                Task { @MainActor in width.set(shown: shown) }
            }
            .onDisappear { Task { @MainActor in width.set(shown: false) } }
    }
}

/// Tells which window it is in; nothing when it leaves one.
private struct WindowReader: NSViewRepresentable {
    let found: @MainActor (NSWindow) -> Void

    func makeNSView(context: Context) -> ReaderView { ReaderView(found: found) }
    func updateNSView(_ view: ReaderView, context: Context) {}

    final class ReaderView: NSView {
        private let found: @MainActor (NSWindow) -> Void

        init(found: @escaping @MainActor (NSWindow) -> Void) {
            self.found = found
            super.init(frame: .zero)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { nil }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            guard let window else { return }
            Task { @MainActor [found, weak window] in
                if let window { found(window) }
            }
        }
    }
}
