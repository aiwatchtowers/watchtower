import AppKit
import SwiftUI

/// Behind a Workchat pane: each time its window's keyboard lands inside
/// the pane — the composer or a feed text taking it, by a click, Tab or an
/// auto-focus — `onFocus` runs. A terminal reports a click itself
/// (`TerminalCenter.focus` through `onOwnerFocus`); a Workchat has no view
/// of its own to override, so this one watches the window's first
/// responder and checks where it sits (spec 2026-11-27 rules 3 and 6).
/// The check is geometric, so an in-window overlay over the panes (Go to…)
/// switches it off through `workchatFocusProbeSuppressed` while it is open.
struct WorkchatFocusProbe: NSViewRepresentable {
    let onFocus: () -> Void

    func makeNSView(context: Context) -> ProbeView {
        let view = ProbeView()
        updateNSView(view, context: context)
        return view
    }

    func updateNSView(_ view: ProbeView, context: Context) {
        view.onFocus = onFocus
        view.suppressed = context.environment.workchatFocusProbeSuppressed
    }

    final class ProbeView: NSView {
        var onFocus: (() -> Void)?
        /// An overlay above the pane holds the keyboard: nothing reports.
        var suppressed = false
        private var observation: NSKeyValueObservation?
        private weak var observedWindow: NSWindow?

        /// Clicks go through to the pane above it.
        override func hitTest(_ point: NSPoint) -> NSView? { nil }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            guard window !== observedWindow else { return }
            observedWindow = window
            observation = window?.observe(\.firstResponder, options: [.new]) { [weak self] window, _ in
                MainActor.assumeIsolated { self?.keyboardMoved(in: window) }
            }
        }

        /// The window's new first responder is a view on screen whose
        /// visible part centres inside this one: the pane has the keyboard.
        func keyboardMoved(in window: NSWindow) {
            guard !suppressed, !isHiddenOrHasHiddenAncestor, let responder = window.firstResponder as? NSView,
                  responder !== self, !responder.isHiddenOrHasHiddenAncestor else { return }
            let shown = responder.convert(responder.visibleRect, to: nil)
            guard !shown.isEmpty, convert(bounds, to: nil).contains(NSPoint(x: shown.midX, y: shown.midY)) else { return }
            onFocus?()
        }
    }
}

extension EnvironmentValues {
    /// Set by `WorkbenchesView` on the workspace while an in-window overlay
    /// above the panes (Go to…) holds the keyboard: its field centres inside
    /// some pane, but the keyboard is not that pane's.
    @Entry var workchatFocusProbeSuppressed = false
}
