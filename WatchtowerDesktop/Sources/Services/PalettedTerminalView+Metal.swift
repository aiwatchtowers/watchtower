import AppKit
import MetalKit
import os
import SwiftTerm
import WatchtowerCore

/// The embedded terminal draws with SwiftTerm's Metal renderer once it is in
/// a window (board #2102).
extension PalettedTerminalView {
    private static let log = Logger(subsystem: Constants.bundleID, category: "terminal")

    /// Set once Metal failed to start (no device, no shader library or
    /// pipeline): no terminal tries again this run. Settable for tests.
    static var metalUnavailable = false
    /// Starts the renderer; a seam for tests.
    static var startMetal: (TerminalView) throws -> Void = { try $0.setUseMetal(true) }

    /// Metal starts once the view is in a window and stays on for the
    /// view's life: a session switched away keeps its renderer, as starting
    /// one costs 40–60 ms on the main thread (measured; ~5 MB of glyph
    /// atlases per session is the price). A move to another window is
    /// SwiftTerm's own rebind. Where Metal cannot start, or SwiftTerm itself
    /// fell back after repeated GPU failures, the view keeps drawing with
    /// Core Graphics.
    func updateMetalForWindow() {
        guard window != nil else { return }
        if !isUsingMetalRenderer, !Self.metalUnavailable, !metalStarted {
            do {
                try Self.startMetal(self)
                metalStarted = isUsingMetalRenderer
            } catch {
                Self.metalUnavailable = true
                Self.log.warning("terminal Metal renderer unavailable, using Core Graphics: \(String(describing: error), privacy: .public)")
            }
        }
        if isUsingMetalRenderer { liftOverlaysAboveMetal() }
        keepLayerBackgroundUnderMetal()
    }

    /// SwiftTerm's Metal surface among this view's subviews: a view backed by
    /// a `CAMetalLayer` since 1.99 (its class is internal), an `MTKView` when
    /// `usesMetalLayerSurface` is off.
    static func isMetalSurface(_ view: NSView) -> Bool {
        view is MTKView || view.layer is CAMetalLayer
    }

    /// SwiftTerm's Metal surface paints the cells. Let AppKit focus and send the
    /// click to the terminal when it hits that surface. Its controls (such
    /// as the scroller and Find field) still receive their own clicks.
    override func hitTest(_ point: NSPoint) -> NSView? {
        let hit = super.hitTest(point)
        guard let hit, hit.superview === self, Self.isMetalSurface(hit) else { return hit }
        return self
    }

    /// Redraws one Metal surface; a seam for tests.
    static var redrawMetal: (NSView) -> Void = redrawMetalSurface

    /// An `MTKView` draws on `setNeedsDisplay`; a `CAMetalLayer` surface
    /// ignores it and is drawn by the terminal. Not while its window is
    /// hidden: the layer may have no drawable then and the wait for one would
    /// be the main thread's; SwiftTerm draws when the window shows again.
    static func redrawMetalSurface(_ surface: NSView) {
        if surface is MTKView {
            surface.setNeedsDisplay(surface.bounds)
        } else if surface.window?.occlusionState.contains(.visible) == true {
            (surface.superview as? TerminalView)?.drawMetalFrameNow()
        }
    }

    /// Under Metal SwiftTerm 1.20 draws the cursor inside the frame, from
    /// `hasFocus` as it is when the frame draws — no longer a layer of its
    /// own that follows focus by itself (board #2126). AppKit does not
    /// resign a first responder that leaves its window, so a session
    /// switched away and back kept its old focus and drew a stale cursor.
    /// So on every move into a window and on every key or occlusion change
    /// of that window the focus is taken from the window's first responder
    /// (SwiftTerm still ANDs in key status), and the Metal frame is asked
    /// for at once rather than only through SwiftTerm's deferred request.
    func syncFocusWithWindow() {
        guard let window else { return }
        hasFocus = window.firstResponder === self
        requestMetalFrame()
    }

    /// The one entry every Metal redraw request goes through (#2554). A
    /// paused `MTKView` draws only on `setNeedsDisplay` with a non-empty
    /// rect while it is in a window and has a size; a request made before
    /// that (a new host's container still 0×0) would be lost, and a draw at
    /// zero size gets no drawable and no retry from SwiftTerm. So such a
    /// request is owed instead and paid on the first moment the view can
    /// draw: now, and once more on the next main-queue turn, after
    /// SwiftUI's layout of that turn. Core Graphics draws through
    /// `draw(_:)` and needs none of it.
    func requestMetalFrame() {
        guard window != nil, !bounds.isEmpty else {
            metalFrameOwed = true
            return
        }
        metalFrameOwed = false
        guard isUsingMetalRenderer else { return }
        redrawMetalViews()
        DispatchQueue.main.async { [weak self] in self?.payNextTurnMetalFrame() }
    }

