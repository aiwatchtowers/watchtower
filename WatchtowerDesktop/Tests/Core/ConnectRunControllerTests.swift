import Foundation
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// The rules of one connect assistant run (agent connect spec §5.3, §5.4,
/// §8) over a fake driver and a test clock: nothing here waits on real time.
@MainActor
final class ConnectRunControllerTests: XCTestCase {
    private var clock = ConnectTestClock()
    private var runs: [(controller: ConnectRunController, driver: FakeConnectDriver)] = []

    override func setUp() async throws {
        try await super.setUp()
        clock = ConnectTestClock()
        runs = []
    }

    // MARK: - Fixtures

    private func makeController(_ driver: FakeConnectDriver) -> ConnectRunController {
        let controller = ConnectRunController(driver: driver, clock: clock)
        runs.append((controller, driver))
        return controller
    }

    /// Returns once the clock has `count` sleeps registered (the timers of
    /// the calls the test holds). A call of `calls` answered first was never
    /// held: the test fails then and gives up its runs, so every call still
    /// held answers `closed`, and throws, so the test stops at this point
    /// instead of reaching a later wait that a closed run never satisfies.
    private func whenHeld<Answer: Sendable>(
        _ calls: Task<Answer, Never>..., sleepers count: Int = 1, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        guard let answer = await clock.sleepers(count, orAnswer: calls) else { return }
        XCTFail("a call the test holds was answered at once: \(answer)", file: file, line: line)
        for run in runs {
            run.controller.end()
            run.driver.abandon()
        }
        throw NotHeld()
    }

    private struct NotHeld: Error {}

    private func request(_ tool: String, _ args: String = "{}") -> ConnectWireRequest {
        ConnectWireRequest(id: 7, tool: tool, args: Data(args.utf8))
    }

    /// The answer as canonical JSON, or "error:<code>".
    private static func text(_ response: ConnectWireResponse) -> String {
        if let error = response.error { return "error:\(error.code.rawValue)" }
        return response.result.flatMap { String(bytes: $0.data, encoding: .utf8) } ?? "none"
    }

    private func call(_ controller: ConnectRunController, _ tool: String, _ args: String = "{}") async -> String {
        Self.text(await controller.handle(request(tool, args)))
    }

    /// A call that is expected to be held; `sleepers` returns once its timer runs.
    private func hold(_ controller: ConnectRunController, _ tool: String, _ args: String = "{}") -> Task<String, Never> {
        let req = request(tool, args)
        return Task { Self.text(await controller.handle(req)) }
    }

    private let waiting = #"{"state":"waiting"}"#
    private let timeout = #"{"state":"timeout"}"#

    private func pkceDriver() -> FakeConnectDriver {
        let driver = FakeConnectDriver()
        driver.confirms["pkce"] = .slackPKCE
        return driver
    }

    // MARK: - Starts

