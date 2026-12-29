import DesignKit
import SwiftUI
import WatchtowerCore

/// What a click on the tray's card and on the bottom bar's group does.
private let openThisMacHelp = "Open \(MacLoadPresentation.tabTitle) in Usage"

/// The tray popup's card under the plan cards: three numbers with meters. A
/// click opens the tab. Without an answer from the daemon there is no card.
struct MacLoadTrayLine: View {
    let model: MacLoadModel
    let open: () -> Void

    var body: some View {
        if let load = model.live.trayState {
            let columns = MacLoadPresentation.trayColumns(load)
            Button(action: open) {
                HStack(alignment: .top, spacing: Spacing.medium) {
                    ForEach(columns, id: \.caption) { MacLoadTrayColumnView(column: $0) }
                }
                .fixedSize(horizontal: false, vertical: true)
                .padding(Spacing.medium)
                .card()
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(openThisMacHelp)
            .accessibilityLabel(columns.map(\.spoken).joined(separator: ", "))
        }
    }
}

private struct MacLoadTrayColumnView: View {
    let column: MacLoadTrayColumn

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            VStack(alignment: .leading, spacing: 0) {
                Text(column.caption).font(.caption2).foregroundStyle(.secondary)
                Text(column.value).font(.body.weight(.semibold))
                    .minimumScaleFactor(0.8) // "128 of 128 GB" in a third of the popup
                if let detail = column.detail {
                    Text(detail).font(.caption2).foregroundStyle(.secondary)
                }
            }
            .monospacedDigit()
            .lineLimit(1)
            // The meters stay in one row when only the memory has a third line.
            .frame(maxHeight: .infinity, alignment: .top)
            MacLoadSmallMeter(meter: column.meter).frame(height: MacLoadSmallMeter.trayHeight)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// The bottom bar's own switch. Only Settings writes it, the bottom bar reads
/// it; it hides a view and changes nothing in the daemon, so it is a
/// preference of the app and not a field of `config.yaml`.
enum MacLoadBarSwitch {
    static let key = "macLoad.showInStatusBar"
    /// Off: what an always-visible reader costs the app is not measured yet
    /// (mac load look spec §2.1).
    static let isOnByDefault = false
}

/// The bottom bar's CPU, RAM and SSD, with the divider on their right. Drawn
/// while the bar's switch is on and the model has a line. It asks for
/// nothing: `StatusBarView` is the viewer, and hides it in a narrow window.
/// Its width is the same for all numbers and dashes: `StatusBarView` stops
/// asking for a group that does not fit, and the dashes that leaves must not
/// fit either, or the bar would flicker.
struct MacLoadBarGroup: View {
    let model: MacLoadModel
    let open: () -> Void
    @AppStorage(MacLoadBarSwitch.key) private var isShown = MacLoadBarSwitch.isOnByDefault

    var body: some View {
        if isShown, let line = model.barLine {
            Button(action: open) {
                HStack(spacing: Spacing.medium) {
                    ForEach(line.items, id: \.caption) { MacLoadBarItem(item: $0) }
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .fixedSize()
            .help(openThisMacHelp)
            .accessibilityLabel(line.spoken)

            Divider().frame(height: 12)
        }
    }
}

private struct MacLoadBarItem: View {
    let item: MacLoadBarLine.Item

    var body: some View {
        HStack(spacing: Spacing.small) {
            Text(item.caption)
            MacLoadSmallMeter(meter: item.meter)
                .frame(width: MacLoadSmallMeter.barSize.width, height: MacLoadSmallMeter.barSize.height)
            // As wide as the longest text, so the bar stands still for any number.
            ZStack(alignment: .leading) {
                Text("100%").hidden()
                Text(item.text)
            }
            .monospacedDigit()
        }
        .foregroundStyle(item.meter.level == .normal ? AnyShapeStyle(.secondary) : AnyShapeStyle(item.meter.color))
    }
}

/// The filled share in the colour of its level; only the track without a number.
private struct MacLoadSmallMeter: View {
    static let barSize = CGSize(width: 26, height: 5)
    static let trayHeight: CGFloat = 4

    let meter: MacLoadMeter

    var body: some View {
        GeometryReader { proxy in
            ZStack(alignment: .leading) {
                Capsule().fill(Fill.hover)
                Capsule().fill(meter.color).frame(width: proxy.size.width * meter.fill)
            }
        }
    }
}

private extension MacLoadMeter {
    var color: Color {
        switch level {
        case .critical: Tone.error
        case .warning: Tone.warning
        case .normal: Tone.success
        }
    }
}

extension View {
    /// Counts this view as a viewer of the load while its window is on
    /// screen and `active` holds. A closed tray popup or a covered window is
    /// not one: SwiftUI does not always answer those with `onDisappear`.
    func macLoadViewer(_ viewer: MacLoadModel.Viewer, of model: MacLoadModel?, active: Bool = true) -> some View {
        modifier(MacLoadViewing(viewer: viewer, model: active ? model : nil))
    }
}

private struct MacLoadViewing: ViewModifier {
    let viewer: MacLoadModel.Viewer
    /// Nil while a switch is off.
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
