import AppKit
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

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

    func testFooterHint() {
        XCTAssertEqual(StartFormView.hint(rerunOf: 41), "Rerun: values from run #41 · Esc cancels")
        XCTAssertEqual(StartFormView.hint(rerunOf: nil), "Esc cancels")
        XCTAssertEqual(StartFormView.rangeHint(Self.inputs[3]), "1–90")
        XCTAssertEqual(StartFormView.rangeHint(StartFormField(key: "n", label: "N", type: .number, min: 2)), "at least 2")
        XCTAssertNil(StartFormView.rangeHint(StartFormField(key: "n", label: "N", type: .number)))
    }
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
