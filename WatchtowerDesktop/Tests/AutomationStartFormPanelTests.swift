import AppKit
import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The start form's floating panel (spec §3.1, D13(a)). No test puts a
/// window on screen: the panel's ordering-in is a seam that records it.
@MainActor
final class AutomationStartFormPanelTests: XCTestCase {
    private static let inputs = [
        StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"], required: true),
        StartFormField(key: "note", label: "Note", type: .textarea),
        StartFormField(key: "dry", label: "Only draft", type: .toggle, defaultValue: .bool(true)),
        StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90)
    ]

    private func model() -> StartFormModel {
        let subject = StartFormSubject(id: 5, name: "ACME report", lead: "Weekly numbers.", inputs: Self.inputs,
                                       mode: .run)
        return StartFormModel(subject: subject, initial: StartFormPrefill.defaults(Self.inputs))
    }

    /// Presents `model` and returns the panel once it was ordered in, with
    /// the task that ends when `present` returns.
    private func presentForm(
        _ presenter: AutomationStartFormPanel,
        _ model: StartFormModel,
        ordered: Ordered,
        submit: @escaping @MainActor ([String: StartFormValue]) async -> String? = { _ in nil }
    ) async -> (NSPanel, Task<Void, Never>) {
        let task = Task { await presenter.present(model, submit: submit) }
        let panel = await ordered.next()
        return (panel, task)
    }

    func testJoinsAllSpaces() async throws {
        let ordered = Ordered()
        let presenter = AutomationStartFormPanel(orderIn: ordered.record)
        let (panel, task) = await presentForm(presenter, model(), ordered: ordered)

        XCTAssertTrue(panel.collectionBehavior.contains(.canJoinAllSpaces))
        XCTAssertTrue(panel.collectionBehavior.contains(.fullScreenAuxiliary))
        XCTAssertTrue(panel.styleMask.contains(.nonactivatingPanel))
        XCTAssertEqual(panel.level, .floating)
        XCTAssertFalse(panel.hidesOnDeactivate)

        presenter.cancel()
        await task.value
    }

    /// A non-activating panel over another app takes the keyboard only if it
    /// can become key: fields, Esc and ↩ work there. The first field to type
    /// in takes the focus (the select is a menu, so it is the Note field).
    func testBecomesKey() async throws {
        let ordered = Ordered()
        let presenter = AutomationStartFormPanel(orderIn: ordered.record)
        let (panel, task) = await presentForm(presenter, model(), ordered: ordered)

        XCTAssertTrue(panel.canBecomeKey)
        XCTAssertEqual(ordered.count, 1, "ordered in as key once")
        XCTAssertEqual(StartFormView.firstFocus(Self.inputs), "note")
        XCTAssertNil(StartFormView.firstFocus([Self.inputs[0], Self.inputs[2]]))

        presenter.bringForward()
        XCTAssertEqual(ordered.count, 2, "a second run brings it forward")

        presenter.cancel()
        await task.value
    }

    /// Cancel, Esc, a click outside or closing ends `present` without a
    /// submit; while a Run is on its way they do nothing.
    func testCancelEndsPresentExceptWhileSubmitting() async throws {
        let ordered = Ordered()
        let presenter = AutomationStartFormPanel(orderIn: ordered.record)
        let form = model()
        let (panel, task) = await presentForm(presenter, form, ordered: ordered)

        form.isSubmitting = true
        presenter.cancel()
        panel.cancelOperation(nil)
        XCTAssertTrue(presenter.isOpen, "a Run on its way keeps the panel up")

        form.isSubmitting = false
        panel.cancelOperation(nil) // Esc
        await task.value
        XCTAssertFalse(presenter.isOpen)
    }

    /// Run with the CLI's refusal keeps the panel up; Run accepted closes it.
    func testRunClosesOnlyWhenAccepted() async throws {
        let ordered = Ordered()
        let presenter = AutomationStartFormPanel(orderIn: ordered.record)
        let form = model()
        var answers = ["the start form changed after this run was queued; run it again", nil]
        var sent: [[String: StartFormValue]] = []
        let (_, task) = await presentForm(presenter, form, ordered: ordered) { values in
            sent.append(values)
            return answers.removeFirst()
        }
        form.setText("OPS", for: "project")

        await presenter.run()
        XCTAssertTrue(presenter.isOpen, "a refusal stays in the form")
        await presenter.run()
        await task.value
        XCTAssertFalse(presenter.isOpen)
        XCTAssertEqual(sent.count, 2)
        XCTAssertEqual(sent.first?["project"], .string("OPS"))
    }

    /// Run while it cannot run (a required field empty) sends nothing.
    func testRunDisabledSendsNothing() async throws {
        let ordered = Ordered()
        let presenter = AutomationStartFormPanel(orderIn: ordered.record)
        var sent = 0
        let (_, task) = await presentForm(presenter, model(), ordered: ordered) { _ in
            sent += 1
            return nil
        }
        await presenter.run()
        XCTAssertEqual(sent, 0)
        XCTAssertTrue(presenter.isOpen)
        presenter.cancel()
        await task.value
    }

    /// A click outside (the panel resigns key) and the window's close cancel
    /// an idle form, never one whose Run is on its way.
    func testDelegateCancelsOnlyWhenIdle() async throws {
        var busy = true
        var cancelled = 0
        let keyLoss = KeyLossRule(keyWindow: { nil }, schedule: { $0() })
        let delegate = AutomationStartFormPanel.PanelDelegate(onCancel: { cancelled += 1 }, isBusy: { busy }, keyLoss: keyLoss)
        let panel = AutomationStartFormPanel.FormPanel()
        panel.delegate = delegate
        let resigned = Notification(name: NSWindow.didResignKeyNotification, object: panel)

        delegate.windowDidResignKey(resigned)
        XCTAssertFalse(delegate.windowShouldClose(panel), "the panel closes itself, through cancel")
        XCTAssertEqual(cancelled, 0, "a Run on its way keeps the form")

        busy = false
        delegate.windowDidResignKey(resigned)
        XCTAssertEqual(cancelled, 1)
        XCTAssertFalse(delegate.windowShouldClose(panel))
        XCTAssertEqual(cancelled, 2)
    }

    /// The same through the open panel: resigning key while submitting keeps
    /// it up; idle, it ends `present`.
    func testResignKeyClosesOnlyAnIdleForm() async throws {
        let ordered = Ordered()
        let presenter = AutomationStartFormPanel(orderIn: ordered.record, keyLoss: KeyLossRule(keyWindow: { nil }, schedule: { $0() }))
        let form = model()
        let (panel, task) = await presentForm(presenter, form, ordered: ordered)
        let resigned = Notification(name: NSWindow.didResignKeyNotification, object: panel)

        form.isSubmitting = true
        panel.delegate?.windowDidResignKey?(resigned)
        XCTAssertTrue(presenter.isOpen)

        form.isSubmitting = false
        panel.delegate?.windowDidResignKey?(resigned)
        await task.value
        XCTAssertFalse(presenter.isOpen)
    }

    /// "Turn on Dictation" at a field of the form takes the keyboard: the
    /// form and what was typed stay. A click elsewhere then still cancels.
    func testTheMicsPopoverKeepsTheFormAnotherWindowCancelsIt() async throws {
        let ordered = Ordered()
        var key: NSWindow?
        let presenter = AutomationStartFormPanel(orderIn: ordered.record, keyLoss: KeyLossRule(keyWindow: { key }, schedule: { $0() }))
        let form = model()
        let (panel, task) = await presentForm(presenter, form, ordered: ordered)
        form.setText("OPS", for: "project")
        let popover = NSWindow()
        popover.isReleasedWhenClosed = false
        popover.markAsDictationPopover()
        let resigned = Notification(name: NSWindow.didResignKeyNotification, object: panel)

        key = popover
        panel.delegate?.windowDidResignKey?(resigned)
        XCTAssertTrue(presenter.isOpen)
        XCTAssertEqual(form.payload()["project"], .string("OPS"))
        key = panel
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: popover)
        XCTAssertTrue(presenter.isOpen, "the keyboard came back")

        key = NSWindow()
        panel.delegate?.windowDidResignKey?(resigned)
        XCTAssertFalse(presenter.isOpen)
        presenter.cancel()
        await task.value
    }

    /// "Open Settings" in that popover: the app goes inactive, and the form
    /// waits with what was typed. Back in the app it takes the keyboard from
    /// the window macOS picked; then another window cancels it.
    func testOpeningDictationSettingsKeepsTheForm() async throws {
        let ordered = Ordered()
        var key: NSWindow?
        let keyLoss = KeyLossRule(keyWindow: { key }, isAppActive: { true }, takeKey: { key = $0 }, schedule: { $0() })
        let presenter = AutomationStartFormPanel(orderIn: ordered.record, keyLoss: keyLoss)
        let form = model()
        let (panel, task) = await presentForm(presenter, form, ordered: ordered)
        form.setText("OPS", for: "project")
        let resigned = Notification(name: NSWindow.didResignKeyNotification, object: panel)
        let other = NSWindow()
        other.isReleasedWhenClosed = false

        NotificationCenter.default.post(name: .dictationMayTakeFocus, object: nil)
        panel.delegate?.windowDidResignKey?(resigned)
        XCTAssertTrue(presenter.isOpen)
        key = other
        NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: nil)
        XCTAssertTrue(key === panel)
        XCTAssertTrue(presenter.isOpen)
        XCTAssertEqual(form.payload()["project"], .string("OPS"))

        key = other
        panel.delegate?.windowDidResignKey?(resigned)
        XCTAssertFalse(presenter.isOpen)
        presenter.cancel()
        await task.value
    }

    /// Settings opened from another window's mic, with no form up; and a form
    /// that closed while they were open.
    func testDictationSettingsCountOnlyForTheOpenForm() async throws {
        let ordered = Ordered()
        var taken = 0
        let keyLoss = KeyLossRule(keyWindow: { nil }, isAppActive: { true }, takeKey: { _ in taken += 1 }, schedule: { $0() })
        let presenter = AutomationStartFormPanel(orderIn: ordered.record, keyLoss: keyLoss)
        NotificationCenter.default.post(name: .dictationMayTakeFocus, object: nil)
        let (panel, task) = await presentForm(presenter, model(), ordered: ordered)
        panel.delegate?.windowDidResignKey?(Notification(name: NSWindow.didResignKeyNotification, object: panel))
        XCTAssertFalse(presenter.isOpen)
        presenter.cancel()
        await task.value

        let (next, nextTask) = await presentForm(presenter, model(), ordered: ordered)
        NotificationCenter.default.post(name: .dictationMayTakeFocus, object: nil)
        next.delegate?.windowDidResignKey?(Notification(name: NSWindow.didResignKeyNotification, object: next))
        XCTAssertTrue(presenter.isOpen)
        presenter.dismiss()
        await nextTask.value
        NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: nil)
        XCTAssertEqual(taken, 0, "a closed form does not come back")
    }

    /// The turn that decides may come after the form closed and a Run that
    /// started meanwhile; it cancels neither the next form nor that Run.
    func testALateKeyLossCancelsNeitherTheNextFormNorARun() async throws {
        let ordered = Ordered()
        var turns: [@MainActor () -> Void] = []
        let presenter = AutomationStartFormPanel(orderIn: ordered.record, keyLoss: KeyLossRule(keyWindow: { nil }, schedule: { turns.append($0) }))
        let (panel, task) = await presentForm(presenter, model(), ordered: ordered)
        panel.delegate?.windowDidResignKey?(Notification(name: NSWindow.didResignKeyNotification, object: panel))
        presenter.cancel()
        await task.value

        let form = model()
        let (next, nextTask) = await presentForm(presenter, form, ordered: ordered)
        turns.removeFirst()()
        XCTAssertTrue(presenter.isOpen)

        next.delegate?.windowDidResignKey?(Notification(name: NSWindow.didResignKeyNotification, object: next))
        form.isSubmitting = true
        turns.removeFirst()()
        XCTAssertTrue(presenter.isOpen, "the Run is on its way by now")
        form.isSubmitting = false
        presenter.cancel()
        await nextTask.value
    }

    /// The editor's Stop closes the form even while its Run is on its way.
    func testDismissClosesEvenWhileSubmitting() async throws {
        let ordered = Ordered()
        let presenter = AutomationStartFormPanel(orderIn: ordered.record)
        let form = model()
        let (_, task) = await presentForm(presenter, form, ordered: ordered)
        form.isSubmitting = true

        presenter.dismiss()
        await task.value
        XCTAssertFalse(presenter.isOpen)
    }

    /// Ten textareas on a 700 pt screen: the fields scroll, and the whole
    /// form (Run and Cancel included) stays within the screen.
    func testTallFormFitsTheScreen() {
        let fields = (1...10).map { StartFormField(key: "note\($0)", label: "Note \($0)", type: .textarea) }
        let subject = StartFormSubject(id: 5, name: "ACME report", lead: "", inputs: fields, mode: .run)
        let form = StartFormModel(subject: subject, initial: StartFormPrefill.defaults(fields))
        let view = StartFormView(model: form, maxFieldsHeight: StartFormView.maxFieldsHeight(screenHeight: 700),
                                 run: {}, cancel: {})
        let height = NSHostingController(rootView: view).view.fittingSize.height
        XCTAssertLessThanOrEqual(height, 700)
        XCTAssertGreaterThan(height, StartFormView.textareaHeight * 2)

        let uncapped = StartFormView(model: form, run: {}, cancel: {})
        XCTAssertGreaterThan(NSHostingController(rootView: uncapped).view.fittingSize.height, 700,
                             "the sample is taller than the screen without the cap")
    }

    /// An onboarded app state over a test database (no window).
    private func withAppState(_ body: (AppState, DatabaseManager) async throws -> Void) async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "AutomationStartFormPanelTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }
        try await body(appState, manager)
    }

    /// The tray's "Run …?" alert names the automation as it is at the click
    /// (the row quick run re-read), not as the menu listed it.
    func testTrayConfirmShowsTheCurrentRow() async throws {
        try await withAppState { appState, manager in
            let id = try await manager.dbPool.write { db in
                try TestDatabase.insertAutomation(db, slug: "report", name: "Old name", triggerKind: "button",
                                                  triggerSpec: #"{"button":{"label":"Report","confirm":true}}"#)
            }
            appState.quickRunCenter?.reload()
            try await manager.dbPool.write { db in
                try db.execute(sql: "UPDATE automations SET name = 'New name' WHERE id = ?", arguments: [id])
            }
            var asked: [String] = []
            let alerts = TrayAutomationAlerts(confirmRun: { row in
                asked.append(row.name)
                return false
            }, showRefusal: { _ in })

            await appState.runAutomationFromTray(id, alerts: alerts)

            XCTAssertEqual(asked, ["New name"])
        }
    }

    /// A refusal of several lines under a tall form: the fields and the
    /// message scroll together, and the panel (Run and Cancel included)
    /// still fits a 700 pt screen.
    func testTallFormWithALongRefusalFitsTheScreen() {
        let fields = (1...10).map { StartFormField(key: "note\($0)", label: "Note \($0)", type: .textarea) }
        let subject = StartFormSubject(id: 5, name: "ACME report", lead: "", inputs: fields, mode: .run)
        let form = StartFormModel(subject: subject, initial: StartFormPrefill.defaults(fields))
        form.inlineError = (1...20).map { "Line \($0) of the CLI's refusal." }.joined(separator: "\n")
        let view = StartFormView(model: form, maxFieldsHeight: StartFormView.maxFieldsHeight(screenHeight: 700),
                                 run: {}, cancel: {})
        XCTAssertLessThanOrEqual(NSHostingController(rootView: view).view.fittingSize.height, 700)
    }

    /// A tray click on a recipe with a start form that ends `.cancelled`
    /// (the form closed without Run) shows no alert at all.
    func testTrayFormCancelledShowsNoAlert() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "AutomationStartFormPanelTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }
        let id = try await manager.dbPool.write { db in
            let id = try TestDatabase.insertAutomation(db, slug: "report", name: "ACME report", triggerKind: "button",
                                                       triggerSpec: #"{"button":{"label":"Report","confirm":true}}"#)
            try db.execute(sql: "UPDATE automations SET inputs_json = ? WHERE id = ?",
                           arguments: [#"[{"key":"project","label":"Project","type":"text"}]"#, id])
            return id
        }
        let runner = FakeCLIRunner(stdout: Data())
        let presenter = ClosingPresenter()
        try XCTUnwrap(appState.automationsViewModel).launcher =
            AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter)
        appState.quickRunCenter?.reload()
        var asked = 0
        var refusals: [String] = []
        let alerts = TrayAutomationAlerts(confirmRun: { _ in
            asked += 1
            return true
        }, showRefusal: { refusals.append($0) })

        await appState.runAutomationFromTray(id, alerts: alerts)

        XCTAssertEqual(presenter.presented, 1, "the form came up")
        XCTAssertEqual(asked, 0, "no Run …? alert")
        XCTAssertEqual(refusals, [], "no refusal alert")
        XCTAssertEqual(runner.invocations, [])
    }

    /// A refusal that appears below the fold is scrolled into view; a
    /// cleared one moves nothing.
    func testRefusalIsScrolledIntoView() {
        XCTAssertEqual(StartFormView.scrollTarget(inlineError: "the start form changed"), StartFormView.errorID)
        XCTAssertNil(StartFormView.scrollTarget(inlineError: nil))
    }

    func testFooterHint() {
        XCTAssertEqual(StartFormView.hint(rerunOf: 41), "Rerun: values from run #41 · Esc cancels")
        XCTAssertEqual(StartFormView.hint(rerunOf: nil), "Esc cancels")
        XCTAssertEqual(StartFormView.hint(rerunOf: 41, submitting: true), "Rerun: values from run #41",
                       "Esc does nothing while Run is on its way")
        XCTAssertEqual(StartFormView.hint(rerunOf: nil, submitting: true), "")
        XCTAssertEqual(StartFormView.rangeHint(Self.inputs[3]), "1–90")
        XCTAssertEqual(StartFormView.rangeHint(StartFormField(key: "n", label: "N", type: .number, min: 2)), "at least 2")
        XCTAssertNil(StartFormView.rangeHint(StartFormField(key: "n", label: "N", type: .number)))
    }
}

/// A start form the owner closes without Run (no window).
@MainActor
private final class ClosingPresenter: StartFormPresenting {
    private(set) var presented = 0
    func present(_ model: StartFormModel, submit: @escaping @MainActor ([String: StartFormValue]) async -> String?) async {
        presented += 1
    }

    func bringForward() {}
    func dismiss() {}
}

/// Records each ordering-in of the panel; `next()` returns the next one —
/// its own continuation, no clock.
@MainActor
private final class Ordered {
    private(set) var count = 0
    private var panels: [NSPanel] = []
    private var waiter: CheckedContinuation<NSPanel, Never>?

    func record(_ panel: NSPanel) {
        count += 1
        if let waiter {
            self.waiter = nil
            waiter.resume(returning: panel)
        } else {
            panels.append(panel)
        }
    }

    func next() async -> NSPanel {
        if !panels.isEmpty { return panels.removeFirst() }
        return await withCheckedContinuation { waiter = $0 }
    }
}
