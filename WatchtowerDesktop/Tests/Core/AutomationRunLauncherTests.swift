import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// A presenter that runs `onPresent` while its form is "up"; returning from
/// it is the panel closing.
@MainActor
private final class FakeStartFormPresenter: StartFormPresenting {
    typealias Submit = @MainActor ([String: StartFormValue]) async -> String?

    var presented: [StartFormModel] = []
    var broughtForward = 0
    var onPresent: (StartFormModel, @escaping Submit) async -> Void = { _, _ in }

    func present(_ model: StartFormModel, submit: @escaping Submit) async {
        presented.append(model)
        await onPresent(model, submit)
    }

    func bringForward() {
        broughtForward += 1
    }

    func dismiss() {}
}

/// Holds the fake CLI's answer until the test opens it — no clock.
private actor Gate {
    private var isOpen = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if isOpen { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func open() {
        isOpen = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}

/// Every manual run goes through one launcher (spec §3.1): a recipe with a
/// start form shows it first; one without runs exactly as before.
@MainActor
final class AutomationRunLauncherTests: XCTestCase {
    nonisolated private static let runJSON = #"{"run_id":12,"coalesced":false,"daemon_running":true}"#
    nonisolated private static let inputs = [
        StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"], required: true),
        StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90)
    ]

    private func subject(_ inputs: [StartFormField] = inputs, mode: StartFormSubject.Mode = .run) -> StartFormSubject {
        StartFormSubject(id: 5, name: "ACME report", lead: "Weekly numbers.", inputs: inputs, mode: mode)
    }

    private func launcher(
        _ json: String = runJSON,
        withPresenter: Bool = true
    ) -> (AutomationRunLauncher, FakeCLIRunner, FakeStartFormPresenter?) {
        let presenter = withPresenter ? FakeStartFormPresenter() : nil
        let runner = FakeCLIRunner(stdout: Data(json.utf8))
        return (AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter), runner, presenter)
    }

    func testNoInputsRunsWithSameArgs() async throws {
        let (launcher, runner, presenter) = launcher()
        let outcome = try await launcher.run(subject([]))
        guard case let .ran(result) = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(result.runID, 12)
        XCTAssertEqual(runner.invocations, [["automations", "run", "5", "--json"]])
        XCTAssertEqual(presenter?.presented.count, 0)

        _ = try await launcher.run(subject([]), rerunOf: 3, remembered: ["gone": .string("x")])
        XCTAssertEqual(runner.invocations.last, ["automations", "run", "5", "--rerun-of", "3", "--json"])
        XCTAssertFalse(AutomationRunLauncher.formIsConfirmation([]))
        XCTAssertTrue(AutomationRunLauncher.formIsConfirmation(Self.inputs))
    }

    func testCancelQueuesNothing() async throws {
        let (launcher, runner, presenter) = launcher()
        presenter?.onPresent = { _, _ in }
        let outcome = try await launcher.run(subject())
        XCTAssertEqual(outcome, .cancelled)
        XCTAssertEqual(runner.invocations, [])
        XCTAssertEqual(presenter?.presented.count, 1)
        XCTAssertFalse(launcher.formIsOpen)
    }

    func testSubmitSendsInputJSON() async throws {
        let (launcher, runner, presenter) = launcher()
        presenter?.onPresent = { model, submit in
            XCTAssertTrue(launcher.formIsOpen)
            model.setText("OPS", for: "project")
            let message = await submit(model.payload())
            XCTAssertNil(message)
        }
        let outcome = try await launcher.run(subject())
        guard case let .ran(result) = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(result.runID, 12)
        XCTAssertEqual(runner.invocations,
                       [["automations", "run", "5", "--json", "--input", #"{"days":7,"project":"OPS"}"#]])
        XCTAssertFalse(launcher.formIsOpen)
    }

    /// Review Focus 3: the CLI's refusal is shown inline and the form stays
    /// up with the typed values; Run works again.
    func testValidatorMessageKeepsFormUp() async throws {
        let (launcher, runner, presenter) = launcher()
        let refusal = "Note is 4097 bytes; the limit is 4096"
        runner.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: refusal + "\n")
        presenter?.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            let first = await submit(model.payload())
            XCTAssertEqual(first, refusal)
            XCTAssertEqual(model.inlineError, refusal)
            XCTAssertTrue(launcher.formIsOpen)
            XCTAssertEqual(model.values["project"], .string("OPS"), "the typed values stay")
            XCTAssertFalse(model.isSubmitting)
            runner.shouldThrow = nil
            let second = await submit(model.payload())
            XCTAssertNil(second)
            XCTAssertNil(model.inlineError)
        }
        let outcome = try await launcher.run(subject())
        guard case .ran = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(runner.invocations.count, 2)
    }

    /// Without a form too, each CLI call is bracketed: `onSubmit` before it,
    /// `onAttemptEnd` after it — queued or refused — so a caller's count of
    /// calls on their way never leaks.
    func testFormlessCallIsBracketedBySubmitAndEnd() async throws {
        let (launcher, runner, _) = launcher()
        var events: [String] = []
        let start: @MainActor () -> String? = {
            events.append("start")
            return nil
        }
        let end: @MainActor (Bool) -> Void = { events.append("end queued=\($0)") }

        _ = try await launcher.run(subject([]), onSubmit: start, onAttemptEnd: end)
        runner.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: "refused")
        _ = try? await launcher.run(subject([]), onSubmit: start, onAttemptEnd: end)

        XCTAssertEqual(events, ["start", "end queued=true", "start", "end queued=false"])
    }

    /// Every refusal is a new scroll request, the same text twice included:
    /// the form brings each one into view.
    func testEachRefusalBumpsTheScrollToken() async throws {
        let (launcher, runner, presenter) = launcher()
        runner.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: "the start form changed; run it again")
        var tokens: [Int] = []
        presenter?.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
            tokens.append(model.refusals)
            _ = await submit(model.payload())
            tokens.append(model.refusals)
        }

        _ = try await launcher.run(subject())

        XCTAssertEqual(tokens, [1, 2], "two identical refusals, two scroll requests")
    }

    /// A press while the form cannot run (a required field empty, a number
    /// that does not parse) sends nothing: a bad number is never dropped and
    /// replaced by its default.
    func testSubmitWhileBlockedSendsNothing() async throws {
        let (launcher, runner, presenter) = launcher()
        presenter?.onPresent = { model, submit in
            let empty = await submit(model.payload())
            XCTAssertEqual(empty, "Project is required")
            model.setText("OPS", for: "project")
            model.setNumberText("abc", for: "days")
            let bad = await submit(model.payload())
            XCTAssertEqual(bad, "Days back must be a number")
            XCTAssertEqual(model.inlineError, "Days back must be a number")
        }
        let outcome = try await launcher.run(subject())
        XCTAssertEqual(outcome, .cancelled)
        XCTAssertEqual(runner.invocations, [])
    }

    /// D8: a rerun's form is prefilled from run R by the prefill rule and
    /// sends both flags.
    func testRerunOpensPrefilledFormAndSendsBothFlags() async throws {
        let (launcher, runner, presenter) = launcher()
        let remembered: [String: StartFormValue] = ["project": .string("OPS"), "days": .number(120), "gone": .bool(true)]
        presenter?.onPresent = { model, submit in
            XCTAssertEqual(model.values, StartFormPrefill.values(schema: Self.inputs, from: remembered))
            XCTAssertEqual(model.values, ["project": .string("OPS"), "days": .number(7)])
            XCTAssertTrue(model.prefilled)
            XCTAssertEqual(model.rerunOf, 9, "the panel names the source run")
            _ = await submit(model.payload())
        }
        _ = try await launcher.run(subject(), rerunOf: 9, remembered: remembered)
        XCTAssertEqual(runner.invocations, [["automations", "run", "5", "--rerun-of", "9", "--json",
                                             "--input", #"{"days":7,"project":"OPS"}"#]])
    }

    /// D10: a new form opens with the defaults, whatever an earlier run had.
    func testNewFormUsesDefaults() async throws {
        let (launcher, _, presenter) = launcher()
        presenter?.onPresent = { model, _ in
            XCTAssertEqual(model.values, StartFormPrefill.defaults(Self.inputs))
            XCTAssertFalse(model.prefilled)
        }
        _ = try await launcher.run(subject())
        XCTAssertEqual(presenter?.presented.count, 1)
    }

    /// Review Focus 5 / D15: one form at a time.
    func testSecondFormWhileOneIsOpenIsRefused() async throws {
        let (launcher, runner, presenter) = launcher()
        presenter?.onPresent = { model, submit in
            let second = try? await launcher.run(self.subject(mode: .run))
            XCTAssertEqual(second, .cancelled)
            XCTAssertEqual(presenter?.broughtForward, 1)
            XCTAssertEqual(model.notice, "Finish this form first")
            XCTAssertEqual(presenter?.presented.count, 1, "no second panel")
            // A form-less run is refused too while the form is up.
            let plain = try? await launcher.run(self.subject([]))
            XCTAssertEqual(plain, .cancelled)
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
        }
        let outcome = try await launcher.run(subject())
        guard case .ran = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(runner.invocations.count, 1)
    }

    func testDryRunAndPreviewModes() async throws {
        let dry = #"{"run_id":3,"status":"succeeded","error":"","input_tokens":1,"output_tokens":1}"#
        let (dryLauncher, dryRunner, dryPresenter) = launcher(dry)
        dryPresenter?.onPresent = { model, submit in
            model.setText("WT", for: "project")
            _ = await submit(model.payload())
        }
        let dryOutcome = try await dryLauncher.run(subject(mode: .dryRun))
        guard case let .dryRan(result) = dryOutcome else { return XCTFail("\(dryOutcome)") }
        XCTAssertEqual(result.runID, 3)
        XCTAssertEqual(dryRunner.invocations,
                       [["automations", "dry-run", "5", "--json", "--input", #"{"days":7,"project":"WT"}"#]])
        XCTAssertEqual(dryRunner.origins, [.owner])

        let preview = #"{"ok":true,"errors":[],"manifest":{"name":"N","slug":"","trigger_kind":"manual","#
            + #""trigger":"manual","permissions":[],"outputs":[],"budget_tokens":1,"budget_minutes":1}}"#
        let (previewLauncher, previewRunner, previewPresenter) = launcher(preview)
        previewPresenter?.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
        }
        let mode = StartFormSubject.Mode.preview(text: "RECIPE", slug: "acme", workbench: 3, builtin: nil)
        let previewOutcome = try await previewLauncher.run(subject(mode: mode))
        guard case let .previewed(entry) = previewOutcome else { return XCTFail("\(previewOutcome)") }
        XCTAssertTrue(entry.ok)
        XCTAssertEqual(previewRunner.invocations, [["automations", "preview", "--stdin", "--json", "--slug", "acme",
                                                    "--workbench", "3", "--input", #"{"days":7,"project":"OPS"}"#]])
        XCTAssertEqual(previewRunner.stdinInputs, [Data("RECIPE".utf8)])

        // Without a form both modes run as before.
        let (plain, plainRunner, _) = launcher(dry)
        _ = try await plain.run(subject([], mode: .dryRun))
        XCTAssertEqual(plainRunner.invocations, [["automations", "dry-run", "5", "--json"]])
    }

    /// A form with no presenter to show it is never skipped (a `confirm:
    /// true` recipe's form is its confirmation).
    func testInputsWithoutPresenterRunNothing() async throws {
        let (launcher, runner, _) = launcher(withPresenter: false)
        do {
            _ = try await launcher.run(subject())
            XCTFail("expected a refusal")
        } catch {
            XCTAssertEqual(AutomationsViewModel.message(for: error), AutomationRunLauncher.noPresenterMessage)
        }
        XCTAssertEqual(runner.invocations, [])
    }

    // MARK: - Review round 1

    /// The panel closed (Esc, a click outside) while a Run was on its way:
    /// the launcher waits for it, reports the queued run, and keeps the
    /// form "open" until then, so a second form cannot queue another run.
    func testCloseDuringSubmitWaitsForTheRun() async throws {
        let (launcher, runner, presenter) = launcher()
        let gate = Gate()
        runner.onRun = { _ in await gate.wait() }
        presenter?.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            Task { _ = await submit(model.payload()) }
            await runner.untilInvocations(1)
            XCTAssertTrue(model.isSubmitting)
            XCTAssertFalse(model.canRun)
        } // returns: the panel closed mid-submit
        let running = Task { try await launcher.run(self.subject()) }
        await runner.untilInvocations(1)
        XCTAssertTrue(launcher.formIsOpen)
        let second = try await launcher.run(subject())
        XCTAssertEqual(second, .cancelled, "no second form while the first run is on its way")
        await gate.open()
        let outcome = try await running.value
        guard case let .ran(result) = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(result.runID, 12)
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertFalse(launcher.formIsOpen)
    }

    /// A Run press clears the last refusal; a press while one is on its way
    /// sends nothing and gets the same answer (no stale refusal, no status
    /// text through the error channel).
    func testPressWhileInFlightSendsNothingNew() async throws {
        let (launcher, runner, presenter) = launcher()
        let gate = Gate()
        runner.onRun = { _ in await gate.wait() }
        presenter?.onPresent = { model, submit in
            model.inlineError = "Days back must be at most 90"
            model.setText("OPS", for: "project")
            let first = Task { await submit(model.payload()) }
            await runner.untilInvocations(1)
            XCTAssertNil(model.inlineError, "cleared when the submit starts")
            let second = Task { await submit(model.payload()) }
            await gate.open()
            let answers = [await first.value, await second.value]
            XCTAssertEqual(answers, [nil, nil])
            XCTAssertNil(model.inlineError)
        }
        let outcome = try await launcher.run(subject())
        guard case .ran = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(runner.invocations.count, 1)
    }

    /// A watch recipe (personal, `sync` trigger) and a built-in take no
    /// start form values (the CLI refuses `--input`): they run as before.
    func testWatchAndBuiltinRunWithoutAForm() async throws {
        let form = #"[{"key":"days","label":"Days back","type":"number","default":7}]"#
        let watch = Automation(id: 5, slug: "acme-watch", name: "ACME watch", triggerKind: "sync",
                               triggerSpecJSON: #"{"sync":"custom_tracks"}"#,
                               inputs: try XCTUnwrap(StartFormField.decodeList(form)))
        XCTAssertEqual(StartFormSubject(automation: watch).inputs, [])
        let builtin = Automation(id: 5, slug: "morning-brief", origin: .builtin, builtinID: "morning-brief",
                                 inputs: try XCTUnwrap(StartFormField.decodeList(form)))
        XCTAssertEqual(StartFormSubject(automation: builtin).inputs, [])
        let plain = Automation(id: 5, slug: "acme", recipeText: "---\nname: acme\n---\nWeekly numbers.\n\nMore.\n",
                               inputs: try XCTUnwrap(StartFormField.decodeList(form)))
        XCTAssertEqual(StartFormSubject(automation: plain).inputs.map(\.key), ["days"])

        let (launcher, runner, presenter) = launcher()
        _ = try await launcher.run(StartFormSubject(automation: watch))
        XCTAssertEqual(runner.invocations, [["automations", "run", "5", "--json"]])
        XCTAssertEqual(presenter?.presented.count, 0)
    }

    /// The editor's Dry run of a draft: a watch draft (either trigger
    /// spelling) or a built-in's copy has no form; another draft takes the
    /// form `validate --json` read.
    func testPreviewSubjectFromADraft() throws {
        func makeFields(kind: String?) throws -> AutomationsCLI.ValidateResult.Fields {
            let kindKey = kind.map { #","trigger_kind":"\#($0)""# } ?? ""
            return try JSONDecoder().decode(AutomationsCLI.ValidateResult.Fields.self, from: Data(
                (#"{"trigger":"manual"\#(kindKey),"inputs":[{"key":"days","label":"Days back","type":"number","#
                    + #""default":7}]}"#).utf8))
        }
        let manual = "---\nname: acme\ntrigger:\n  manual: true\n---\nWeekly numbers.\n"
        // validate --json words a sync trigger "manual"; its trigger_kind says sync.
        let watch = try makeFields(kind: "sync")
        XCTAssertEqual(watch.triggerKind, "sync")
        XCTAssertEqual(StartFormSubject.preview(text: manual, slug: "acme", workbench: nil, builtin: nil, name: "acme",
                                                fields: watch).inputs, [])
        let fields = try makeFields(kind: "manual")
        XCTAssertEqual(try makeFields(kind: nil).triggerKind, "", "an older CLI: no key")
        let copy = StartFormSubject.preview(text: manual, slug: nil, workbench: nil, builtin: "morning-brief",
                                            name: "Morning brief", fields: fields)
        XCTAssertEqual(copy.inputs, [])
        let draft = StartFormSubject.preview(text: manual, slug: "acme", workbench: 3, builtin: nil, name: "acme",
                                             fields: fields)
        XCTAssertEqual(draft.inputs.map(\.key), ["days"])
        XCTAssertEqual(draft.lead, "Weekly numbers.")
        XCTAssertEqual(draft.mode, .preview(text: manual, slug: "acme", workbench: 3, builtin: nil))
        XCTAssertFalse(draft.formUnreadable)
    }

    /// A form this build cannot read is never run as "no form": the launcher
    /// refuses with a clear message and sends nothing.
    func testUnreadableFormRefuses() async throws {
        let queue = try TestDatabase.create()
        let id = try await queue.write { db in
            let id = try TestDatabase.insertAutomation(db, slug: "acme")
            try db.execute(sql: "UPDATE automations SET inputs_json = '[{\"key\":\"x\"}]' WHERE id = ?", arguments: [id])
            return id
        }
        let read = try await queue.read { db in try AutomationQueries.fetchAutomation(db, id: id) }
        let automation = try XCTUnwrap(read)
        XCTAssertTrue(automation.inputsUnreadable)
        let subject = StartFormSubject(automation: automation)
        XCTAssertTrue(subject.formUnreadable)
        let (launcher, runner, presenter) = launcher()
        do {
            _ = try await launcher.run(subject)
            XCTFail("expected a refusal")
        } catch {
            XCTAssertEqual(AutomationsViewModel.message(for: error),
                           "This automation's start form can't be read here — update Watchtower")
        }
        XCTAssertEqual(runner.invocations, [])
        XCTAssertEqual(presenter?.presented.count, 0)
    }
}
