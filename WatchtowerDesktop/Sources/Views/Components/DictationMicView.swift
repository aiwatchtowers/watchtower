import AppKit
import ChatUI
import DesignKit
import SwiftUI

/// The mic that starts and stops macOS dictation in the focused field: a filled circle
/// that turns accent under the pointer. It never takes the keyboard.
final class DictationMicView: NSButton {
    private let onClick: () -> Void
    private let onOpenSettings: () -> Void
    private var isHovered = false {
        didSet { needsDisplay = true }
    }

    init(onClick: @escaping () -> Void, onOpenSettings: @escaping () -> Void) {
        self.onClick = onClick
        self.onOpenSettings = onOpenSettings
        super.init(frame: NSRect(x: 0, y: 0, width: DictationMicMetrics.size, height: DictationMicMetrics.size))
        title = ""
        isBordered = false
        refusesFirstResponder = true
        toolTip = "Dictate with macOS"
        setAccessibilityElement(true)
        setAccessibilityRole(.button)
        setAccessibilityLabel("Dictate")
        target = self
        action = #selector(clicked)
        let settings = NSMenuItem(title: "Open Dictation Settings…", action: #selector(openSettings), keyEquivalent: "")
        settings.target = self
        let menu = NSMenu()
        menu.addItem(settings)
        self.menu = menu
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) is not supported")
    }

    /// The panel is never key, so every click is a first one.
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }

    @objc private func clicked() {
        guard !Self.isSecondOfDoubleClick(NSApplication.shared.currentEvent) else { return }
        onClick()
    }

    /// A double click is one press: its second half would undo the first.
    static func isSecondOfDoubleClick(_ event: NSEvent?) -> Bool {
        guard let event, event.type == .leftMouseUp else { return false }
        return event.clickCount > 1
    }

    @objc private func openSettings() {
        onOpenSettings()
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.filter { $0.owner === self }.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.mouseEnteredAndExited, .activeInActiveApp], owner: self))
    }

    override func mouseEntered(with event: NSEvent) {
        isHovered = true
    }

    override func mouseExited(with event: NSEvent) {
        isHovered = false
    }

    /// Taken off the screen it gets no exit event.
    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        isHovered = false
    }

    override func draw(_ dirtyRect: NSRect) {
        let circle = NSBezierPath(ovalIn: bounds)
        // Opaque: outside a full field it may stand over a neighbouring control.
        let fill: NSColor = isHovered ? .controlAccentColor : .unemphasizedSelectedContentBackgroundColor
        fill.setFill()
        circle.fill()
        if isHighlighted {
            NSColor.labelColor.withAlphaComponent(Fill.onOpacity).setFill()
            circle.fill()
        }
        let points = IconSize.header * bounds.width / DictationMicMetrics.size
        let look = NSImage.SymbolConfiguration(pointSize: points, weight: .regular)
            .applying(.init(paletteColors: [isHovered ? .white : .labelColor]))
        guard let symbol = NSImage(systemSymbolName: "mic.fill", accessibilityDescription: nil)?
            .withSymbolConfiguration(look) else { return }
        symbol.draw(in: NSRect(
            x: bounds.midX - symbol.size.width / 2, y: bounds.midY - symbol.size.height / 2,
            width: symbol.size.width, height: symbol.size.height
        ))
    }
}

/// What the mic's popover says when clicks on the mic bring no text.
struct TurnOnDictationView: View {
    let onOpenSettings: () -> Void

    var body: some View {
        VStack(alignment: .trailing, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text("Turn on Dictation").font(.headline)
                Text("macOS dictation is off. Turn it on in System Settings → Keyboard.")
                    .fixedSize(horizontal: false, vertical: true)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            Button("Open Settings", action: onOpenSettings)
                .buttonStyle(.kitPrimary)
        }
        .padding(Spacing.medium)
        .frame(width: 300)
        .popoverSurface()
    }
}