    /// The next-turn half of `requestMetalFrame`: a view that left its
    /// window or lost its size since owes the frame again.
    private func payNextTurnMetalFrame() {
        guard window != nil, !bounds.isEmpty else {
            metalFrameOwed = true
            return
        }
        redrawMetalViews()
    }

    /// From `setFrameSize`: under Metal any real size change asks for a
    /// frame even with nothing owed — a host keeps the terminal's earlier
    /// frame until it is laid out, and text replayed before that gets no
    /// more output to draw it at the new size; any non-empty size pays an
    /// owed one. A live window resize is left to SwiftTerm, which coalesces
    /// its Metal redraws per drag step; `viewDidEndLiveResize` asks for one
    /// frame at the end.
    func requestMetalFrameAfterResize(from oldSize: NSSize) {
        guard !bounds.isEmpty else { return }
        let resized = oldSize != bounds.size && isUsingMetalRenderer && !Self.isInLiveResize(self)
        guard metalFrameOwed || resized else { return }
        requestMetalFrame()
    }

    /// Whether `view` is in a live resize; a seam for tests.
    static var isInLiveResize: (NSView) -> Bool = { $0.inLiveResize }

    override func viewDidEndLiveResize() {
        super.viewDidEndLiveResize()
        requestMetalFrame()
    }

    private func redrawMetalViews() {
        guard isUsingMetalRenderer else { return }
        for surface in subviews where Self.isMetalSurface(surface) {
            Self.redrawMetal(surface)
        }
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        updateMetalForWindow()
        observeWindowFocus()
        syncFocusWithWindow()
    }

    override func viewDidUnhide() {
        super.viewDidUnhide()
        requestMetalFrame()
    }

    override func viewDidChangeBackingProperties() {
        super.viewDidChangeBackingProperties()
        requestMetalFrame()
    }

    /// Observes this view's own window for `syncFocusWithWindow`, and the
    /// app's unhide for a frame, dropping the previous window's observers;
    /// none outside a window.
    private func observeWindowFocus() {
        windowFocusObservers = nil
        guard let window else { return }
        let names = [NSWindow.didBecomeKeyNotification, NSWindow.didResignKeyNotification,
                     NSWindow.didChangeOcclusionStateNotification]
        let center = NotificationCenter.default
        windowFocusObservers = NotificationObservers(names.map { name in
            center.addObserver(forName: name, object: window, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.syncFocusWithWindow() }
            }
        } + [
            center.addObserver(forName: NSApplication.didUnhideNotification, object: nil, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.requestMetalFrame() }
            }
        ])
    }

    /// SwiftTerm's Metal renderer clears the view's layer and paints the
    /// background in its own; the host's margin mirrors that layer, and a
    /// clear set over a clear layer notifies nobody (an appearance change
    /// would not reach the margin). So under Metal the layer keeps the
    /// terminal's background — harmless under the Metal layer, as the
    /// palette's background is either opaque or fully clear. Called after
    /// every palette background change.
    func keepLayerBackgroundUnderMetal() {
        guard isUsingMetalRenderer else { return }
        layer?.backgroundColor = nativeBackgroundColor.cgColor
    }

    /// The colour a host's margin around `view` shows: the view's layer
    /// background, or — where that is fully clear, as SwiftTerm's Metal
    /// renderer leaves it (it draws the background itself) — the terminal's
    /// own background, alpha included. Under Metal the margin does not
    /// follow reverse video.
    static func marginColor(layerColor: CGColor?, of view: NSView) -> CGColor? {
        guard let terminal = view as? TerminalView, (layerColor?.alpha ?? 0) == 0 else { return layerColor }
        return terminal.nativeBackgroundColor.cgColor
    }

    /// SwiftTerm inserts its Metal view (at start, on a window rebind, on GPU
    /// recovery) above the OSC 9;4 progress bar, which an opaque (light
    /// appearance) Metal layer then hides. AppKit settles a subview's
    /// position only after `didAddSubview`, so a Metal view added later
    /// (GPU recovery) has the overlays lifted on the next main-queue turn.
    func liftOverlaysIfMetalView(_ added: NSView) {
        guard Self.isMetalSurface(added) else { return }
        DispatchQueue.main.async { [weak self] in self?.liftOverlaysAboveMetal() }
    }

    /// Every subview but the Metal view goes back on top, in its order.
    private func liftOverlaysAboveMetal() {
        for overlay in subviews where !Self.isMetalSurface(overlay) {
            addSubview(overlay, positioned: .above, relativeTo: nil)
        }
    }
}

/// Block observers removed when the holder goes — replaced, or freed with
/// a view that never left its window.
final class NotificationObservers {
    private let tokens: [NSObjectProtocol]

    init(_ tokens: [NSObjectProtocol]) {
        self.tokens = tokens
    }

    deinit {
        tokens.forEach(NotificationCenter.default.removeObserver)
    }
}
