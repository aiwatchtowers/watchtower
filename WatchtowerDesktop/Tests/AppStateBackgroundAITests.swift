import Foundation
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// `AppState.backgroundAI` (#1886, spec §3.3): the answer in the shared
/// config resolved with the forced policy, re-read by `reloadBackgroundAI()`.
@MainActor
final class AppStateBackgroundAITests: XCTestCase {
    private func appState(config: String?, policy: [String: Any] = [:]) throws -> (AppState, String) {
        ProviderCatalogFixture.seedShared() // the agents' plans come from the catalog, as after the launch read
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-bgai-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        if let config { try config.write(toFile: path, atomically: true, encoding: .utf8) }
        let state = AppState.isolated(managedPolicy: policy)
        state.managedPolicy.refresh()
        state.sharedConfig = ConfigService(configPath: path)
        return (state, path)
    }

    private func write(_ text: String, to path: String) throws {
        try ConfigFileLock.withLock(configPath: path) { token in
            try ConfigFileWriter.writeConfigFile(text, configPath: path, token: token)
        }
    }

    func testNoConfigIsUnansweredAndPrompts() throws {
        let (state, _) = try appState(config: nil)
        XCTAssertEqual(state.backgroundAI, BackgroundAIConsent.resolve(answer: nil, policy: nil))
        XCTAssertTrue(state.backgroundAI.prompt)
        XCTAssertFalse(state.backgroundAIConfigUnreadable)
    }

    func testAnswerAndPolicyResolveTogether() throws {
        let (state, _) = try appState(config: "ai: {background_runs: allowed}\n", policy: ["AllowBackgroundAI": false])
        XCTAssertEqual(state.backgroundAI.reason, .organization)
        XCTAssertTrue(state.backgroundAI.locked)
        let (owner, _) = try appState(config: "ai: {background_runs: allowed}\n")
        XCTAssertEqual(owner.backgroundAI, .allowedByOwner)
    }

    /// An answer written outside the Desktop shows after the re-read.
    func testReloadPicksUpAnAnswerFromTheTerminal() throws {
        let (state, path) = try appState(config: "ai: {model: m}\n")
        XCTAssertTrue(state.backgroundAI.prompt)
        try write("ai: {model: m, background_runs: paused}\n", to: path)
        state.reloadBackgroundAI()
        XCTAssertEqual(state.backgroundAI.reason, .owner)
        XCTAssertFalse(state.backgroundAI.isAllowed)
    }

    /// A broken config.yaml reads paused even when the profile allows (Go `Current`).
    func testUnreadableConfigIsPausedWithAPermissiveProfile() throws {
        let (state, _) = try appState(config: "ai: [unclosed\n", policy: ["AllowBackgroundAI": true])
        XCTAssertFalse(state.backgroundAI.isAllowed)
        XCTAssertEqual(state.backgroundAI.reason, .unanswered)
        XCTAssertTrue(state.backgroundAIConfigUnreadable)
    }

    /// The consent screen names the provider saved in config.yaml, read when
    /// it opens: an unsaved Settings edit does not change it, a save does.
    func testConsentModelDisclosesThePersistedProvider() throws {
        let (state, path) = try appState(config: "ai: {provider: codex}\n")
        state.sharedConfig.aiProvider = "claude" // an unsaved edit
        let runner = FakeCLIRunner(stdout: Data())
        XCTAssertEqual(state.makeBackgroundAIConsentModel(runner: runner)?.agent, .codex)

        try write("ai: {provider: claude, fallback: {enabled: true, provider: codex}}\n", to: path)
        let model = try XCTUnwrap(state.makeBackgroundAIConsentModel(runner: runner))
        XCTAssertEqual(model.agent, .claude)
        XCTAssertEqual(model.reserve, .codex)
    }

