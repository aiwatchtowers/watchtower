import DesignKit
import SwiftUI
import WatchtowerCore

/// The drawer beside a session while its browser panel is open: Browser | Asks (spec
/// §13). Only the tab in front is there, so the ask's bare keys do not act under the
/// page.
struct BrowserDrawerTabs<Asks: View>: View {
    let vm: WorkbenchesViewModel
    let browser: BrowserPanelModel
    /// The drawer has an ask or a closed list to show.
    let hasAsk: Bool
    @ViewBuilder let asks: () -> Asks

    enum Tab { case browser, asks }

    var body: some View {
        VStack(spacing: 0) {
            KitPaneStrip {
                KitSegmentedPicker(title: "Drawer", selection: tab, segments: [
                    KitSegment(value: .browser, title: "Browser"), KitSegment(value: .asks, title: "Asks")
                ])
                .overlay(alignment: .topTrailing) {
                    if !waiting.isEmpty {
                        Circle()
                            .fill(Tone.error)
                            .frame(width: IconSize.stateDot, height: IconSize.stateDot)
                            .accessibilityLabel("An ask waits for you")
                    }
                }
            } trailing: {
                EmptyView()
            }
            Divider()
            if browser.isInFront {
                BrowserPanelView(model: browser, title: session?.title ?? "", onClose: browser.close) {
                    OwnerAskDrawerExpandButton(asks: vm.asks)
                }
                .id(ObjectIdentifier(browser))
            } else if hasAsk {
                asks()
            } else {
                ContentUnavailableView("No asks", systemImage: "tray", description: Text("Nothing in this session waits for you."))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .detailBackground()
            }
        }
        .detailBackground()
        .environment(\.askDrawerExpansion, OwnerAskDrawerExpansion(asks: vm.asks, browser: browser, hasAsk: hasAsk))
        .onChange(of: browser.isInFront, initial: true) { _, isInFront in
            guard isInFront, let project = session?.projectID else { return }
            vm.asks.setDrawerKeysActive(false, projectID: project)
        }
    }

    private var session: TerminalSession? {
        guard case let .session(id) = browser.key else { return nil }
        return vm.terminalSessions.values.lazy.flatMap { $0 }.first { $0.id == id }
    }

    /// This session's asks that wait for the owner.
    private var waiting: [OwnerAsk] {
        guard let session, let project = session.projectID else { return [] }
        return vm.asks.stack(projectID: project).asks.filter { $0.sessionID == session.id }
    }

    private var tab: Binding<Tab> {
        Binding(get: { browser.isInFront ? .browser : .asks }, set: show)
    }

    func show(_ tab: Tab) {
        guard tab == .asks else { return browser.bringToFront() }
        if !hasAsk, let first = waiting.first { vm.asks.openDrawer(first) }
        browser.showBehind()
    }
}
