import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

private actor Calls {
    var located: [String] = []
    var tested: [String] = []
    var helped: [String] = []
    var entered = 0
    func locate(_ a: String) { located.append(a) }
    func test(_ a: String) { tested.append(a) }
    func help(_ a: String) { helped.append(a) }
    func enter() -> Int { entered += 1; return entered }
    func enteredCount() -> Int { entered }
}

final class OnboardingAgentCheckTests: XCTestCase {
    private typealias Agent = OnboardingAgentChoice.Agent
    private typealias Result = OnboardingAgentTestResult

    private func probes(
        configured: String? = nil,
        allowed: @escaping @Sendable (Agent) -> Bool = { _ in true },
        located: [Agent: String] = [.claude: "/opt/bin/claude", .codex: "/opt/bin/codex"],
        lookupFailed: [Agent: String] = [:],
        resolve: @escaping @Sendable (String) -> String = { $0 },
        help: @escaping @Sendable (Agent, String) async -> String? = { _, _ in nil },
        calls: Calls,
        test: @escaping @Sendable (String?, String?) async -> Result
    ) -> OnboardingAgentProbes {
        OnboardingAgentProbes(
            configuredProvider: configured,
            allowed: allowed,
            locate: { agent in
                await calls.locate(agent.rawValue)
                if let failed = lookupFailed[agent] { return .failed(failed) }
                return located[agent].map { .found($0) } ?? .notFound
            },
            resolve: resolve,
            help: { agent, exe in await calls.help(agent.rawValue); return await help(agent, exe) },
            test: { provider, exe in await calls.test(provider ?? "<configured>"); return await test(provider, exe) },
            home: "/Users/acme"
        )
    }

    func testForbiddenAgentIsNeverLocatedOrTested() async {
        let calls = Calls()
        let pass: @Sendable (String?, String?) async -> Result = { _, _ in Result(ok: true) }
        let result = await OnboardingAgentCheck.run(probes(allowed: { $0 != .claude }, calls: calls, test: pass))
        XCTAssertEqual(result.statuses[.claude], .forbidden)
        let located = await calls.located
        let tested = await calls.tested
        XCTAssertFalse(located.contains("claude"))
        XCTAssertFalse(tested.contains("claude"))
    }

    func testMissingAgentCostsNoRequest() async {
        let calls = Calls()
        let result = await OnboardingAgentCheck.run(probes(located: [.claude: "/opt/bin/claude"], calls: calls) { _, _ in Result(ok: true) })
        XCTAssertEqual(result.statuses[.codex], .notInstalled)
        let tested = await calls.tested
        XCTAssertEqual(tested, ["claude"])
    }

    /// M2: a lookup the CLI could not answer is Check failed with its own
    /// line and no test, never Not installed.
    func testLookupFailureIsFailedNotNotInstalled() async {
        let calls = Calls()
        let result = await OnboardingAgentCheck.run(probes(
            lookupFailed: [.claude: "loading config: permission denied"],
            calls: calls
        ) { _, _ in Result(ok: true) })
        XCTAssertEqual(
            result.statuses[.claude],
            .failed(OnboardingAgentChoice.lookupFailureMessage(.claude, error: "loading config: permission denied"))
        )
        XCTAssertEqual(result.statuses[.codex], .ready)
        let tested = await calls.tested
        XCTAssertEqual(tested, ["codex"])
    }

    func testStatusFromTheTest() async {
        func status(_ code: String?) async -> OnboardingAgentChoice.Status? {
            let run: @Sendable (String?, String?) async -> Result = { _, _ in
                code == nil ? Result(ok: true) : Result(ok: false, errorCode: code, error: "boom")
            }
            let r = await OnboardingAgentCheck.run(probes(
                located: [.claude: "/opt/bin/claude"],
                help: { _, _ in "  login [options]\n" },
                calls: Calls(),
                test: run
            ))
            return r.statuses[.claude]
        }
        let ready = await status(nil)
        let auth = await status("auth")
        let policy = await status("policy")
        let timeout = await status("timeout")
        XCTAssertEqual(ready, .ready)
        XCTAssertEqual(auth, .signedOut)
        XCTAssertEqual(policy, .forbidden)
        XCTAssertEqual(timeout, .failed(OnboardingAgentChoice.failureMessage(.claude, code: "timeout", error: "boom")))
    }