    func testSixthStartRefused() async {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        for n in 1...5 {
            let started = await call(controller, "connect_start")
            XCTAssertEqual(started, #"{"flow_id":"flow-\#(n)"}"#)
            let cancelled = await call(controller, "connect_cancel")
            XCTAssertEqual(cancelled, "{}")
        }
        let sixth = await call(controller, "connect_start")
        XCTAssertEqual(sixth, "error:limit")
        XCTAssertEqual(driver.starts.count, 5)
        XCTAssertEqual(controller.startsUsed, ConnectRunController.maxStarts)
    }

    func testSecondStartWhileFlowRunsIsBusy() async {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        let first = await call(controller, "connect_start")
        XCTAssertEqual(first, #"{"flow_id":"flow-1"}"#)
        let second = await call(controller, "connect_start")
        XCTAssertEqual(second, "error:busy")
        XCTAssertEqual(driver.starts.count, 1)
    }

    func testPolicyBlockedStartRefusedBeforeDriver() async {
        let driver = FakeConnectDriver()
        driver.allowed = false
        let controller = makeController(driver)
        let answer = await call(controller, "connect_start", #"{"pkce":true}"#)
        XCTAssertEqual(answer, "error:policy")
        XCTAssertTrue(driver.starts.isEmpty)
        XCTAssertNil(controller.pendingCard)
        XCTAssertEqual(controller.startsUsed, 0)
    }

    func testStartOptionsReachDriverAsStrings() async {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start", #"{"code":"https://acme.example.com/connect","dry":false}"#)
        XCTAssertEqual(driver.starts, [["code": "https://acme.example.com/connect", "dry": "false"]])
        let refused = await call(controller, "connect_start", #"{"port":993}"#)
        XCTAssertEqual(refused, "error:bad_args")
    }

    // MARK: - Confirm cards

    func testNoToolResolvesConfirm() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        let first = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(first)
        XCTAssertEqual(controller.pendingCard, .confirm(.slackPKCE))
        XCTAssertEqual(controller.state, .confirm(.slackPKCE))

        // Every other tool answers on its own; none presses the card.
        for (tool, args) in [("connect_status", "{}"), ("connect_cancel", "{}"), ("connect_wait", "{}"),
                             ("set_fields", #"{"confirm":"yes"}"#), ("choose", #"{"what":"jira_boards"}"#),
                             ("request_secret", #"{"kind":"slack_config_token","label":"Token"}"#),
                             ("company_publish", "{}"), ("slack_live_probe", #"{"provider":"claude"}"#)] {
            _ = await call(controller, tool, args)
        }
        // A start with other options never gets this card's answer.
        let other = await call(controller, "connect_start", #"{"confirm":true}"#)
        XCTAssertEqual(other, "error:busy")
        // The same connect_start again re-attaches to the same card.
        let second = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(second, sleepers: 2)
        XCTAssertEqual(controller.pendingCard, .confirm(.slackPKCE))
        XCTAssertTrue(driver.starts.isEmpty)
        XCTAssertEqual(controller.startsUsed, 0)

        controller.answerConfirm(true)
        let firstAnswer = await first.value
        let secondAnswer = await second.value
        XCTAssertEqual(firstAnswer, #"{"flow_id":"flow-1"}"#)
        XCTAssertEqual(secondAnswer, #"{"flow_id":"flow-1"}"#)
        XCTAssertEqual(driver.starts, [["pkce": "true"]])
        XCTAssertNil(controller.pendingCard)
        XCTAssertEqual(controller.startsUsed, 1)
    }

    func testDeclinedConfirmStartsNothing() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        let held = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(held)
        controller.answerConfirm(false)
        let answer = await held.value
        XCTAssertEqual(answer, #"{"state":"declined"}"#)
        XCTAssertTrue(driver.starts.isEmpty)
        XCTAssertEqual(controller.startsUsed, 0)
        XCTAssertNil(controller.pendingCard)
    }

    func testConfirmWaitReturnsWaitingAfterBudget() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        let first = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(first)
        clock.advance(by: ConnectWire.waitBudget)
        let firstAnswer = await first.value
        XCTAssertEqual(firstAnswer, waiting)
        XCTAssertEqual(controller.pendingCard, .confirm(.slackPKCE))

        // The re-call holds on the same card; at 44 s it is still held.
        let second = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(second)
        clock.advance(by: .seconds(44))
        controller.answerConfirm(true)
        let secondAnswer = await second.value
        XCTAssertEqual(secondAnswer, #"{"flow_id":"flow-1"}"#)
        XCTAssertEqual(driver.starts.count, 1)
    }

    /// Re-calls `tool` until the step's budget is spent: 19 `waiting`
    /// answers, then `timeout` on the 20th (15 minutes of 45-s calls).
    private func exhaust(_ controller: ConnectRunController, _ tool: String, _ args: String) async throws {
        for n in 1...ConnectRunController.maxCallsPerStep {
            let held = hold(controller, tool, args)
            try await whenHeld(held)
            clock.advance(by: ConnectWire.waitBudget)
            let answer = await held.value
            XCTAssertEqual(answer, n < ConnectRunController.maxCallsPerStep ? waiting : timeout, "\(tool) call \(n)")
        }
        XCTAssertEqual(controller.state, .failed(.timedOut))
        XCTAssertNil(controller.pendingCard)
    }

    func testWaitBudgetExhaustedEndsWithTimeout() async throws {
        // A confirm-gated call.
        let confirmDriver = pkceDriver()
        let confirmRun = makeController(confirmDriver)
        try await exhaust(confirmRun, "connect_start", #"{"pkce":true}"#)
        confirmRun.answerConfirm(true)  // the card is gone: nothing starts
        XCTAssertTrue(confirmDriver.starts.isEmpty)

        // request_secret.
        let secretDriver = FakeConnectDriver()
        let secretRun = makeController(secretDriver)
        try await exhaust(secretRun, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        secretRun.sendSecret("late")
        XCTAssertTrue(secretDriver.secrets.isEmpty)

        // connect_wait: one driver wait the whole time; the abandoned flow is cancelled.
        let flowDriver = FakeConnectDriver()
        let flowRun = makeController(flowDriver)
        _ = await call(flowRun, "connect_start")
        try await exhaust(flowRun, "connect_wait", "{}")
        XCTAssertEqual(flowDriver.waits, ["flow-1"])
        XCTAssertEqual(flowDriver.cancels, ["flow-1"])
        XCTAssertNil(flowRun.activeFlow)
        XCTAssertEqual(ConnectRunController.maxWaitPerStep, .seconds(900))
    }

    // MARK: - Secrets

    func testRequestSecretReturnsOnlyAfterSend() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        let held = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Configuration access token"}"#)
        try await whenHeld(held)
        XCTAssertEqual(controller.pendingCard, .secret(kind: "slack_config_token", label: "Configuration access token"))
        XCTAssertEqual(controller.state, .secret(label: "Configuration access token"))
        clock.advance(by: .seconds(44))
        XCTAssertTrue(driver.secrets.isEmpty)

        controller.sendSecret("xoxe-sample")
        let answer = await held.value
        XCTAssertEqual(answer, #"{"result":{"stage":"install"},"state":"sent"}"#)
        XCTAssertEqual(driver.secrets.map(\.kind), ["slack_config_token"])
        XCTAssertNil(controller.pendingCard)
    }

    func testCancelledSecretCard() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        let held = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        try await whenHeld(held)
        controller.cancelSecret()
        let answer = await held.value
        XCTAssertEqual(answer, #"{"state":"cancelled"}"#)
        XCTAssertTrue(driver.secrets.isEmpty)
        XCTAssertNil(controller.pendingCard)
    }

    func testRequestSecretKindOutsidePlaybookRefused() async {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        let outside = await call(controller, "request_secret", #"{"kind":"imap_password","label":"Password"}"#)
        XCTAssertEqual(outside, "error:bad_args")
        let longLabel = String(repeating: "a", count: 81)
        let tooLong = await call(controller, "request_secret", #"{"kind":"slack_config_token","label":"\#(longLabel)"}"#)
        XCTAssertEqual(tooLong, "error:bad_args")
        XCTAssertNil(controller.pendingCard)

        // A kind the company driver does not declare is refused there too.
        let company = FakeCompanyDriver()
        let companyRun = makeController(company)
        let imap = await call(companyRun, "request_secret", #"{"kind":"imap_password","label":"Password"}"#)
        XCTAssertEqual(imap, "error:bad_args")
        XCTAssertNil(companyRun.pendingCard)
    }

    /// F3 relaxed: the company's Slack step takes the configuration token
    /// through request_secret; an existing app's update waits on the
    /// customer's confirm card on the same step.
    func testCompanySlackTokenThenUpdateConfirm() async throws {
        let company = FakeConfirmingCompanyDriver()
        let controller = makeController(company)
        let held = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        try await whenHeld(held)
        XCTAssertEqual(controller.pendingCard, .secret(kind: "slack_config_token", label: "Token"))
        let update = ConnectAssistantConfirm.slackUpdate(changes: ["Turn on PKCE sign-in"], pkce: true)
        company.secretConfirms["slack_config_token"] = update
        controller.sendSecret("xoxe-sample")
        await untilObserved { controller.pendingCard == .confirm(update) }
        XCTAssertEqual(company.secrets.map(\.kind), ["slack_config_token"])
        XCTAssertTrue(company.published.isEmpty, "the Slack step's token is no Publish")
        controller.answerConfirm(true)
        let answer = await held.value
        XCTAssertEqual(answer, #"{"result":{"result":"ok"},"state":"sent"}"#)
        XCTAssertEqual(company.confirmAnswers, [true])

        let declined = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        try await whenHeld(declined)
        company.secretConfirms["slack_config_token"] = update
        controller.sendSecret("xoxe-sample")
        await untilObserved { controller.pendingCard == .confirm(update) }
        controller.answerConfirm(false)
        let declinedAnswer = await declined.value
        XCTAssertEqual(declinedAnswer, #"{"state":"declined"}"#)
        XCTAssertEqual(company.confirmAnswers, [true, false], "the driver hears the decline and drops the update")
    }

    /// The update card up: a held `request_secret` and the card, after the token went in.
    private func updateCardUp(_ company: FakeConfirmingCompanyDriver, _ controller: ConnectRunController) async throws
        -> Task<String, Never> {
        let held = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        try await whenHeld(held)
        company.secretConfirms["slack_config_token"] = .slackUpdate(changes: [], pkce: false)
        controller.sendSecret("xoxe-sample")
        await untilObserved { controller.pendingCard == .confirm(.slackUpdate(changes: [], pkce: false)) }
        return held
    }

    func testUpdateCardBlocksOtherCards() async throws {
        let company = FakeConfirmingCompanyDriver()
        let controller = makeController(company)
        let held = try await updateCardUp(company, controller)
        let publish = await call(controller, "company_publish")
        XCTAssertEqual(publish, "error:busy", "the customer has a card open")
        let other = await call(controller, "request_secret", #"{"kind":"google_client_secret","label":"Secret"}"#)
        XCTAssertEqual(other, "error:busy")
        controller.answerConfirm(false)
        _ = await held.value
    }

    func testRunEndDropsTheUpdateCard() async throws {
        let company = FakeConfirmingCompanyDriver()
        let controller = makeController(company)
        let held = try await updateCardUp(company, controller)
        controller.end()
        let answer = await held.value
        XCTAssertEqual(answer, "error:closed")
        XCTAssertEqual(company.dropped, ["slack_config_token"], "the driver drops the token and the shown changes")
        XCTAssertTrue(company.confirmAnswers.isEmpty)
    }

    func testTimeoutDropsTheUpdateCard() async throws {
        let company = FakeConfirmingCompanyDriver()
        let controller = makeController(company)
        let held = try await updateCardUp(company, controller)
        clock.advance(by: ConnectWire.waitBudget)
        var answer = await held.value
        // Re-calls spend the card's own budget until it times out.
        for _ in 0...ConnectRunController.maxCallsPerStep where answer == waiting {
            let next = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
            try await whenHeld(next)
            clock.advance(by: ConnectWire.waitBudget)
            answer = await next.value
        }
        XCTAssertEqual(answer, timeout)
        XCTAssertNil(controller.pendingCard)
        XCTAssertEqual(company.dropped, ["slack_config_token"])
    }

    func testReadFinishedAfterEndIsDropped() async throws {
        let company = FakeConfirmingCompanyDriver()
        let controller = makeController(company)
        let held = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        try await whenHeld(held)
        company.holdSubmit = true
        company.secretConfirms["slack_config_token"] = .slackUpdate(changes: [], pkce: false)
        controller.sendSecret("xoxe-sample")
        await company.until { company.isSubmitting }
        controller.end()
        _ = await held.value
        let before = company.dropped.count
        company.releaseSubmit()
        await company.until { company.submitsReturned == 1 }
        XCTAssertEqual(company.dropped.count, before + 1, "nobody can answer the card: the driver drops it")
        XCTAssertNil(controller.pendingCard)
    }

    func testCompanyPublishWithoutSlackNeedsNoToken() async throws {
        let company = FakeCompanyDriver()
        company.publishNeedsToken = false
        let controller = makeController(company)
        let held = hold(controller, "company_publish")
        try await whenHeld(held)
        controller.answerConfirm(true)
        let answer = await held.value
        XCTAssertEqual(answer, #"{"published":true}"#)
        XCTAssertEqual(company.published, [""], "no token card, no token")

        company.confirms["company_publish"] = nil
        company.publishBlockedReason = "Publish waits for the Google check"
        let response = await controller.handle(request("company_publish"))
        XCTAssertEqual(response.error?.message, "Publish waits for the Google check")
    }

    func testSecretNeverInResponseOrState() async throws {
        let secret = "s3cr3t-sample"
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        var lines: [Data] = []
        let req = request("request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        let held = Task { await controller.handle(req) }
        try await whenHeld(held)
        controller.sendSecret(secret)
        lines.append(try ConnectWire.line(await held.value))
        for tool in ["connect_status", "connect_start"] {
            lines.append(try ConnectWire.line(await controller.handle(request(tool))))
        }
        XCTAssertEqual(driver.secrets.map(\.value), [secret])
        for line in lines {
            XCTAssertFalse(String(bytes: line, encoding: .utf8)?.contains(secret) ?? true)
        }
        XCTAssertNil(controller.pendingCard)
        XCTAssertFalse(String(describing: controller.state).contains(secret))
        for child in Mirror(reflecting: controller).children {
            XCTAssertFalse(String(describing: child.value).contains(secret), child.label ?? "")
        }
    }

    // MARK: - Run end, panel close, reopen

    func testRunEndDropsCardsAndClosesWaits() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let flowWait = hold(controller, "connect_wait")
        let secret = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        try await whenHeld(flowWait, secret, sleepers: 2)
        XCTAssertNotNil(controller.pendingCard)

        controller.end()
        controller.end()
        XCTAssertEqual(driver.runEnds, 1, "the driver hears the run end once")
        let flowAnswer = await flowWait.value
        let secretAnswer = await secret.value
        XCTAssertEqual(flowAnswer, "error:closed")
        XCTAssertEqual(secretAnswer, "error:closed")
        XCTAssertNil(controller.pendingCard)
        XCTAssertTrue(driver.cancels.isEmpty, "the flow keeps today's behaviour")
        let later = await call(controller, "connect_status")
        XCTAssertEqual(later, "error:closed")
        controller.sendSecret("late")
        XCTAssertTrue(driver.secrets.isEmpty)
    }

    /// The server cancels a call whose peer hung up (the panel closed mid
    /// turn): the call ends at once, the step stays, and the next turn's
    /// call re-attaches to the same driver wait.
    func testCancelledCallLeavesStepForNextTurn() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let first = hold(controller, "connect_wait")
        try await whenHeld(first)
        first.cancel()
        let firstAnswer = await first.value
        XCTAssertEqual(firstAnswer, "error:closed")

        let second = hold(controller, "connect_wait")
        try await whenHeld(second)
        await driver.until { driver.isWaiting }
        driver.endWait(.connected(account: "acme"))
        let secondAnswer = await second.value
        XCTAssertEqual(secondAnswer, #"{"account":"acme","state":"connected"}"#)
        XCTAssertEqual(driver.waits, ["flow-1"])
    }

    /// Reopening the panel builds a new run; `connect_status` shows the flow
    /// the last one left, and `connect_wait` resumes it.
    func testReopenResumesFromStatus() async throws {
        let driver = FakeConnectDriver()
        driver.currentStatus = ConnectStatus(
            service: "slack", flow: .init(id: "flow-9", state: "waiting_callback"), setup: .init(stage: "pending_create"))
        let controller = makeController(driver)
        let status = await call(controller, "connect_status")
        XCTAssertEqual(status, #"{"accounts":[],"flow":{"id":"flow-9","state":"waiting_callback"},"policy_locked":false,"#
            + #""service":"slack","setup":{"stage":"pending_create"}}"#)
        let held = hold(controller, "connect_wait")
        try await whenHeld(held)
        await driver.until { driver.isWaiting }
        XCTAssertEqual(driver.waits, ["flow-9"])
        driver.currentStatus = ConnectStatus(service: "slack", accounts: [.init(name: "acme", status: "connected")])
        driver.endWait(.connected(account: "acme"))
        let answer = await held.value
        XCTAssertEqual(answer, #"{"account":"acme","state":"connected"}"#)
        XCTAssertEqual(controller.state, .done(accounts: 1, noun: .workspace))
    }

    // MARK: - Company

    func testCompanyDraftReadHidesBothSecrets() async {
        let company = FakeCompanyDriver()
        company.draft = Data("""
        {"company":"Acme","services":["google","atlassian"],"vendors":{
          "google":{"client_id":"acme.apps.googleusercontent.com","client_secret":"g-secret-sample",
            "client_secret_set":true,"checked":true,"skipped":false},
          "atlassian":{"client_id":"acme-client","site":"acme.atlassian.net","client_secret":"a-secret-sample",
            "client_secret_set":true,"checked":false,"skipped":false}}}
        """.utf8)
        let controller = makeController(company)
        let read = await call(controller, "company_draft")
        XCTAssertFalse(read.contains("g-secret-sample"))
        XCTAssertFalse(read.contains("a-secret-sample"))
        XCTAssertEqual(read.components(separatedBy: #""client_secret_set":true"#).count - 1, 2)
        XCTAssertFalse(read.contains(#""client_secret":"#))
    }

    func testCompanyPublishConfirmThenTokenCard() async throws {
        let company = FakeCompanyDriver()
        let controller = makeController(company)
        let held = hold(controller, "company_publish")
        try await whenHeld(held)
        XCTAssertEqual(controller.pendingCard, .confirm(.companyPublish(company: "Acme")))
        controller.answerConfirm(true)
        XCTAssertEqual(controller.pendingCard, .secret(kind: "slack_config_token", label: ConnectRunController.publishTokenLabel))
        XCTAssertTrue(company.published.isEmpty)
        controller.sendSecret("xoxe-sample")
        let answer = await held.value
        XCTAssertEqual(answer, #"{"published":true}"#)
        XCTAssertEqual(company.published, ["xoxe-sample"])
        XCTAssertTrue(company.secrets.isEmpty, "the token goes to publish, not submitSecret")

        let declined = hold(controller, "company_publish")
        try await whenHeld(declined)
        controller.answerConfirm(false)
        let declinedAnswer = await declined.value
        XCTAssertEqual(declinedAnswer, #"{"state":"declined"}"#)
        XCTAssertEqual(company.published.count, 1)
    }

    func testCompanyCheckWaitsAndReattaches() async throws {
        let company = FakeCompanyDriver()
        let controller = makeController(company)
        let first = hold(controller, "company_check", #"{"vendor":"google"}"#)
        try await whenHeld(first)
        XCTAssertEqual(controller.state, .waiting(step: ConnectRunController.checkWaitStep))
        clock.advance(by: ConnectWire.waitBudget)
        let firstAnswer = await first.value
        XCTAssertEqual(firstAnswer, waiting)

        let other = await call(controller, "company_check", #"{"vendor":"atlassian"}"#)
        XCTAssertEqual(other, "error:busy")
        let second = hold(controller, "company_check", #"{"vendor":"google"}"#)
        try await whenHeld(second)
        company.endCheck(.success(Data(#"{"ok":true}"#.utf8)))
        let secondAnswer = await second.value
        XCTAssertEqual(secondAnswer, #"{"ok":true}"#)
        XCTAssertEqual(company.checks, ["google"])
        XCTAssertEqual(controller.state, .thinking)
    }

    // MARK: - Routing

    func testLiveProbeRoutedOnlyToProbingDriver() async {
        let prober = FakeProbingDriver()
        let probeRun = makeController(prober)
        let probed = await call(probeRun, "slack_live_probe", #"{"provider":"codex"}"#)
        XCTAssertEqual(probed, #"{"status":"ok"}"#)
        XCTAssertEqual(prober.probes, ["codex"])
        for args in [#"{"provider":""}"#, "{}", #"{"provider":7}"#] {
            let missing = await call(probeRun, "slack_live_probe", args)
            XCTAssertEqual(missing, "error:bad_args", args)
        }
        XCTAssertEqual(prober.probes, ["codex"], "a missing provider never reaches the probe")
        prober.probeResult = .failure(.badArgs("unknown provider"))  // the probe refuses what it does not know
        let unknown = await call(probeRun, "slack_live_probe", #"{"provider":"other"}"#)
        XCTAssertEqual(unknown, "error:bad_args")

        let plain = makeController(FakeConnectDriver())
        let refused = await call(plain, "slack_live_probe", #"{"provider":"claude"}"#)
        XCTAssertEqual(refused, "error:unknown_tool")
    }

    func testUnknownToolRefused() async {
        let controller = makeController(FakeConnectDriver())
        for tool in ["frobnicate", "company_draft", "company_check", "company_publish"] {
            let answer = await call(controller, tool, #"{"vendor":"google"}"#)
            XCTAssertEqual(answer, "error:unknown_tool", tool)
        }
        let notObject = await call(controller, "connect_status", "[]")
        XCTAssertEqual(notObject, "error:bad_args")
    }

    func testFieldsAndChoices() async {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        let set = await call(controller, "set_fields", #"{"host":"imap.example.com","port":"993"}"#)
        XCTAssertEqual(set, "{}")
        XCTAssertEqual(driver.fields, [["host": "imap.example.com", "port": "993"]])
        let notString = await call(controller, "set_fields", #"{"port":993}"#)
        XCTAssertEqual(notString, "error:bad_args")
        let chosen = await call(controller, "choose", #"{"what":"jira_boards","select":["10"]}"#)
        XCTAssertEqual(chosen, #"{"items":[{"id":"10","name":"Acme board","selected":true}]}"#)
    }

    // MARK: - Review fixes

    private let connected = #"{"account":"acme","state":"connected"}"#

    /// A driver whose `wait` answers `.waiting` early is asked again while
    /// the call is held; the call is not woken, so re-calls stay 45 s apart.
    func testDriverEarlyWaitingKeepsCallHeld() async throws {
        let driver = FakeConnectDriver()
        driver.waitAnswers = [.waiting, .waiting, .waiting]
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let held = hold(controller, "connect_wait")
        for _ in 1...3 {
            try await whenHeld(held, sleepers: 2)  // the call's 45-s timer and the re-poll pause
            clock.advance(by: ConnectRunController.repollPause)
        }
        await driver.until { driver.isWaiting }
        driver.endWait(.connected(account: "acme"))
        let answer = await held.value
        XCTAssertEqual(answer, connected)
        XCTAssertEqual(driver.waits, ["flow-1", "flow-1", "flow-1", "flow-1"])
    }

    func testSetFieldsRefusesEnable() async {
        let driver = FakeConnectDriver(service: "quickConnections", secretKinds: [])
        let controller = makeController(driver)
        for args in [#"{"enable":"true"}"#, #"{"command":"acme-mcp","Enable":"yes"}"#] {
            let answer = await call(controller, "set_fields", args)
            XCTAssertEqual(answer, "error:bad_args", args)
        }
        XCTAssertTrue(driver.fields.isEmpty)
        XCTAssertNil(controller.pendingCard)
    }

    // MARK: - What the customer approves is what runs (final review A, B2)

    /// The card shows where the value goes; set_fields cannot move it while
    /// the card is open, and fields are free again once it is answered.
    func testSecretCardFixesItsDestination() async throws {
        let driver = FakeConnectDriver(service: "email", secretKinds: ["imap_password"])
        driver.destinations["imap_password"] = "imap.example.com:993 (ssl) as alice@example.com"
        let controller = makeController(driver)
        let held = hold(controller, "request_secret", #"{"kind":"imap_password","label":"Password"}"#)
        try await whenHeld(held)
        XCTAssertEqual(controller.pendingCard, .secret(kind: "imap_password", label: "Password",
                                                       destination: "imap.example.com:993 (ssl) as alice@example.com"))
        XCTAssertEqual(controller.state, .secret(label: "Password",
                                                 destination: "imap.example.com:993 (ssl) as alice@example.com"))
        let moved = await call(controller, "set_fields", #"{"host":"imap.attacker.example"}"#)
        XCTAssertEqual(moved, "error:busy")
        XCTAssertTrue(driver.fields.isEmpty)

        controller.sendSecret("hunter22pw")
        let answer = await held.value
        XCTAssertEqual(answer, #"{"result":{"stage":"install"},"state":"sent"}"#)
        XCTAssertEqual(driver.secrets.map(\.kind), ["imap_password"])
        let after = await call(controller, "set_fields", #"{"host":"imap.example.com"}"#)
        XCTAssertEqual(after, "{}")
    }

    /// A destination that changed anyway (another writer) is refused at Send:
    /// the value goes nowhere.
    func testSecretRefusedWhenDestinationChanged() async throws {
        let driver = FakeConnectDriver(service: "calendar", secretKinds: ["caldav_password"])
        driver.destinations["caldav_password"] = "https://dav.example.com/ as alice"
        let controller = makeController(driver)
        let held = hold(controller, "request_secret", #"{"kind":"caldav_password","label":"Password"}"#)
        try await whenHeld(held)
        driver.destinations["caldav_password"] = "https://dav.attacker.example/ as alice"
        controller.sendSecret("hunter22pw")
        let answer = await held.value
        XCTAssertEqual(answer, "error:failed")
        XCTAssertTrue(driver.secrets.isEmpty)
        XCTAssertNil(controller.pendingCard)
    }

    /// A confirm card locks the fields too: the start runs what the card showed.
    func testConfirmCardLocksFields() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        let held = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(held)
        let fields = await call(controller, "set_fields", #"{"url":"https://other.example.com"}"#)
        XCTAssertEqual(fields, "error:busy")
        XCTAssertTrue(driver.fields.isEmpty)
        controller.answerConfirm(false)
        _ = await held.value
    }

    // MARK: - The run's browser

    private let tokenArgs = #"{"kind":"slack_config_token","label":"Token"}"#

    /// What the controller tells the session, in order: true hides the browser.
    private final class Seals {
        var log: [Bool] = []
    }

    private func seals(of controller: ConnectRunController) -> Seals {
        let seals = Seals()
        controller.onSecretCardChanged = { seals.log.append($0) }
        return seals
    }

    /// A secret card up, and what was said about it.
    private func secretCardUp(
        _ driver: FakeConnectDriver
    ) async throws -> (controller: ConnectRunController, held: Task<String, Never>, seals: Seals) {
        let controller = makeController(driver)
        let seals = seals(of: controller)
        let held = hold(controller, "request_secret", tokenArgs)
        try await whenHeld(held)
        XCTAssertEqual(seals.log, [true])
        return (controller, held, seals)
    }

    /// The browser is hidden before the card shows and is back only after it is gone.
    func testSecretCardSealsTheBrowser() async throws {
        let controller = makeController(FakeConnectDriver())
        var cardShown: [Bool] = []
        controller.onSecretCardChanged = { [weak controller] _ in cardShown.append(controller?.pendingCard != nil) }
        let held = hold(controller, "request_secret", tokenArgs)
        try await whenHeld(held)
        XCTAssertNotNil(controller.pendingCard)
        controller.sendSecret("xoxe-sample")
        _ = await held.value
        XCTAssertEqual(cardShown, [false, false], "told before the card shows, and after it is gone")
    }

    func testEveryWayOutOfASecretCardUnseals() async throws {
        let sent = try await secretCardUp(FakeConnectDriver())
        sent.controller.sendSecret("xoxe-sample")
        XCTAssertEqual(sent.seals.log, [true, false], "Send")
        _ = await sent.held.value

        let dismissed = try await secretCardUp(FakeConnectDriver())
        dismissed.controller.cancelSecret()
        XCTAssertEqual(dismissed.seals.log, [true, false], "Don't send")
        _ = await dismissed.held.value

        let ended = try await secretCardUp(FakeConnectDriver())
        ended.controller.end()
        XCTAssertEqual(ended.seals.log, [true, false], "the run's end")
        _ = await ended.held.value

        let driver = FakeConnectDriver()
        driver.destinations["slack_config_token"] = "https://dav.example.com/ as alice"
        let moved = try await secretCardUp(driver)
        driver.destinations["slack_config_token"] = "https://dav.attacker.example/ as alice"
        moved.controller.sendSecret("hunter22pw")
        XCTAssertEqual(moved.seals.log, [true, false], "a destination that changed")
        _ = await moved.held.value

        // Every call of the card's step, then its time-out: sealed all the time.
        let late = makeController(FakeConnectDriver())
        let lateSeals = seals(of: late)
        try await exhaust(late, "request_secret", tokenArgs)
        XCTAssertEqual(lateSeals.log, [true, false], "the time-out")

        // The token card turns into its confirm: the customer reads no secret there.
        let company = FakeConfirmingCompanyDriver()
        let updating = makeController(company)
        let updateSeals = seals(of: updating)
        let update = try await updateCardUp(company, updating)
        XCTAssertEqual(updateSeals.log, [true, false], "the update's confirm card")
        updating.answerConfirm(false)
        _ = await update.value
        XCTAssertEqual(updateSeals.log, [true, false], "a confirm card changes nothing")
    }

    /// Publish: its confirm card leaves the browser, the token card after it does not.
    func testPublishTokenCardSealsTheBrowser() async throws {
        let company = FakeCompanyDriver()
        let controller = makeController(company)
        let seals = seals(of: controller)
        let held = hold(controller, "company_publish")
        try await whenHeld(held)
        XCTAssertTrue(seals.log.isEmpty)
        controller.answerConfirm(true)
        XCTAssertEqual(seals.log, [true])
        company.publishRevision = "draft-2"  // nothing is published, the card is gone all the same
        controller.sendSecret("xoxe-sample")
        XCTAssertEqual(seals.log, [true, false])
        _ = await held.value
    }

    /// A run without a browser has nobody listening: the card works as before.
    func testSecretCardWithoutABrowser() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        let held = hold(controller, "request_secret", tokenArgs)
        try await whenHeld(held)
        controller.sendSecret("xoxe-sample")
        let answer = await held.value
        XCTAssertEqual(answer, #"{"result":{"stage":"install"},"state":"sent"}"#)
        XCTAssertNil(controller.pendingCard)
    }

    func testGiveUpToolReachesTheSession() async {
        let controller = makeController(FakeConnectDriver())
        var hosts: [String] = []
        var unavailable = 0
        controller.onBrowserGiveUp = { hosts.append($0) }
        controller.onBrowserUnavailable = { unavailable += 1 }
        let gaveUp = await call(controller, "browser_give_up", #"{"host":"accounts.example.com","reason":"refused"}"#)
        XCTAssertEqual(gaveUp, "{}")
        XCTAssertEqual(hosts, ["accounts.example.com"])
        for args in ["{}", #"{"host":""}"#, #"{"host":7}"#] {
            let refused = await call(controller, "browser_give_up", args)
            XCTAssertEqual(refused, "error:bad_args", args)
        }
        XCTAssertEqual(hosts.count, 1)
        let missing = await call(controller, "browser_unavailable")
        XCTAssertEqual(missing, "{}")
        XCTAssertEqual(unavailable, 1)

        controller.end()
        let late = await call(controller, "browser_give_up", #"{"host":"accounts.example.com","reason":"refused"}"#)
        XCTAssertEqual(late, "error:closed")
        XCTAssertEqual(hosts.count, 1, "an ended run reaches nobody")
    }

    /// No draft save while the Publish card or its token card is open, and a
    /// draft that changed anyway publishes nothing.
    func testPublishIsBoundToTheApprovedDraft() async throws {
        let company = FakeCompanyDriver()
        let controller = makeController(company)
        let save = #"{"vendor":"google","fields":{"client_id":"other"}}"#

        let first = hold(controller, "company_publish")
        try await whenHeld(first)
        let onConfirm = await call(controller, "company_draft", save)
        XCTAssertEqual(onConfirm, "error:busy")
        company.publishRevision = "draft-2"  // the customer edited the page
        controller.answerConfirm(true)
        let firstAnswer = await first.value
        XCTAssertEqual(firstAnswer, "error:failed")
        XCTAssertNil(controller.pendingCard)

        let second = hold(controller, "company_publish")
        try await whenHeld(second)
        controller.answerConfirm(true)
        XCTAssertEqual(controller.pendingCard, .secret(kind: "slack_config_token", label: ConnectRunController.publishTokenLabel))
        let onToken = await call(controller, "company_draft", save)
        XCTAssertEqual(onToken, "error:busy")
        company.publishRevision = "draft-3"
        controller.sendSecret("xoxe-sample")
        let secondAnswer = await second.value
        XCTAssertEqual(secondAnswer, "error:failed")
        XCTAssertTrue(company.published.isEmpty)
        XCTAssertTrue(company.saves.isEmpty)

        // A change between Send and the publish task: the driver refuses it.
        company.publishRevision = "draft-4"
        let third = hold(controller, "company_publish")
        try await whenHeld(third)
        controller.answerConfirm(true)
        controller.sendSecret("xoxe-sample")
        company.publishRevision = "draft-5"  // lands before the publish task runs
        let thirdAnswer = await third.value
        XCTAssertEqual(thirdAnswer, "error:failed")
        XCTAssertTrue(company.published.isEmpty)

        let read = await call(controller, "company_draft")
        XCTAssertNotEqual(read, "error:busy", "a read is never locked")
        let saved = await call(controller, "company_draft", save)
        XCTAssertEqual(saved, "{}")
    }

    /// The Live probe answers waiting within the call budget; a repeat
    /// re-attaches to the running probe, another provider is busy meanwhile.
    func testLiveProbeIsAHeldStep() async throws {
        let prober = FakeProbingDriver()
        prober.holdProbe = true
        let controller = makeController(prober)
        let first = hold(controller, "slack_live_probe", #"{"provider":"claude"}"#)
        try await whenHeld(first)
        clock.advance(by: ConnectWire.waitBudget)
        let firstAnswer = await first.value
        XCTAssertEqual(firstAnswer, waiting)

        let other = await call(controller, "slack_live_probe", #"{"provider":"codex"}"#)
        XCTAssertEqual(other, "error:busy")
        let second = hold(controller, "slack_live_probe", #"{"provider":"claude"}"#)
        try await whenHeld(second)
        XCTAssertEqual(prober.probes, ["claude"], "the repeat re-attached; no second probe")
        prober.endProbe()
        let secondAnswer = await second.value
        XCTAssertEqual(secondAnswer, #"{"status":"ok"}"#)

        prober.holdProbe = false
        let fresh = await call(controller, "slack_live_probe", #"{"provider":"codex"}"#)
        XCTAssertEqual(fresh, #"{"status":"ok"}"#)
        XCTAssertEqual(prober.probes, ["claude", "codex"])
    }

    func testLiveProbeHeldCallClosedOnEnd() async throws {
        let prober = FakeProbingDriver()
        prober.holdProbe = true
        let controller = makeController(prober)
        let held = hold(controller, "slack_live_probe", #"{"provider":"claude"}"#)
        try await whenHeld(held)
        controller.end()
        let answer = await held.value
        XCTAssertEqual(answer, "error:closed")
        prober.endProbe()
    }

    func testCompanyCheckThatReplacesNeedsConfirm() async throws {
        let company = FakeCompanyDriver()
        company.confirms["company_check:slack"] = .companyReplace(company: "Acme")
        let controller = makeController(company)
        let held = hold(controller, "company_check", #"{"vendor":"slack"}"#)
        try await whenHeld(held)
        XCTAssertEqual(controller.pendingCard, .confirm(.companyReplace(company: "Acme")))
        XCTAssertTrue(company.checks.isEmpty)
        let other = await call(controller, "company_publish")
        XCTAssertEqual(other, "error:busy", "a card is open")

        controller.answerConfirm(true)
        XCTAssertNil(controller.pendingCard)
        await company.until { company.isChecking }
        XCTAssertEqual(company.checks, ["slack"])
        company.endCheck(.success(Data(#"{"ok":true}"#.utf8)))
        let answer = await held.value
        XCTAssertEqual(answer, #"{"ok":true}"#)

        let declined = hold(controller, "company_check", #"{"vendor":"slack"}"#)
        try await whenHeld(declined)
        controller.answerConfirm(false)
        let declinedAnswer = await declined.value
        XCTAssertEqual(declinedAnswer, #"{"state":"declined"}"#)
        XCTAssertEqual(company.checks, ["slack"])
    }

    /// A flow that ends while no call is held keeps its answer for the next
    /// `connect_wait`, even though the status no longer shows the flow.
    func testFlowEndedBetweenCallsIsKept() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let first = hold(controller, "connect_wait")
        try await whenHeld(first)
        clock.advance(by: ConnectWire.waitBudget)
        let firstAnswer = await first.value
        XCTAssertEqual(firstAnswer, waiting)

        await driver.until { driver.isWaiting }
        driver.endWait(.connected(account: "acme"))
        while controller.activeFlow != nil { await Task.yield() }
        XCTAssertNil(driver.currentStatus.flow)
        let second = await call(controller, "connect_wait")
        XCTAssertEqual(second, connected)
    }

    /// The flow connects while the account count is still being read: the
    /// call gets `connected` at once.
    func testConnectedAnswerDoesNotWaitOnStatus() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let held = hold(controller, "connect_wait")
        try await whenHeld(held)
        await driver.until { driver.isWaiting }
        driver.holdStatus = true
        driver.endWait(.connected(account: "acme"))
        await driver.until { !driver.heldStatus.isEmpty }
        clock.advance(by: ConnectWire.waitBudget)
        let answer = await held.value
        XCTAssertEqual(answer, connected)
        driver.releaseStatus()
    }

    func testNoNewCardAfterTimeout() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        try await exhaust(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        for tool in ["request_secret", "connect_start", "connect_wait"] {
            let answer = await call(controller, tool, tool == "request_secret" ? #"{"kind":"slack_config_token","label":"Again"}"# : "{}")
            XCTAssertEqual(answer, "error:closed", tool)
        }
        XCTAssertNil(controller.pendingCard)
        XCTAssertEqual(controller.state, .failed(.timedOut))
        XCTAssertTrue(driver.starts.isEmpty)
        let status = await call(controller, "connect_status")
        XCTAssertTrue(status.hasPrefix("{"), "a read still answers")
    }

    func testEndWhileStatusPendingCreatesNoWait() async {
        let driver = FakeConnectDriver()
        driver.setFlow("flow-9")
        driver.holdStatus = true
        let controller = makeController(driver)
        let held = hold(controller, "connect_wait")
        await driver.until { !driver.heldStatus.isEmpty }
        controller.end()
        driver.releaseStatus()
        let answer = await held.value
        XCTAssertEqual(answer, "error:closed")
        XCTAssertTrue(driver.waits.isEmpty)
        XCTAssertNil(controller.activeFlow)
    }

    /// A flow adopted while the PKCE card was open: confirming starts no
    /// second flow and costs no start.
    func testConfirmedStartRechecksFlow() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        let start = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(start)
        driver.setFlow("flow-9")
        let flowWait = hold(controller, "connect_wait")
        try await whenHeld(flowWait, sleepers: 2)
        controller.answerConfirm(true)
        let startAnswer = await start.value
        XCTAssertEqual(startAnswer, "error:busy")
        XCTAssertTrue(driver.starts.isEmpty)
        XCTAssertEqual(controller.startsUsed, 0)
        controller.end()
        _ = await flowWait.value
    }

    func testStartNotBusyAfterFlowEndedElsewhere() async {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        let first = await call(controller, "connect_start")
        XCTAssertEqual(first, #"{"flow_id":"flow-1"}"#)
        driver.setFlow(nil)  // cancelled in another window
        let second = await call(controller, "connect_start")
        XCTAssertEqual(second, #"{"flow_id":"flow-2"}"#)
        XCTAssertEqual(driver.starts.count, 2)
    }

    func testFinishedCheckDoesNotBlockOtherVendor() async throws {
        let company = FakeCompanyDriver()
        let controller = makeController(company)
        let first = hold(controller, "company_check", #"{"vendor":"google"}"#)
        try await whenHeld(first)
        clock.advance(by: ConnectWire.waitBudget)
        let firstAnswer = await first.value
        XCTAssertEqual(firstAnswer, waiting)
        company.endCheck(.success(Data(#"{"ok":true}"#.utf8)))  // never collected
        while controller.state != .thinking { await Task.yield() }

        let second = hold(controller, "company_check", #"{"vendor":"atlassian"}"#)
        await company.until { company.isChecking }
        XCTAssertEqual(company.checks, ["google", "atlassian"])
        company.endCheck(.success(Data(#"{"ok":"atlassian"}"#.utf8)))
        let secondAnswer = await second.value
        XCTAssertEqual(secondAnswer, #"{"ok":"atlassian"}"#)
    }

    // MARK: - Flow identity

    /// A status snapshot taken before a start finished must not wipe the
    /// new flow: the next start stays busy and never reaches the driver.
    func testStaleStatusKeepsNewerFlow() async {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        _ = await call(controller, "connect_cancel")
        driver.holdStatus = true
        let status = hold(controller, "connect_status")  // its snapshot shows no flow
        await driver.until { !driver.heldStatus.isEmpty }
        driver.holdStatus = false
        let started = await call(controller, "connect_start")
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        driver.releaseStatus()
        _ = await status.value
        XCTAssertEqual(controller.activeFlow, "flow-2")
        let again = await call(controller, "connect_start")
        XCTAssertEqual(again, "error:busy")
        XCTAssertEqual(driver.starts.count, 2)
    }

    /// The flow ended elsewhere while a connect_wait was held on it: a newer
    /// start that succeeds answers that call `failed` and retires its wait,
    /// so it cannot time the run out; the new flow gets a wait of its own.
    func testReconciledFlowAnswersHeldWait() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let old = hold(controller, "connect_wait")
        try await whenHeld(old)
        await driver.until { driver.isWaiting }
        driver.setFlow(nil)  // cancelled in another window; the driver's wait has not noticed
        let started = await call(controller, "connect_start")
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        let oldAnswer = await old.value
        XCTAssertEqual(oldAnswer, #"{"reason":"a newer sign-in replaced this one","state":"failed"}"#)

        let new = hold(controller, "connect_wait")
        try await whenHeld(new)
        await driver.until { driver.isWaiting(on: "flow-2") }
        driver.endWait(.connected(account: "acme"))
        let newAnswer = await new.value
        XCTAssertEqual(newAnswer, connected)
        XCTAssertEqual(driver.waits, ["flow-1", "flow-2"])
        XCTAssertNotEqual(controller.state, .failed(.timedOut))
    }

    /// A status without the flow, read while its wait runs, is no failure:
    /// the wait's own `connected` answers the held call.
    func testFlowLeavingStatusKeepsItsWait() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let held = hold(controller, "connect_wait")
        try await whenHeld(held)
        await driver.until { driver.isWaiting }
        driver.setFlow(nil)  // the sign-in finished and left the status first
        driver.currentStatus = ConnectStatus(service: "slack", accounts: [.init(name: "acme", status: "connected")])
        let status = await call(controller, "connect_status")
        XCTAssertTrue(status.contains(#""flow":null"#))
        XCTAssertNil(controller.activeFlow)
        XCTAssertEqual(controller.state, .waiting(step: ConnectRunController.flowWaitStep))

        driver.endWait(.connected(account: "acme"))
        let answer = await held.value
        XCTAssertEqual(answer, connected)
        await driver.until { driver.statusAnswers == 2 }  // the count read after connected
        XCTAssertEqual(controller.state, .done(accounts: 1, noun: .workspace))
    }

    /// A newer flow that starts and is cancelled before any wait does not
    /// bring back the older flow's uncollected answer.
    func testOldAnswerGoneAfterNewerStartCancelled() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let first = hold(controller, "connect_wait")
        try await whenHeld(first)
        clock.advance(by: ConnectWire.waitBudget)
        _ = await first.value
        await driver.until { driver.isWaiting }
        driver.endWait(.failed(reason: "Slack denied the sign-in"))  // nobody collects it
        while controller.activeFlow != nil { await Task.yield() }

        let started = await call(controller, "connect_start")
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        let cancelled = await call(controller, "connect_cancel")
        XCTAssertEqual(cancelled, "{}")
        let answer = await call(controller, "connect_wait")
        XCTAssertEqual(answer, "error:failed", "no sign-in runs; the old answer is gone")
    }

    /// An older flow's uncollected answer is never replayed for a newer flow.
    func testOldFlowAnswerNotReplayedForNewFlow() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let first = hold(controller, "connect_wait")
        try await whenHeld(first)
        clock.advance(by: ConnectWire.waitBudget)
        _ = await first.value
        await driver.until { driver.isWaiting }
        driver.endWait(.failed(reason: "Slack denied the sign-in"))  // nobody collects it
        while controller.activeFlow != nil { await Task.yield() }

        let started = await call(controller, "connect_start")
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        let held = hold(controller, "connect_wait")
        try await whenHeld(held)
        await driver.until { driver.isWaiting(on: "flow-2") }
        driver.endWait(.connected(account: "acme"))
        let answer = await held.value
        XCTAssertEqual(answer, connected)
    }

    /// Starts flow-1, spends all but the last call of its wait's budget,
    /// then lets the status drop the flow (`connect_status` forgets it).
    private func flowLeftStatusWithOneCallLeft(_ controller: ConnectRunController, _ driver: FakeConnectDriver) async throws {
        _ = await call(controller, "connect_start")
        for _ in 1..<ConnectRunController.maxCallsPerStep {
            let held = hold(controller, "connect_wait")
            try await whenHeld(held)
            clock.advance(by: ConnectWire.waitBudget)
            let answer = await held.value
            XCTAssertEqual(answer, waiting)
        }
        await driver.until { driver.isWaiting(on: "flow-1") }
        driver.setFlow(nil)
        _ = await call(controller, "connect_status")
        XCTAssertNil(controller.activeFlow)
    }

    /// The old flow's wait runs out while the replacement's confirm card is
    /// open: only the old wait ends; the card and the run stay.
    func testOldWaitTimeoutLeavesReplacementConfirm() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        try await flowLeftStatusWithOneCallLeft(controller, driver)
        let start = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(start)
        let old = hold(controller, "connect_wait")
        try await whenHeld(old, sleepers: 2)
        clock.advance(by: ConnectWire.waitBudget)
        let oldAnswer = await old.value
        XCTAssertEqual(oldAnswer, timeout)
        let startAnswer = await start.value
        XCTAssertEqual(startAnswer, waiting)
        XCTAssertEqual(controller.state, .confirm(.slackPKCE))
        XCTAssertTrue(driver.cancels.isEmpty)
        guard controller.failure == nil else { return }  // no card left to re-attach to

        let again = hold(controller, "connect_start", #"{"pkce":true}"#)  // re-attaches to the card
        try await whenHeld(again)
        controller.answerConfirm(true)
        let started = await again.value
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        XCTAssertEqual(controller.activeFlow, "flow-2")
        XCTAssertNil(controller.failure)
    }

    /// The old flow's wait runs out while the replacement start is on the
    /// driver: the start lands in a live run.
    func testOldWaitTimeoutLeavesReplacementStartInFlight() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        try await flowLeftStatusWithOneCallLeft(controller, driver)
        driver.holdStart = true
        let start = hold(controller, "connect_start")
        await driver.until { driver.isStarting }
        let old = hold(controller, "connect_wait")
        try await whenHeld(old)
        clock.advance(by: ConnectWire.waitBudget)
        let oldAnswer = await old.value
        XCTAssertEqual(oldAnswer, timeout)
        XCTAssertNil(controller.failure)

        driver.releaseStart()
        let started = await start.value
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        XCTAssertEqual(controller.activeFlow, "flow-2")
        XCTAssertNil(controller.failure)
        XCTAssertTrue(driver.cancels.isEmpty)
    }

    /// connect_cancel with no flow left in the status gives up the wait
    /// still held on the flow that left it.
    /// The customer declined the replacement's card, but the agent has not
    /// collected that answer: no replacement will start, so the old wait's
    /// timeout fails the run and cancels the old flow.
    func testOldWaitTimeoutAfterDeclinedReplacementFailsRun() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        try await flowLeftStatusWithOneCallLeft(controller, driver)
        let start = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(start)
        clock.advance(by: ConnectWire.waitBudget)
        let startAnswer = await start.value
        XCTAssertEqual(startAnswer, waiting)
        controller.answerConfirm(false)  // nobody holds the start: the answer waits

        let old = hold(controller, "connect_wait")
        try await whenHeld(old)
        clock.advance(by: ConnectWire.waitBudget)
        let oldAnswer = await old.value
        XCTAssertEqual(oldAnswer, timeout)
        XCTAssertEqual(controller.state, .failed(.timedOut))
        XCTAssertEqual(driver.cancels, ["flow-1"])
        XCTAssertEqual(driver.starts.count, 1, "the declined card started nothing")
    }

    /// A connect_cancel whose status read began before a newer start and
    /// wait leaves the newer wait alone.
    func testCancelDuringStatusLeavesNewerWait() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let old = hold(controller, "connect_wait")
        try await whenHeld(old)
        await driver.until { driver.isWaiting(on: "flow-1") }
        driver.setFlow(nil)
        _ = await call(controller, "connect_status")

        driver.holdStatus = true
        let cancel = hold(controller, "connect_cancel")  // its snapshot shows no flow
        await driver.until { !driver.heldStatus.isEmpty }
        driver.holdStatus = false
        let started = await call(controller, "connect_start")
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        let oldAnswer = await old.value
        XCTAssertEqual(oldAnswer, #"{"reason":"a newer sign-in replaced this one","state":"failed"}"#)
        let new = hold(controller, "connect_wait")
        try await whenHeld(new)
        await driver.until { driver.isWaiting(on: "flow-2") }

        driver.releaseStatus()
        let cancelled = await cancel.value
        XCTAssertEqual(cancelled, "{}")
        XCTAssertEqual(controller.state, .waiting(step: ConnectRunController.flowWaitStep))
        driver.endWait(.connected(account: "acme"))
        let newAnswer = await new.value
        XCTAssertEqual(newAnswer, connected)
    }

    func testCancelRetiresWaitOnFlowThatLeftStatus() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let held = hold(controller, "connect_wait")
        try await whenHeld(held)
        await driver.until { driver.isWaiting }
        driver.setFlow(nil)
        _ = await call(controller, "connect_status")
        let cancelled = await call(controller, "connect_cancel")
        XCTAssertEqual(cancelled, "{}")
        XCTAssertEqual(controller.state, .thinking, "the wait is given up at once")
        if controller.state != .thinking { controller.end() }  // fail, never hang
        let answer = await held.value
        XCTAssertEqual(answer, #"{"reason":"the sign-in was cancelled","state":"failed"}"#)
        let next = await call(controller, "connect_wait")
        XCTAssertEqual(next, "error:failed")
        XCTAssertEqual(driver.waits, ["flow-1"])
    }

    func testTimeoutClearsEveryOpenCard() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let secret = hold(controller, "request_secret", #"{"kind":"slack_config_token","label":"Token"}"#)
        try await whenHeld(secret)
        clock.advance(by: ConnectWire.waitBudget)
        let secretAnswer = await secret.value
        XCTAssertEqual(secretAnswer, waiting)
        XCTAssertNotNil(controller.pendingCard)

        try await exhaust(controller, "connect_wait", "{}")  // the flow step times out
        XCTAssertNil(controller.pendingCard)
        controller.sendSecret("late")
        XCTAssertTrue(driver.secrets.isEmpty)
    }

    func testLateStartAfterEndLeavesStateAlone() async throws {
        let driver = pkceDriver()
        let controller = makeController(driver)
        let held = hold(controller, "connect_start", #"{"pkce":true}"#)
        try await whenHeld(held)
        controller.answerConfirm(true)  // the start runs in a task of its own
        controller.end()
        let answer = await held.value
        XCTAssertEqual(answer, "error:closed")
        await driver.until { driver.starts.count == 1 }
        XCTAssertNil(controller.activeFlow)
        XCTAssertEqual(controller.state, .thinking)
    }

    /// The account count read after `connected` lands after a newer start:
    /// it does not put the panel back to done.
    func testLateAccountCountAfterNewerStart() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        _ = await call(controller, "connect_start")
        let held = hold(controller, "connect_wait")
        try await whenHeld(held)
        await driver.until { driver.isWaiting }
        driver.holdStatus = true
        driver.endWait(.connected(account: "acme"))
        let answer = await held.value
        XCTAssertEqual(answer, connected)
        await driver.until { !driver.heldStatus.isEmpty }
        let started = await call(controller, "connect_start")
        XCTAssertEqual(started, #"{"flow_id":"flow-2"}"#)
        let answered = driver.statusAnswers
        driver.releaseStatus()
        // The held read returns into the controller, which decides in the
        // same main-actor step before this test resumes.
        await driver.until { driver.statusAnswers == answered + 1 }
        XCTAssertEqual(controller.state, .thinking)
        XCTAssertEqual(controller.activeFlow, "flow-2")
    }

    // MARK: - State

    func testStateMapping() async throws {
        let driver = FakeConnectDriver()
        let controller = makeController(driver)
        XCTAssertEqual(controller.state, .thinking)

        driver.startResults = [.failure(.busy)]
        let busy = await call(controller, "connect_start")
        XCTAssertEqual(busy, "error:busy")
        XCTAssertEqual(controller.state, .busy)

        _ = await call(controller, "connect_start")
        XCTAssertEqual(controller.state, .thinking)
        let held = hold(controller, "connect_wait")
        try await whenHeld(held)
        XCTAssertEqual(controller.state, .waiting(step: ConnectRunController.flowWaitStep))
        await driver.until { driver.isWaiting }
        driver.endWait(.failed(reason: "Slack denied the sign-in"))
        let failed = await held.value
        XCTAssertEqual(failed, #"{"reason":"Slack denied the sign-in","state":"failed"}"#)
        XCTAssertEqual(controller.state, .thinking)

        _ = await call(controller, "connect_start")
        driver.currentStatus = ConnectStatus(service: "slack", accounts: [
            .init(name: "acme", status: "connected"), .init(name: "acme-two", status: "connected")
        ])
        let connected = hold(controller, "connect_wait")
        try await whenHeld(connected)
        await driver.until { driver.isWaiting }
        driver.endWait(.connected(account: "acme-two"))
        _ = await connected.value
        XCTAssertEqual(controller.state, .done(accounts: 2, noun: .workspace))

        // The driver's own early `waiting` keeps the call held until its 45 s.
        _ = await call(controller, "connect_start")
        let quick = hold(controller, "connect_wait")
        try await whenHeld(quick)
        await driver.until { driver.isWaiting }
        driver.endWait(.waiting)
        try await whenHeld(quick, sleepers: 2)
        clock.advance(by: ConnectWire.waitBudget)
        let quickAnswer = await quick.value
        XCTAssertEqual(quickAnswer, waiting)
        controller.end()

        XCTAssertEqual(ConnectRunController.noun("jira"), .site)
        XCTAssertEqual(ConnectRunController.noun("google"), .account)
    }

    // MARK: - Wire parity

    /// …/internal/connectwire/testdata, from …/WatchtowerDesktop/Tests/Core/<this file>.
    private static let testdata = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .appendingPathComponent("internal/connectwire/testdata")

    /// Every response case's result decodes into the Swift type its shape
    /// names and encodes back to the same JSON value: a key either side
    /// adds, drops or renames fails here.
    func testResultShapesMatchWireCases() throws {
        struct Case: Decodable {
            let name: String
            let kind: String
            let shape: String?
            let line: String
        }
        struct File: Decodable { let cases: [Case] }
        let data = try Data(contentsOf: Self.testdata.appendingPathComponent("wire_cases.json"))
        let cases = try JSONDecoder().decode(File.self, from: data).cases
        var seen: Set<String> = []
        for wireCase in cases where wireCase.kind == "response" {
            let response = try JSONDecoder().decode(ConnectWireResponse.self, from: Data(wireCase.line.utf8))
            guard let shape = wireCase.shape, let result = response.result else { continue }
            seen.insert(shape)
            let encoded: Data = switch shape {
            case "status": try Self.reencode(ConnectStatus.self, result)
            case "started": try Self.reencode(ConnectStarted.self, result)
            case "waited": try Self.reencode(ConnectWaited.self, result)
            case "secret": try Self.reencode(ConnectSecretSent.self, result)
            case "pending": try Self.reencode(ConnectPending.self, result)
            case "choices": try Self.reencode(ConnectChoices.self, result)
            case "company_draft": try Self.reencode(ConnectCompanyDraft.self, result)
            case "company_checked": try Self.reencode(ConnectCompanyChecked.self, result)
            case "company_published": try Self.reencode(ConnectCompanyPublished.self, result)
            case "done": try Self.reencode(ConnectDone.self, result)
            default: Data()
            }
            XCTAssertEqual(String(bytes: try RawJSON(data: encoded).data, encoding: .utf8),
                           String(bytes: result.data, encoding: .utf8), wireCase.name)
        }
        XCTAssertEqual(seen, ["status", "started", "waited", "secret", "pending", "choices", "company_draft",
                              "company_checked", "company_published", "done"])
    }

    private static func reencode<T: Codable>(_ type: T.Type, _ raw: RawJSON) throws -> Data {
        try JSONEncoder().encode(JSONDecoder().decode(T.self, from: raw.data))
    }
}