    /// Opening the sheet reads the provider catalog once, then opens it: a
    /// read that worked leaves out a saved reserve the preferred provider
    /// does not pair with (Go routes to none).
    func testOpeningReadsTheCatalogOnceThenLeavesAnUnpairedReserveOut() async throws {
        let (state, _) = try appState(config: "ai: {provider: claude, fallback: {enabled: true, provider: ollama}}\n")
        var reads = 0
        state.consentCatalogReloadOverride = { reads += 1; return true }

        state.presentBackgroundAIConsent()
        for _ in 0..<10 where state.backgroundAIConsentSheet.opened == nil { await Task.yield() }

        XCTAssertEqual(reads, 1)
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .reEntry)
        XCTAssertNil(state.backgroundAIConsentSheet.model?.reserve, "Claude does not pair with Ollama")
    }

    /// Two requests before the sheet opens make one presentation with one
    /// catalog read; once it is answered nothing queued opens it again.
    func testTwoRequestsBeforeTheOpenShareOneReadAndAnAnswerKeepsItClosed() async throws {
        let (state, _) = try appState(config: "ai: {provider: claude}\n")
        var reads = 0
        let (gate, release) = AsyncStream<Void>.makeStream()
        state.consentCatalogReloadOverride = {
            reads += 1
            for await _ in gate { break }
            return true
        }

        state.presentBackgroundAIConsent()
        state.presentBackgroundAIConsent()
        for _ in 0..<10 { await Task.yield() }
        release.yield()
        for _ in 0..<20 where state.backgroundAIConsentSheet.opened == nil { await Task.yield() }

        XCTAssertEqual(reads, 1, "one read per opening")
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .reEntry)
        XCTAssertTrue(state.backgroundAIConsentSheetAnswered())
        release.yield()
        for _ in 0..<20 { await Task.yield() }
        XCTAssertNil(state.backgroundAIConsentSheet.opened, "no queued read reopens an answered sheet")
        XCTAssertEqual(reads, 1)
    }

    /// A sheet answer that lands while the opening's read is still running
    /// drops that opening.
    func testAnAnswerDuringTheReadDropsThePendingOpening() async throws {
        let (state, _) = try appState(config: "ai: {provider: claude}\n")
        let (gate, release) = AsyncStream<Void>.makeStream()
        state.consentCatalogReloadOverride = {
            for await _ in gate { break }
            return true
        }

        state.presentBackgroundAIConsent()
        for _ in 0..<10 { await Task.yield() }
        XCTAssertTrue(state.backgroundAIConsentSheetAnswered())
        release.yield()
        for _ in 0..<20 { await Task.yield() }

        XCTAssertNil(state.backgroundAIConsentSheet.opened)
    }

    /// An answer on a surface other than the sheet (onboarding's consent
    /// step) while the opening's read runs drops that opening too.
    func testAnOnboardingAnswerDuringTheReadDropsThePendingOpening() async throws {
        let (state, _) = try appState(config: "ai: {provider: claude}\n")
        let (gate, release) = AsyncStream<Void>.makeStream()
        state.consentCatalogReloadOverride = {
            for await _ in gate { break }
            return true
        }

        state.presentBackgroundAIConsent()
        for _ in 0..<10 { await Task.yield() }
        _ = await state.answerBackgroundAIConsentStep {}
        release.yield()
        for _ in 0..<20 { await Task.yield() }

        XCTAssertNil(state.backgroundAIConsentSheet.opened)
    }

    /// A request (A) whose sheet is closed while its read runs, then a new
    /// request (B): only B's completion may open the sheet, never A's.
    func testOnlyTheLatestRequestsReadOpensAfterAClose() async throws {
        let (state, _) = try appState(config: "ai: {provider: claude}\n")
        let (gateA, releaseA) = AsyncStream<Void>.makeStream()
        let (gateB, releaseB) = AsyncStream<Void>.makeStream()
        var reads = 0
        state.consentCatalogReloadOverride = {
            reads += 1
            for await _ in reads == 1 ? gateA : gateB { break }
            return true
        }

        state.presentBackgroundAIConsent()
        for _ in 0..<10 { await Task.yield() }
        state.backgroundAIConsentSheet.close()
        state.presentBackgroundAIConsent()
        for _ in 0..<10 { await Task.yield() }
        XCTAssertEqual(reads, 2, "B makes its own read")

        releaseA.yield()
        for _ in 0..<20 { await Task.yield() }
        XCTAssertNil(state.backgroundAIConsentSheet.opened, "A's read never opens the sheet")

        releaseB.yield()
        for _ in 0..<20 where state.backgroundAIConsentSheet.opened == nil { await Task.yield() }
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .reEntry, "B's read opens it")
    }

    /// A read that fails still opens the sheet, with the saved reserve
    /// listed: consent over-reports, never under.
    func testAFailedCatalogReadStillOpensWithTheSavedReserve() async throws {
        let (state, _) = try appState(config: "ai: {provider: claude, fallback: {enabled: true, provider: ollama}}\n")
        var reads = 0
        state.consentCatalogReloadOverride = { reads += 1; return false }

        state.presentBackgroundAIConsent()
        for _ in 0..<10 where state.backgroundAIConsentSheet.opened == nil { await Task.yield() }

        XCTAssertEqual(reads, 1)
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .reEntry)
        XCTAssertNotNil(state.backgroundAIConsentSheet.model?.reserve, "the saved reserve is listed")
    }

    /// The catalog read saw one config, then another writer saved another
    /// before the disclosure read it: the pairs may be the old config's, so
    /// the saved reserve is listed (over-report, never under) (#2850).
    func testAConfigChangedAfterTheCatalogReadListsTheSavedReserve() async throws {
        let (state, path) = try appState(config: "ai: {provider: claude, fallback: {enabled: true, provider: ollama}}\n")
        state.consentCatalogReloadOverride = {
            try? self.write("ai: {provider: claude, model: m, fallback: {enabled: true, provider: ollama}}\n", to: path)
            return true
        }

        state.presentBackgroundAIConsent()
        for _ in 0..<10 where state.backgroundAIConsentSheet.opened == nil { await Task.yield() }

        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .reEntry)
        XCTAssertNotNil(state.backgroundAIConsentSheet.model?.reserve, "another config than the catalog's: the saved reserve is listed")
    }

    /// Background AI became allowed (on another surface, read back on
    /// activation) while a re-entry waited for its catalog read: that
    /// re-entry is dropped, no sheet opens after the approval (Decision 12).
    func testAnAllowDuringTheReadDropsThePendingOpening() async throws {
        let (state, path) = try appState(config: "ai: {provider: claude}\n")
        let (gate, release) = AsyncStream<Void>.makeStream()
        state.consentCatalogReloadOverride = {
            for await _ in gate { break }
            return true
        }

        state.presentBackgroundAIConsent()
        for _ in 0..<10 { await Task.yield() }
        try write("ai: {provider: claude, background_runs: allowed}\n", to: path)
        state.reloadBackgroundAI()
        XCTAssertEqual(state.backgroundAI, .allowedByOwner)
        release.yield()
        for _ in 0..<20 { await Task.yield() }

        XCTAssertNil(state.backgroundAIConsentSheet.opened, "no sheet opens after the approval")
        XCTAssertFalse(state.backgroundAIConsentSheet.showsConfigError)
    }

    /// The upgrade sheet waits for the What's New pass, and a re-entry while
    /// the sheet is marked open re-asserts it with its kind.
    func testUpgradeSheetWaitsForWhatsNewAndReentryReasserts() async throws {
        let (state, _) = try appState(config: nil)
        state.onboarding.goTo(.complete)
        state.updateService.buildFlavor = ""
        let suite = "AppStateBackgroundAITests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { defaults.removePersistentDomain(forName: suite) }
        state.updateService.defaults = defaults
        XCTAssertFalse(state.updateService.isWhatsNewSettled)
        state.syncBackgroundAIConsentSheet()
        XCTAssertFalse(state.isBackgroundAIConsentPresented, "What's New may still open")

        state.updateService.fetchInstalledNotes = { _ in nil }
        await state.updateService.showWhatsNewIfUpdated(currentVersion: "1.0.0")
        state.syncBackgroundAIConsentSheet()
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .upgrade)

        state.presentBackgroundAIConsent()
        XCTAssertNil(state.backgroundAIConsentSheet.opened, "closed for a moment")
        for _ in 0..<10 where state.backgroundAIConsentSheet.opened == nil { await Task.yield() }
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .upgrade)
    }

    /// A config.yaml that is there but unreadable gives no model (never
    /// Claude and the default cadence): the re-entry shows the config error.
    func testUnreadableConfigShowsTheErrorNotDefaults() throws {
        let (state, _) = try appState(config: "ai: [unclosed\n")
        XCTAssertNil(state.makeBackgroundAIConsentModel(runner: FakeCLIRunner(stdout: Data())))
        state.presentBackgroundAIConsent()
        XCTAssertNil(state.backgroundAIConsentSheet.opened)
        XCTAssertTrue(state.backgroundAIConsentSheet.showsConfigError)

        let (missing, _) = try appState(config: nil)
        XCTAssertEqual(missing.makeBackgroundAIConsentModel(runner: FakeCLIRunner(stdout: Data()))?.agent, .claude,
                       "a missing file reads as the defaults")
    }
}