    func testBothInstalledAreTestedInParallel() async {
        let calls = Calls()
        let result = await OnboardingAgentCheck.run(probes(calls: calls) { _, _ in
            _ = await calls.enter()
            // Opens only when both have been entered.
            for _ in 0..<2000 where await calls.enteredCount() < 2 { try? await Task.sleep(nanoseconds: 1_000_000) }
            let count = await calls.enteredCount()
            return Result(ok: count >= 2)
        })
        XCTAssertEqual(result.statuses[.claude], .ready)
        XCTAssertEqual(result.statuses[.codex], .ready)
    }

    func testInstallFromLocatedPath() async {
        let calls = Calls()
        let seen = Calls()
        let resolved = "/opt/homebrew/lib/node_modules/@openai/codex/bin/codex.js"
        let record: @Sendable (String?, String?) async -> Result = { _, exe in
            await seen.test(exe ?? "nil")
            return Result(ok: true)
        }
        let result = await OnboardingAgentCheck.run(probes(
            located: [.codex: "/opt/homebrew/bin/codex"],
            resolve: { $0 == "/opt/homebrew/bin/codex" ? resolved : $0 },
            calls: calls,
            test: record
        ))
        XCTAssertEqual(result.installs[.codex], .init(path: resolved, kind: .npm, executable: "/opt/homebrew/bin/codex"))
        let exes = await seen.tested
        XCTAssertEqual(exes, ["/opt/homebrew/bin/codex"])
    }

    func testHelpProbeOnlyForSignedOut() async {
        let calls = Calls()
        let helpSeen = Calls()
        let claudeSignedOut: @Sendable (String?, String?) async -> Result = { provider, _ in
            provider == "claude" ? Result(ok: false, errorCode: "auth") : Result(ok: true)
        }
        let result = await OnboardingAgentCheck.run(probes(
            help: { agent, exe in await helpSeen.help("\(agent.rawValue)=\(exe)"); return "Commands:\n  logout\n" },
            calls: calls,
            test: claudeSignedOut
        ))
        let helped = await helpSeen.helped
        XCTAssertEqual(helped, ["claude=/opt/bin/claude"])
        XCTAssertEqual(result.outdated, [.claude])
    }

    func testHelpTimeoutCountsAsOutdated() async {
        let authFails: @Sendable (String?, String?) async -> Result = { _, _ in Result(ok: false, errorCode: "auth") }
        let result = await OnboardingAgentCheck.run(probes(
            located: [.claude: "/opt/bin/claude"],
            help: { _, _ in nil },
            calls: Calls(),
            test: authFails
        ))
        XCTAssertEqual(result.outdated, [.claude])
    }

    func testOtherProviderWorking() async {
        let calls = Calls()
        let result = await OnboardingAgentCheck.run(probes(configured: "ollama", calls: calls) { _, _ in Result(ok: true) })
        XCTAssertEqual(result.otherProvider, "Ollama / Local")
        XCTAssertNil(result.otherProviderFailure)
        let located = await calls.located
        let tested = await calls.tested
        XCTAssertTrue(located.isEmpty)
        XCTAssertEqual(tested, ["<configured>"])
    }

    func testOtherProviderFailingChecksTheAgents() async {
        let calls = Calls()
        let result = await OnboardingAgentCheck.run(probes(configured: "ollama", calls: calls) { provider, _ in
            provider == nil ? Result(ok: false, errorCode: "transport") : Result(ok: true)
        })
        XCTAssertEqual(result.otherProvider, "Ollama / Local")
        XCTAssertEqual(result.otherProviderFailure, "Couldn’t reach it.")
        XCTAssertEqual(result.statuses[.claude], .ready)
        XCTAssertEqual(result.statuses[.codex], .ready)
    }

    // MARK: OpenCode

    private static let openCodeOnly: [Agent: String] = [.opencode: "/opt/bin/opencode"]

    func testOpenCodeStatusFromTheTest() async {
        let cases: [(String?, OnboardingAgentChoice.Status)] = [
            (nil, .ready),
            ("auth", .signedOut),
            ("policy", .forbidden),
            // A failed test. A sign-in state Go cannot tell is no failure: the
            // call goes on, and OpenCode's own answer to it is the result.
            ("capability", .failed(OnboardingAgentChoice.failureMessage(.opencode, code: "capability", error: "boom")))
        ]
        let help: @Sendable (Agent, String) async -> String? = { _, _ in "  opencode auth login\n" }
        for (code, want) in cases {
            let answer = code.map { Result(ok: false, errorCode: $0, error: "boom") } ?? Result(ok: true)
            let result = await OnboardingAgentCheck.run(probes(
                located: Self.openCodeOnly, help: help, calls: Calls()
            ) { _, _ in answer })
            XCTAssertEqual(result.statuses[.opencode], want, code ?? "ok")
        }
    }

