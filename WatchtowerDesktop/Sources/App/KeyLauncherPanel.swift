import AppKit
import SwiftUI
import WatchtowerCore

/// The key launcher's window (spec §3.2, D13(b)): a floating non-activating
/// panel that can become key, over any app, on the current Space and over
/// full-screen apps. Its keys are read here as key codes only — never the
/// typed characters (D14) — and with no Accessibility permission: the
/// panel is our own window, so a local key handler sees them.
final class KeyLauncherPanel: NSPanel {
    /// Every key down, before the hosted view; true = handled.
    var keyHandler: ((NSEvent) -> Bool)?

    init() {
        super.init(contentRect: NSRect(x: 0, y: 0, width: KeyLauncherView.width, height: 120),
                   styleMask: [.nonactivatingPanel, .borderless],
                   backing: .buffered, defer: true)
        isFloatingPanel = true
        level = .floating
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]
        hidesOnDeactivate = false
        isReleasedWhenClosed = false
        isOpaque = false
        backgroundColor = .clear
        hasShadow = true
        isMovableByWindowBackground = false
    }

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }

    override func sendEvent(_ event: NSEvent) {
        if event.type == .keyDown, keyHandler?(event) == true { return }
        super.sendEvent(event)
    }
}

/// Shows and drives `KeyLauncherPanel`: maps its keys onto the model (Esc,
/// ↑↓, ↩, ⌫, else a key code), closes on Esc, a click outside (the panel
/// resigns key) or the leader again, and on `.activate` closes first, then
/// hands the row to `onActivate` (`QuickRunCenter.activate(row, origin: .keys)`).
@MainActor
final class KeyLauncherPanelController: NSObject, KeyLauncherPresenting, NSWindowDelegate {
    var onActivate: (QuickRunRow) -> Void = { _ in }
    var onOpenAutomations: () -> Void = {}

    private var panel: KeyLauncherPanel?
    private var model: KeyLauncherModel?

    var isShown: Bool { panel != nil }

    func show(_ model: KeyLauncherModel, leader: KeyCombo) {
        close()
        self.model = model
        let panel = KeyLauncherPanel()
        panel.delegate = self
        panel.keyHandler = { [weak self] event in self?.handleKey(event) ?? false }
        let host = NSHostingView(rootView: KeyLauncherView(
            model: model, leader: leader,
            onActivate: { [weak self] row in self?.activate(row) },
            onOpenAutomations: { [weak self] in
                self?.close()
                self?.onOpenAutomations()
            }
        ))
        panel.contentView = host
        panel.setContentSize(host.fittingSize)
        Self.place(panel)
        self.panel = panel
        panel.makeKeyAndOrderFront(nil)
    }

    func close() {
        guard let panel else { return }
        self.panel = nil
        model = nil
        panel.delegate = nil
        panel.orderOut(nil)
    }

    func windowDidResignKey(_ notification: Notification) {
        close()
    }

    /// Top centre of the screen with the key window, else the one under the mouse.
    private static func place(_ panel: NSPanel) {
        let mouse = NSEvent.mouseLocation
        let screen = NSApp.keyWindow?.screen
            ?? NSScreen.screens.first { NSMouseInRect(mouse, $0.frame, false) }
            ?? NSScreen.main
        guard let visible = screen?.visibleFrame else {
            panel.center()
            return
        }
        let size = panel.frame.size
        panel.setFrameTopLeftPoint(NSPoint(x: visible.midX - size.width / 2, y: visible.maxY - visible.height / 5))
    }

    private func handleKey(_ event: NSEvent) -> Bool {
        guard let model else { return false }
        switch event.keyCode {
        case 53: // Esc
            perform(model.cancel())
        case 126: // ↑
            model.moveSelection(by: -1)
        case 125: // ↓
            model.moveSelection(by: 1)
        case 36, 76: // Return, Enter
            if let action = model.confirm() { perform(action) }
        case 51: // ⌫
            model.backspace()
        default:
            // A chord (⌘W, ⌘Q…) is not a launcher key; the menus keep it.
            let flags = event.modifierFlags.intersection([.command, .control, .option])
            guard flags.isEmpty else { return false }
            if let action = model.press(keyCode: event.keyCode) { perform(action) }
        }
        return true
    }

    private func perform(_ action: KeyLauncherModel.Action) {
        switch action {
        case let .activate(row):
            activate(row)
        case .close:
            close()
        case .shake:
            break
        }
    }

    private func activate(_ row: QuickRunRow) {
        close()
        onActivate(row)
    }
}
