import AppKit
import SwiftUI

/// The `MenuBarExtra` label: the tower glyph plus the plan usage text.
///
/// A view of its own, not inline in `WatchtowerApp.body`: a `MenuBarExtra`
/// label closure runs while the App body is evaluated, so reading
/// `PlanUsageCenter` there made every 30 s poll (several observable writes
/// each) re-run the whole App body — rebuilding every scene and pushing a
/// root update into every open window. Read here, the poll only redraws
/// the status item.
struct TrayStatusLabel: View {
    let appState: AppState
    /// Settings → Claude plan toggle for the menu bar text; absent = on.
    @AppStorage(PlanUsageCenter.menuBarKey) private var showPlanUsageInMenuBar = true

    /// Template (auto-tinted) tray icon — the app-icon tower glyph, rendered
    /// monochrome by scripts/generate-menubar-icon.swift. Falls back to the
    /// old SF Symbol when the processed resource is missing.
    private static let trayIcon: NSImage = {
        if let url = AppBundle.resources.url(forResource: "menubar-icon", withExtension: "png"),
           let img = NSImage(contentsOf: url) {
            img.isTemplate = true
            img.size = NSSize(width: 18, height: 18)
            return img
        }
        return NSImage(systemSymbolName: "binoculars", accessibilityDescription: "Watchtower") ?? NSImage()
    }()

    var body: some View {
        let usageText = appState.planUsageCenter?.menuBarLabel(showText: showPlanUsageInMenuBar)
        HStack(spacing: Spacing.small) {
            Image(nsImage: Self.trayIcon)
            if let usageText {
                Text(usageText).monospacedDigit()
            }
        }
        .accessibilityLabel(usageText.map { "Watchtower, \($0)" } ?? "Watchtower")
    }
}