    func testMissingOrForbiddenOpenCodeCostsNoRequest() async {
        for (allowed, want) in [(true, OnboardingAgentChoice.Status.notInstalled), (false, .forbidden)] {
            let calls = Calls()
            let policy: @Sendable (Agent) -> Bool = { allowed || $0 != .opencode }
            let result = await OnboardingAgentCheck.run(probes(
                allowed: policy, located: [:], calls: calls
            ) { _, _ in Result(ok: true) })
            XCTAssertEqual(result.statuses[.opencode], want)
            let tested = await calls.tested
            XCTAssertEqual(tested, [])
        }
    }

    func testSignedOutOpenCodeWithItsLoginHelpIsNotOutdated() async {
        let helpSeen = Calls()
        let help: @Sendable (Agent, String) async -> String? = { agent, exe in
            await helpSeen.help("\(agent.rawValue)=\(exe)")
            return "USAGE\n  $ opencode auth login [url]\n"
        }
        let result = await OnboardingAgentCheck.run(probes(
            located: Self.openCodeOnly, help: help, calls: Calls()
        ) { _, _ in Result(ok: false, errorCode: "auth") })
        XCTAssertEqual(result.statuses[.opencode], .signedOut)
        XCTAssertEqual(result.outdated, [])
        let helped = await helpSeen.helped
        XCTAssertEqual(helped, ["opencode=/opt/bin/opencode"])
    }

    // MARK: A known agent that cannot start yet, configured as the provider

    /// Registers `sample-agent`, launch-pending unless told otherwise; the
    /// registry is put back after the test.
    @MainActor
    private func registerSample(launchPending: String = "not built yet") {
        let saved = AgentRegistry.shared.snapshot
        addTeardownBlock { @MainActor in AgentRegistry.shared.replace(saved) }
        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample", launchPending: launchPending))
    }

    func testPendingAgentProviderWorkingIsTheOtherProvider() async {
        await registerSample()
        let calls = Calls()
        let result = await OnboardingAgentCheck.run(probes(configured: "sample-agent", calls: calls) { _, _ in Result(ok: true) })
        XCTAssertEqual(result.otherProvider, "Sample")
        XCTAssertNil(result.otherProviderFailure)
        let located = await calls.located
        let tested = await calls.tested
        XCTAssertTrue(located.isEmpty)
        XCTAssertEqual(tested, ["<configured>"])
    }

    func testPendingAgentProviderFailingChecksTheAgents() async {
        await registerSample()
        let result = await OnboardingAgentCheck.run(probes(configured: "sample-agent", calls: Calls()) { provider, _ in
            provider == nil ? Result(ok: false, errorCode: "transport") : Result(ok: true)
        })
        XCTAssertEqual(result.otherProvider, "Sample")
        XCTAssertEqual(result.otherProviderFailure, "Couldn’t reach it.")
        XCTAssertEqual(result.statuses[.claude], .ready)
        XCTAssertNil(result.statuses[Agent(registryID: "sample-agent")])
    }

    func testTilesOnlySkipsTheConfiguredProvider() async {
        await registerSample()
        let calls = Calls()
        let result = await OnboardingAgentCheck.runTiles(probes(configured: "sample-agent", calls: calls) { _, _ in Result(ok: true) })
        XCTAssertNil(result.otherProvider)
        XCTAssertEqual(result.statuses[.claude], .ready)
        let tested = await calls.tested
        XCTAssertEqual(Set(tested), ["claude", "codex"])
    }

    /// Once it can start, the same agent is one of the tiles.
    func testLaunchableConfiguredAgentIsNoOtherProvider() async {
        await registerSample(launchPending: "")
        let calls = Calls()
        let result = await OnboardingAgentCheck.run(probes(configured: "sample-agent", located: [:], calls: calls) { _, _ in Result(ok: true) })
        XCTAssertNil(result.otherProvider)
        XCTAssertEqual(result.statuses[Agent(registryID: "sample-agent")], .notInstalled)
        let tested = await calls.tested
        XCTAssertEqual(tested, [])
    }
}
