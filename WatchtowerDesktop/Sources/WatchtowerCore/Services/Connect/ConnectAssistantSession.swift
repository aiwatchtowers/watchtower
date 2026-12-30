import Foundation
import Observation

/// One service's connect assistant (agent connect spec §5.2, §7, §8): the
/// panel's state, and the runs it starts. A run is one per-run socket
/// (`ConnectRunServer`), one `ConnectRunController` and one in-memory
/// embedded chat whose turns run `ai query --tools connect` on the chosen
/// harness. Every run starts from `connect_status`, so Retry, a harness
/// switch and reopening the panel all resume from the driver's state; the
/// chat itself is not kept (`.memory`, no owner instructions).
///
/// Ends of a run (`close`, `cancel`, `retry`, `switchHarness`): the
/// controller's `end()` answers held calls `closed`, the socket stops, the
/// chat's turn stops (its process is ended), the run's browser closes and a
/// grant still running is cancelled. A flow on the driver keeps today's
/// behaviour (§8). Callbacks of an ended run are dropped: each carries its
/// run number.
///
/// A run on a browser harness opens Watchtower's own browser (own browser
/// spec): Start consents to the sites `startInfo` names, the run registers a
/// new number and token with the host, and `browser connect-grant` installs
/// the grant before the first turn. A browser that cannot open, stops, is
/// refused by a site or is closed by the owner leaves the run in words to
/// its end, with one line in `notice`; only the next run tries again.
@MainActor
@Observable
package final class ConnectAssistantSession {
    package enum BrowserUse: Equatable, Sendable {
        case none
        /// The assistant drives it.
        case live(run: Int64)
        /// A site refused its sign-in: open for the owner, the assistant gave
        /// it back. `site` is nil when the agent named no site of the grant.
        case refused(run: Int64, site: String?)
    }

    package enum StartInfo: Equatable, Sendable {
        /// The harness drives no browser.
        case notNeeded
        case loading
        case ready(hosts: [String], chrome: Bool)
        case failed
    }

    /// The customer's first turn: they pressed Start.
    package static let startPrompt = "Start"

    package let service: String
    /// The connector's display name ("Slack").
    package let displayName: String
    /// The offered harnesses (`ConnectHarnessCatalog.offered(...).harnesses`), for the header's picker.
    package let harnesses: [ConnectHarness]
    package private(set) var harness: ConnectHarness
    /// This run's browser, as the panel shows it.
    package private(set) var browser = BrowserUse.none
    /// One line about the run's browser or the Chrome logins; nil says nothing.
    package private(set) var notice: String?
    /// The sites the Start line names.
    package private(set) var startInfo: StartInfo
    /// The current run's chat; the last run's after Cancel, nil after Close.
    package private(set) var engine: EmbeddedChatEngine?
    /// The current run's rules; the panel's cards answer through it.
    package private(set) var controller: ConnectRunController?

    private enum Phase { case idle, starting, running }

    private var phase = Phase.idle
    /// The customer chose Guide me in words.
    private var wordsChosen = false
    /// This run has no browser any more (or never got one): words to its end.
    private var fellBack = false
    private var runFailure: ConnectAssistantFailure?
    @ObservationIgnored private var server: ConnectRunServer?
    @ObservationIgnored private var run = 0
    @ObservationIgnored private var startTask: Task<Void, Never>?
    /// The question for the Start line's sites, under way.
    @ObservationIgnored private var hostsTask: Task<Void, Never>?
    /// Start was pressed after a failed answer: a second failure starts in words.
    @ObservationIgnored private var startPressed = false
    /// The number of this run's browser while the host holds it, from its
    /// registration to its end (after a give-up too).
    @ObservationIgnored private var browserRun: Int64?
    /// The browser a secret card sealed, until the card is gone.
    @ObservationIgnored private var sealedRun: Int64?
    @ObservationIgnored private var statusJSON = "{}"

    @ObservationIgnored private let driver: any ConnectServiceDriving
    @ObservationIgnored private let aiService: any AIServiceProtocol
    @ObservationIgnored private let browsers: any ConnectBrowserRuns
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    @ObservationIgnored private let gate: EmbeddedStreamGate

    package init(
        service: String,
        displayName: String,
        harnesses: [ConnectHarness],
        initial: ConnectHarness,
        driver: any ConnectServiceDriving,
        aiService: any AIServiceProtocol,
        browsers: any ConnectBrowserRuns,
        gate: EmbeddedStreamGate,
        clock: some Clock<Duration> = ContinuousClock()
    ) {
        self.service = service
        self.displayName = displayName
        self.harnesses = harnesses
        harness = initial
        self.driver = driver
        self.aiService = aiService
        self.browsers = browsers
        self.gate = gate
        sleep = { try await clock.sleep(for: $0) }
        startInfo = initial.capability == .browser ? .loading : .notNeeded
    }

    // MARK: - What the panel shows

    /// Browser only when the customer did not ask for words, the harness can
    /// drive a browser and this run did not lose its own.
    package var mode: ConnectAssistantMode {
        !wordsChosen && !fellBack && harness.capability == .browser ? .browser : .words
    }

    /// Start does something: the sites it consents to are known, or it needs none.
    package var canStart: Bool {
        phase == .idle && (mode != .browser || startInfo != .loading)
    }

    package var state: ConnectAssistantState {
        if phase == .idle { return .empty }
        if let runFailure { return .failed(runFailure) }
        if let controllerState = controller?.state, controllerState != .thinking { return controllerState }
        if phase == .starting || engine?.isBusy == true || engine?.isFinishing == true { return .thinking }
        return .listening
    }

    package var presentation: ConnectAssistantPresentation {
        var secretKind: String?
        if case let .secret(kind, _, _) = controller?.pendingCard { secretKind = kind }
        return ConnectAssistantPresentation(service: displayName, harness: harness, mode: mode,
                                            state: state, secretKind: secretKind)
    }

    // MARK: - Panel actions

    /// The panel is on screen: asks for what its Start line names, each time.
    /// The Mac may have changed since the last panel (a Chrome profile made
    /// meanwhile), and Start consents only to the line as it is now.
    package func opened() {
        guard phase == .idle, harness.capability == .browser else { return }
        askHosts()
    }

    /// The customer pressed Start: consent to the sites the line names. While
    /// they are not known it starts nothing; when they could not be read it
    /// asks once more, and a second failure starts in words.
    package func start() {
        guard phase == .idle else { return }
        guard mode == .browser else { return begin() }
        switch startInfo {
        case .ready, .notNeeded:
            begin()
        case .loading:
            askHosts()  // nothing asked yet (Retry after Close); else it goes on
        case .failed:
            askHosts()
            startPressed = true
        }
    }

    /// One call from the run's socket. Refused until the run's first turn
    /// starts: nothing of the run calls while its browser opens, so a call
    /// then is out of place, and it never reaches the controller.
    package func handle(_ request: ConnectWireRequest) async -> ConnectWireResponse {
        await handle(request, on: controller)
    }

    /// The run socket's handler: every call goes to `controller`, the run's
    /// own, never to a later run's (after Retry an ended controller answers
    /// `closed`). Weak: the handler must not keep the run alive (Task 8).
    package func handler(
        for controller: ConnectRunController
    ) -> @MainActor (ConnectWireRequest) async -> ConnectWireResponse {
        { [weak self, weak controller] request in
            guard let self else {
                return ConnectWireResponse(id: request.id, error: .closed, message: Self.runEndedMessage)
            }
            return await handle(request, on: controller)
        }
    }

    private func handle(_ request: ConnectWireRequest, on controller: ConnectRunController?) async -> ConnectWireResponse {
        let beforeFirstTurn = phase == .starting
        guard !beforeFirstTurn, let controller else {
            return ConnectWireResponse(id: request.id, error: .closed,
                                       message: beforeFirstTurn ? Self.openingMessage : Self.runEndedMessage)
        }
        return await controller.handle(request)
    }

    /// Guide me in words: a run that never drives the browser.
    package func guideInWords() {
        guard phase == .idle else { return }
        wordsChosen = true
        begin()
    }

    /// Another harness from the picker: the run ends and the panel waits for
    /// Start again. Nothing switches by itself (spec §8: tool turns are not
    /// replay-safe).
    package func switchHarness(_ next: ConnectHarness) {
        guard next != harness, harnesses.contains(next) else { return }
        endRun()
        dropHosts()
        harness = next
        wordsChosen = false
        phase = .idle
        if next.capability == .browser { askHosts() } else { startInfo = .notNeeded }
    }

    /// A fresh run after a failure: new socket, new controller (a timed-out
    /// one refuses every wait), and the state read again. When the sites were
    /// never read it asks for them first, and an answer starts nothing: the
    /// owner has not seen that line yet, so he presses Start for it.
    package func retry() {
        endRun()
        phase = .idle
        start()
    }

    /// Cancel while the agent works: the run ends, its chat stays in view.
    package func cancel() {
        endRun()
        phase = .idle
    }

    /// The panel closed, or the app quits: the run ends and its chat goes.
    /// Reopening starts a new run from `connect_status`.
    package func close() {
        endRun()
        engine = nil
        phase = .idle
        wordsChosen = false
        dropHosts()
        if startInfo == .failed { startInfo = .loading }  // the next panel asks again
    }

    /// Returns once the hosts question under way was answered.
    package func hostsAnswered() async {
        await hostsTask?.value
    }

    /// Returns once a started run's first turn is under way (or the run
    /// ended first).
    package func prepared() async {
        await startTask?.value
    }

    // MARK: - Run

    /// A new run: its socket and controller, its browser in browser mode,
    /// then `connect_status` and the chat's first turn.
    private func begin(withoutBrowser: Bool = false) {
        engine = nil
        startPressed = false
        run += 1
        let run = run
        runFailure = nil
        fellBack = withoutBrowser
        notice = withoutBrowser ? Self.noBrowserNotice : nil
        let controller = ConnectRunController(driver: driver)
        listen(to: controller, run: run)
        let server = ConnectRunServer(service: service, handler: handler(for: controller))
        self.controller = controller
        phase = .starting
        let token: String
        do {
            token = try server.start().token
        } catch {
            phase = .running
            runFailure = .agent(reason: Self.socketFailedMessage)
            return
        }
        self.server = server
        startTask = Task { [weak self] in
            await self?.prepare(run: run, token: token)
        }
    }

    /// What the run's controller tells the session about its browser.
    private func listen(to controller: ConnectRunController, run: Int) {
        controller.onSecretCardChanged = { [weak self] shown in
            guard let self, run == self.run else { return }
            secretCard(shown: shown)
        }
        controller.onBrowserGiveUp = { [weak self] host in
            guard let self, run == self.run else { return }
            gaveUp(host: host)
        }
        controller.onBrowserUnavailable = { [weak self] in
            guard let self, run == self.run else { return }
            browserUnavailable()
        }
        controller.onConnected = { [weak self] in
            guard let self, run == self.run else { return }
            connected()
        }
    }

    private func prepare(run: Int, token: String) async {
        guard run == self.run else { return }
        if mode == .browser {
            guard await openBrowser(run: run, token: token) else { return }
        }
        await launch(run: run)
    }

    /// `connect_status` (read now: the grant may have lasted), then the chat's first turn.
    private func launch(run: Int) async {
        let status = await driver.status()
        guard run == self.run else { return }
        statusJSON = Self.json(status)
        startTask = nil
        let engine = EmbeddedChatEngine(spec: spec(), store: MemoryEmbeddedChatStore(), aiService: aiService,
                                        gate: gate, provider: harness.id)
        engine.onTurnFinished = { [weak self] outcome in self?.turnFinished(outcome, run: run) }
        self.engine = engine
        phase = .running
        engine.send(Self.startPrompt, pressed: false)
    }

    private func spec() -> ChatSurfaceSpec {
        let status = statusJSON
        let provider = harness.id
        // Only a browser turn names the browser: a words turn cannot reach it.
        let browserEnv = mode == .browser ? browserRun.map { [ConnectWire.browserEnv: String($0)] } ?? [:] : [:]
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "connect", contextID: service, conversationID: nil),
            persistence: .memory,
            toolAccess: .connect(service: service, mode: mode),
            ownerInstructions: false,
            systemPrompt: { Self.systemPrompt(status: status) },
            emptyHint: "",
            // Always the chosen harness: a connect turn is never routed.
            runOptions: { ChatRunOptions(provider: provider) },
            extraEnvironment: { [weak server] in
                (server?.environment ?? [:]).merging(browserEnv) { _, new in new }
            }
        )
    }

    private func turnFinished(_ outcome: EmbeddedChatEngine.TurnOutcome, run: Int) {
        guard run == self.run else { return }
        switch outcome {
        case .failed:
            runFailure = Self.failure(engine?.lastFailure)
        case .notStarted(let message):
            runFailure = .agent(reason: message)
        case .completed:
            runFailure = nil
        case .stopped:
            break
        }
    }

    private func endRun() {
        run += 1
        startPressed = false
        startTask?.cancel()  // the grant's process ends with it
        startTask = nil
        // Before the controller: its end closes a secret card, and a browser
        // about to close is not shown again.
        endBrowser()
        controller?.end()
        controller = nil
        server?.stop()
        server = nil
        engine?.shutdown(quietly: true)
        fellBack = false
        notice = nil
        runFailure = nil
    }

    // MARK: - The run's browser

    /// Registers a new number, then installs the grant. True when the run
    /// goes on (with the browser or without it), false when it ended meanwhile.
    private func openBrowser(run: Int, token: String) async -> Bool {
        let number = Int64.random(in: 1..<(Int64(1) << 53))
        browserRun = number
        browsers.onEnded(run: number) { [weak self] in self?.browserEnded(number) }
        browsers.register(run: number, token: token, agent: harness.name)
        var outcome: ConnectGrantOutcome?
        do {
            let browsers = browsers
            let service = service
            outcome = try await ConnectBrowserCLI.bounded(ConnectBrowserCLI.grantBudget, sleep: sleep) {
                try await browsers.grant(run: number, token: token, service: service)
            }
        } catch {
            outcome = nil
        }
        guard run == self.run else { return false }
        // Closed while it opened: `browserEnded` already said so.
        guard browserRun == number else { return true }
        if let outcome {
            browser = .live(run: number)
            if outcome.chromeFailed { notice = Self.chromeNotice }
        } else {
            endBrowser()
            fallBack(Self.noBrowserNotice)
        }
        return true
    }

    /// The session closes the browser. State first: the host may call back
    /// before `end` returns.
    private func endBrowser() {
        browser = .none
        guard let number = browserRun else { return }
        browserRun = nil
        browsers.end(run: number)
    }

    /// The host says the browser is gone: the owner closed it, or it broke.
    private func browserEnded(_ number: Int64) {
        guard browserRun == number else { return }
        browserRun = nil
        let was = browser
        browser = .none
        if case .refused = was { return }  // already in words, and the owner knows why
        fallBack(Self.stoppedNotice)
    }

    /// Seals the browser the assistant drives while a secret card shows. One
    /// that was given up has no agent to hide the secret from; if that
    /// happened under the card, its seal is still taken off for the owner.
    private func secretCard(shown: Bool) {
        if shown {
            guard case .live(let number) = browser else { return }
            sealedRun = number
            browsers.seal(run: number)
        } else if let number = sealedRun {
            sealedRun = nil
            if browserRun == number { browsers.unseal(run: number) }
        }
    }

    /// `browser_give_up`: a site refused the browser's sign-in. The browser
    /// stays for the owner until they close it or the run ends.
    private func gaveUp(host: String) {
        guard case .live(let number) = browser else { return }
        let site = grantedSite(host)
        browser = .refused(run: number, site: site)
        fallBack(Self.refusedNotice(site: site))
        browsers.retire(run: number)
    }

    /// `browser_unavailable`: the run's MCP server could not mount the browser.
    private func browserUnavailable() {
        guard case .live = browser else { return }
        endBrowser()
        fallBack(Self.noBrowserNotice)
    }

    /// Connected: the browser has nothing left to do, nor its line to say.
    private func connected() {
        notice = nil
        guard browserRun != nil else { return }
        fellBack = true
        endBrowser()
        engine?.update(spec: spec())
    }

    /// The rest of the run is in words, not an error. The agent is told in a
    /// hidden turn once the current one ends; a failed run waits for Retry.
    private func fallBack(_ notice: String) {
        fellBack = true
        self.notice = notice
        guard let engine else { return }  // before the first turn: it starts in words
        engine.update(spec: spec())
        if case .failed = state { return }
        engine.sendFollowUp(prompt: Self.wordsFollowUp)
    }

    /// `host` when the grant covers it; nil for anything else the agent
    /// wrote, which the panel does not repeat.
    private func grantedSite(_ host: String) -> String? {
        guard case .ready(let hosts, _) = startInfo else { return nil }
        var site = host.lowercased()
        if site.hasSuffix(".") { site.removeLast() }
        guard site.unicodeScalars.allSatisfy(Self.hostCharacters.contains) else { return nil }
        return hosts.contains { site == $0 || site.hasSuffix("." + $0) } ? site : nil
    }

    private static let hostCharacters = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyz0123456789.-")

    // MARK: - The Start line

    /// Asks which sites the browser may open. A failure after a pressed
    /// Start begins the run in words.
    private func askHosts() {
        guard hostsTask == nil else { return }
        startInfo = .loading
        let browsers = browsers
        let service = service
        let sleep = sleep
        hostsTask = Task { [weak self] in
            let info = try? await ConnectBrowserCLI.bounded(ConnectBrowserCLI.hostsBudget, sleep: sleep) {
                try await browsers.hosts(service: service)
            }
            guard !Task.isCancelled else { return }
            self?.hostsAnswer(info)
        }
    }

    private func hostsAnswer(_ info: ConnectStartInfo?) {
        hostsTask = nil
        let pressed = startPressed
        startPressed = false
        // No sites is nothing to consent to.
        if let info, !info.hosts.isEmpty {
            startInfo = .ready(hosts: info.hosts, chrome: info.chrome)
            return
        }
        startInfo = .failed
        if pressed, phase == .idle { begin(withoutBrowser: true) }
    }

    private func dropHosts() {
        hostsTask?.cancel()
        hostsTask = nil
    }

    // MARK: - Strings and mapping

    static let runEndedMessage = "this run has ended"
    static let openingMessage = "the assistant is still opening the browser"
    static let socketFailedMessage = "Couldn't open the assistant's line to Watchtower."
    /// The hidden turn after a browser that is gone or was refused.
    package static let wordsFollowUp =
        "The browser isn't available any more. Continue in words from the current step."
    package static let chromeNotice = "Couldn't use your Chrome logins: sign in here when a site asks."
    package static let noBrowserNotice = "Couldn't open the browser. I'll tell you each step instead."
    package static let stoppedNotice = "The browser stopped. I'll tell you each step instead."
    package static func refusedNotice(site: String?) -> String {
        "\(site ?? "A site") didn't let Watchtower's browser sign in. "
            + "I'll tell you each step instead: do them in your own browser."
    }

    /// Watchtower's part of the run's system prompt (the CLI puts the connect
    /// prompt and the playbook before it): the state the playbook resumes from.
    package static func systemPrompt(status: String) -> String {
        "The current state from connect_status, read when this run started:\n\(status)\n"
            + "Resume the playbook from this state."
    }

    /// A failed turn as the panel's failure: the harness's usage limit, its
    /// CLI missing, or the agent's own words.
    package static func failure(_ failure: EmbeddedChatErrorClassifier.Failure?) -> ConnectAssistantFailure {
        guard let failure else { return .agent(reason: nil) }
        switch failure.code {
        case .quotaExhausted, .rateLimit:
            return .quota
        case .providerUnavailable where missingPhrases.contains(where: failure.message.lowercased().contains):
            return .harnessMissing
        default:
            return .agent(reason: failure.message)
        }
    }

    /// What a missing CLI says: the app's own (`WatchtowerAIError.cliNotFound`
    /// and `.launchFailed`), or the harness binary not found on PATH.
    private static let missingPhrases = [
        "cli not found", "couldn't start the watchtower cli", "executable file not found",
        "command not found", "no such file or directory", "not installed"
    ]

    private static func json(_ status: ConnectStatus) -> String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return (try? encoder.encode(status)).flatMap { String(bytes: $0, encoding: .utf8) } ?? "{}"
    }
}

/// The connect assistants of the app, one per service, so reopening the
/// panel (or a second entry point) shows the same session.
@MainActor
package final class ConnectAssistantCenter {
    /// Builds a service's session (its driver, harnesses and browser); nil when
    /// the service offers no assistant.
    package typealias SessionFactory = @MainActor (String) -> ConnectAssistantSession?

    private var sessions: [String: ConnectAssistantSession] = [:]
    private let makeSession: SessionFactory

    package init(makeSession: @escaping SessionFactory) {
        self.makeSession = makeSession
    }

    package func session(for service: String) -> ConnectAssistantSession? {
        if let session = sessions[service] { return session }
        let session = makeSession(service)
        sessions[service] = session
        return session
    }

    /// The service's session if one was made; never makes one.
    package func loaded(_ service: String) -> ConnectAssistantSession? { sessions[service] }

    /// Forgets the service's session after closing it, so the next
    /// `session(for:)` makes a fresh one (its harness list read again).
    package func drop(_ service: String) {
        sessions.removeValue(forKey: service)?.close()
    }

    /// App quit: every run ends (its held calls answer `closed`, the sockets
    /// close, the chats stop).
    package func closeAll() {
        for session in sessions.values { session.close() }
    }
}
