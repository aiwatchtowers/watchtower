import DesignKit
import SwiftUI
import WatchtowerCore

/// The tray popup's line under the plan cards. A click opens the tab.
/// Without an answer from the daemon there is no line.
struct MacLoadTrayLine: View {
    let model: MacLoadModel
    let open: () -> Void

    var body: some View {
        if let load = model.live.trayState {
            Button(action: open) {
                HStack(spacing: Spacing.regular) {
                    Text(MacLoadPresentation.trayCPU(load))
                    Spacer(minLength: 0)
                    Text(MacLoadPresentation.trayMemory(load))
                    Spacer(minLength: 0)
                    Text(MacLoadPresentation.diskFree(load))
                }
                .font(.caption)
                .monospacedDigit()
                .lineLimit(1)
                .padding(Spacing.medium)
                .card()
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("Open \(MacLoadPresentation.tabTitle) in Usage")
        }
    }
}

extension View {
    /// Counts this view as a viewer of the load while its window is on
    /// screen. A closed tray popup or a covered window is not one: SwiftUI
    /// does not always answer those with `onDisappear`.
    func macLoadViewer(_ viewer: MacLoadModel.Viewer, of model: MacLoadModel?) -> some View {
        modifier(MacLoadViewing(viewer: viewer, model: model))
    }
}

private struct MacLoadViewing: ViewModifier {
    let viewer: MacLoadModel.Viewer
    /// Nil while the switch is off.
    let model: MacLoadModel?
    @State private var presence = WindowPresence.gone
    /// The model this view is counted by now.
    @State private var counted: MacLoadModel?

    func body(content: Content) -> some View {
        content
            .background(WindowVisibilityReader(presence: $presence))
            .onAppear { count(presence == .onScreen) }
            .onChange(of: presence) { count(presence == .onScreen) }
            .onChange(of: model == nil) { count(presence == .onScreen) }
            .onDisappear { count(false) }
    }

    private func count(_ looking: Bool) {
        let next = looking ? model : nil
        guard next !== counted else { return }
        counted?.disappear(viewer)
        next?.appear(viewer)
        counted = next
    }
}
