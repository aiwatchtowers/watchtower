import AppKit
import SwiftUI
import WatchtowerCore

/// Which pane of a split has the keyboard. Each pane lays a view behind
/// itself (`WorkspacePaneProbe`); the window's first responder is in the pane
/// it lies in. Told by geometry, as in `WorkchatFocusProbe`, so it is asked
/// only of a pane no drawer covers yet.
@MainActor
final class WorkspacePaneKeyboard {
    private struct Key: Hashable {
        let projectID: Int64
        let pane: WorkspacePane
    }

    private struct Probe { weak var view: NSView? }

    private var probes: [Key: Probe] = [:]

    func register(_ view: NSView, pane: WorkspacePane, projectID: Int64) {
        probes = probes.filter { $0.value.view != nil && $0.value.view !== view }
        probes[Key(projectID: projectID, pane: pane)] = Probe(view: view)
    }

    func isIn(_ pane: WorkspacePane, projectID: Int64) -> Bool {
        guard let responder = probes[Key(projectID: projectID, pane: pane)]?.view?.window?.firstResponder as? NSView else { return false }
        return contains(responder, in: pane, projectID: projectID)
    }

    /// Whether `view` lies in the pane whole: the window's root view, which
    /// SwiftUI may focus, lies in none.
    func contains(_ view: NSView, in pane: WorkspacePane, projectID: Int64) -> Bool {
        guard let probe = probes[Key(projectID: projectID, pane: pane)]?.view, let window = probe.window, view.window === window,
              !view.isHiddenOrHasHiddenAncestor else { return false }
        let shown = view.convert(view.visibleRect.intersection(view.bounds), to: nil)
        return !shown.isEmpty && probe.convert(probe.bounds, to: nil).insetBy(dx: -1, dy: -1).contains(shown)
    }

    /// A drawer took the pane's place: what had the keyboard there lets go.
    func release(from pane: WorkspacePane, projectID: Int64) {
        guard isIn(pane, projectID: projectID) else { return }
        probes[Key(projectID: projectID, pane: pane)]?.view?.window?.makeFirstResponder(nil)
    }
}

struct WorkspacePaneProbe: NSViewRepresentable {
    let keyboard: WorkspacePaneKeyboard
    let pane: WorkspacePane
    let projectID: Int64

    func makeNSView(context: Context) -> ProbeView {
        let view = ProbeView()
        keyboard.register(view, pane: pane, projectID: projectID)
        return view
    }

    func updateNSView(_ view: ProbeView, context: Context) {
        keyboard.register(view, pane: pane, projectID: projectID)
    }

    final class ProbeView: NSView {
        /// Clicks go through to the pane above it.
        override func hitTest(_ point: NSPoint) -> NSView? { nil }
    }
}
