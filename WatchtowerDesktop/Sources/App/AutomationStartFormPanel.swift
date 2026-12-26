import AppKit
import SwiftUI
import WatchtowerCore

/// The start form's floating panel (spec §3.1, style-guide exception
/// D13(a)): every manual run of a recipe with a start form shows it first,
/// through `AutomationRunLauncher`. A non-activating panel that can still
/// become key, so a run started by a hotkey over another app takes the
/// keyboard without bringing Watchtower forward; it joins the current Space,
/// a full-screen app's included, and sits centred on the screen holding the
/// mouse, like Spotlight. One form at a time: the launcher refuses a second
/// and brings this one forward.
@MainActor
final class AutomationStartFormPanel: StartFormPresenting {
    /// The open form: its panel, its model and Run's way to the CLI.
    private struct Open {
        let panel: FormPanel
        let model: StartFormModel
        let submit: @MainActor ([String: StartFormValue]) async -> String?
        let delegate: PanelDelegate
        let finished: CheckedContinuation<Void, Never>
    }

    private var open: Open?
    /// Orders the panel in as the key window (a test seam: a test never
    /// puts a window on screen).
    private let orderIn: @MainActor (NSPanel) -> Void
    private let keyLoss: KeyLossRule

    init(orderIn: @escaping @MainActor (NSPanel) -> Void = { $0.makeKeyAndOrderFront(nil) }, keyLoss: KeyLossRule? = nil) {
        self.orderIn = orderIn
        self.keyLoss = keyLoss ?? KeyLossRule()
    }

    /// A form is up.
    var isOpen: Bool { open != nil }

    func present(
        _ model: StartFormModel,
        submit: @escaping @MainActor ([String: StartFormValue]) async -> String?
    ) async {
        // The launcher shows one form at a time; a stray second one ends at once.
        guard open == nil else {
            bringForward()
            return
        }
        await withCheckedContinuation { (finished: CheckedContinuation<Void, Never>) in
            let panel = FormPanel()
            panel.title = model.subject.name
            let delegate = PanelDelegate(onCancel: { [weak self] in self?.cancel() },
                                         isBusy: { model.isSubmitting }, keyLoss: keyLoss)
            panel.delegate = delegate
            panel.onCancel = { [weak self] in self?.cancel() }
            let view = StartFormView(
                model: model,
                maxFieldsHeight: StartFormView.maxFieldsHeight(screenHeight: Self.screen()?.visibleFrame.height),
                run: { [weak self] in Task { await self?.run() } },
                cancel: { [weak self] in self?.cancel() }
            )
            let host = NSHostingController(rootView: view)
            host.sizingOptions = [.preferredContentSize]
            panel.contentViewController = host
            panel.setContentSize(host.view.fittingSize)
            open = Open(panel: panel, model: model, submit: submit, delegate: delegate, finished: finished)
            Self.centre(panel)
            keyLoss.reset()
            orderIn(panel)
        }
    }

    func bringForward() {
        guard let panel = open?.panel else { return }
        orderIn(panel)
    }

    /// Its run was stopped (the editor's **Stop**): closes at once, a Run on
    /// its way or not (the launcher cancelled that Run's CLI call).
    func dismiss() {
        guard let open else { return }
        finish(open)
    }

    /// Cancel, Esc, a click outside: the panel closes without a submit and
    /// the typed values go — but not while a Run is on its way
    /// (`StartFormPresenting`).
    func cancel() {
        guard let open, !open.model.isSubmitting else { return }
        finish(open)
    }

    /// Run (↩, ⌘↩ in a textarea): sends the form. The CLI's yes closes the
    /// panel; its refusal stays inline with the typed values (the launcher
    /// puts it in `model.inlineError`) and Run works again after an edit.
    func run() async {
        guard let open, open.model.canRun else { return }
        guard await open.submit(open.model.payload()) == nil else { return }
        // Still this form: nothing else could close it while its Run was on its way.
        if self.open?.panel === open.panel { finish(open) }
    }

    private func finish(_ open: Open) {
        self.open = nil
        keyLoss.reset()
        open.panel.delegate = nil
        open.panel.orderOut(nil)
        open.panel.close()
        open.finished.resume()
    }

    /// Centred on the screen holding the mouse (the one the owner works on),
    /// a little above the middle, as Spotlight sits.
    private static func centre(_ panel: NSPanel) {
        guard let screen = screen() else { return panel.center() }
        let visible = screen.visibleFrame
        let size = panel.frame.size
        let top = visible.maxY - visible.height / 4
        panel.setFrameOrigin(NSPoint(x: visible.midX - size.width / 2,
                                     y: max(visible.minY, min(top - size.height / 2, visible.maxY - size.height))))
    }

    /// The screen holding the mouse (the one the owner works on).
    private static func screen() -> NSScreen? {
        let mouse = NSEvent.mouseLocation
        return NSScreen.screens.first { NSMouseInRect(mouse, $0.frame, false) } ?? NSScreen.main
    }

    /// The panel itself: borderless-looking, floating, on every Space.
    final class FormPanel: NSPanel {
        var onCancel: (() -> Void)?

        init() {
            super.init(contentRect: .zero, styleMask: [.nonactivatingPanel, .titled, .fullSizeContentView],
                       backing: .buffered, defer: false)
            titlebarAppearsTransparent = true
            titleVisibility = .hidden
            for button in [NSWindow.ButtonType.closeButton, .miniaturizeButton, .zoomButton] {
                standardWindowButton(button)?.isHidden = true
            }
            isMovableByWindowBackground = true
            isFloatingPanel = true // `KeyLossRule` asks for this, not the level
            level = .floating
            collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]
            hidesOnDeactivate = false
            isReleasedWhenClosed = false
            becomesKeyOnlyIfNeeded = false
        }

        /// A non-activating panel over another app gets the keyboard only as key.
        override var canBecomeKey: Bool { true }

        /// Esc.
        override func cancelOperation(_ sender: Any?) {
            onCancel?()
        }
    }

    /// A click outside (the panel stops being key, but not to the mic's own
    /// popover) cancels, unless a Run is on its way.
    final class PanelDelegate: NSObject, NSWindowDelegate {
        private let onCancel: @MainActor () -> Void
        private let isBusy: @MainActor () -> Bool
        private let keyLoss: KeyLossRule

        init(onCancel: @escaping @MainActor () -> Void, isBusy: @escaping @MainActor () -> Bool, keyLoss: KeyLossRule) {
            self.onCancel = onCancel
            self.isBusy = isBusy
            self.keyLoss = keyLoss
        }

        func windowDidResignKey(_ notification: Notification) {
            MainActor.assumeIsolated {
                guard let panel = notification.object as? NSWindow else { return }
                keyLoss.panelLostKey(panel) { [weak self, weak panel] _ in
                    // A closed form has no delegate: the next form may be up by now.
                    guard let self, panel?.delegate === self, !isBusy() else { return }
                    onCancel()
                }
            }
        }

        func windowShouldClose(_ sender: NSWindow) -> Bool {
            MainActor.assumeIsolated {
                if !isBusy() { onCancel() }
            }
            return false
        }
    }
}
