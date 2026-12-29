import XCTest
import WatchtowerTestSupport
@testable import WatchtowerCore

final class OnboardingAgentChoiceTests: XCTestCase {
    private typealias Choice = OnboardingAgentChoice

    private func choice(
        _ claude: Choice.Status,
        _ codex: Choice.Status,
        _ copilot: Choice.Status = .notInstalled,
        opencode: Choice.Status = .notInstalled,
        agy: Choice.Status = .notInstalled,
        configured: String? = nil
    ) -> Choice {
        var choice = Choice(statuses: [.claude: claude, .codex: codex, .opencode: opencode, .agy: agy, .copilot: copilot])
        choice.applyDefault(configured: configured)
        return choice
    }

    // MARK: Default selection

    func testBothReadyDefaultsToClaude() {
        XCTAssertEqual(choice(.ready, .ready).selected, .claude)
    }

    func testConfiguredAgentWinsOverOrder() {
        XCTAssertEqual(choice(.ready, .ready, configured: "codex").selected, .codex)
        // Even when it is not ready: the owner sees its setup, not a silent switch.
        XCTAssertEqual(choice(.ready, .signedOut, configured: "codex").selected, .codex)
    }

    func testOnlyReadyAgentIsPicked() {
        XCTAssertEqual(choice(.notInstalled, .ready).selected, .codex)
        XCTAssertEqual(choice(.signedOut, .ready).selected, .codex)
    }

    func testInstalledBeatsMissingWhenNoneReady() {
        XCTAssertEqual(choice(.notInstalled, .signedOut).selected, .codex)
        XCTAssertEqual(choice(.failed("x"), .notInstalled).selected, .claude)
    }

    func testNoneInstalledDefaultsToClaude() {
        let none = choice(.notInstalled, .notInstalled)
        XCTAssertEqual(none.selected, .claude)
        XCTAssertTrue(none.noneInstalled)
    }

    func testPolicyForbiddenAgentIsNeverSelected() {
        XCTAssertEqual(choice(.forbidden, .notInstalled, configured: "claude").selected, .codex)
        var forbidden = choice(.forbidden, .ready)
        forbidden.pick(.claude)
        XCTAssertEqual(forbidden.selected, .codex)
        XCTAssertFalse(forbidden.tile(.claude).enabled)
    }

    func testOwnerPickSurvivesLaterChecks() {
        var picked = choice(.ready, .ready)
        picked.pick(.codex)
        picked.statuses = [.claude: .ready, .codex: .signedOut]
        picked.applyDefault(configured: nil)
        XCTAssertEqual(picked.selected, .codex)
        XCTAssertFalse(picked.canContinue)
    }

    func testSelectionWaitsWhileChecking() {
        XCTAssertNil(Choice().selected)
        XCTAssertTrue(Choice().isChecking)
        XCTAssertNil(Choice().continueHint)
    }

    // MARK: Continue and saving

    func testContinueOnlyWithReadySelection() {
        XCTAssertTrue(choice(.ready, .notInstalled).canContinue)
        XCTAssertFalse(choice(.notInstalled, .notInstalled).canContinue)
        XCTAssertFalse(Choice().canContinue)
    }

    func testOtherProviderContinuesWithoutTiles() {
        let other = Choice(
            statuses: [.claude: .notInstalled, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled],
            otherProvider: "Ollama"
        )
        XCTAssertTrue(other.canContinue)
        XCTAssertNil(other.setup)
        XCTAssertNil(other.providerToSave(configured: "ollama"))
        XCTAssertEqual(other.caption, "Watchtower runs on Ollama, set in Settings → AI.")
    }

    func testProviderToSave() {
        XCTAssertEqual(choice(.ready, .ready).providerToSave(configured: nil), "claude")
        XCTAssertEqual(choice(.ready, .ready).providerToSave(configured: " "), "claude")
        XCTAssertNil(choice(.ready, .ready).providerToSave(configured: "claude"))
        var codex = choice(.ready, .ready, configured: "claude")
        codex.pick(.codex)
        XCTAssertEqual(codex.providerToSave(configured: "claude"), "codex")
        XCTAssertNil(choice(.notInstalled, .notInstalled).providerToSave(configured: nil))
    }

    // MARK: Copy

    func testTileCopy() {
        let all: [(Choice.Status, String, Choice.Tone, Bool)] = [
            (.checking, "Checking…", .neutral, true),
            (.ready, "Ready · signed in", .success, false),
            (.notInstalled, "Not installed", .neutral, false),
            (.signedOut, "Installed · not signed in", .warning, false),
            (.failed("boom"), "Check failed", .error, false),
            (.forbidden, "Turned off by your organization", .neutral, false)
        ]
        for (status, text, tone, busy) in all {
            let tile = Choice(statuses: [.claude: status, .codex: .ready]).tile(.claude)
            XCTAssertEqual(tile.title, "Claude Code")
            XCTAssertEqual(tile.status, text)
            XCTAssertEqual(tile.tone, tone)
            XCTAssertEqual(tile.busy, busy)
        }
        XCTAssertEqual(Choice().tile(.codex).title, "Codex CLI")
    }

    func testCaptions() {
        XCTAssertEqual(
            choice(.ready, .ready).caption,
            "Chat, briefings and Workbench run on it. You can change it later in Settings → AI."
        )
        XCTAssertEqual(
            choice(.notInstalled, .notInstalled).caption,
            "Watchtower needs Claude Code, Codex CLI, OpenCode, Antigravity CLI or GitHub Copilot CLI on this Mac. "
                + "Pick one, install it and sign in — it takes a couple of minutes."
        )
        // One forbidden, the other missing: still the "needs" caption.
        XCTAssertTrue(choice(.forbidden, .notInstalled).noneInstalled)
        XCTAssertEqual(Choice.title, "AI agent")
    }

    func testSetupWhenNotInstalled() throws {
        var none = choice(.notInstalled, .notInstalled)
        let claude = try XCTUnwrap(none.setup)
        XCTAssertEqual(claude.title, "Install Claude Code")
        XCTAssertEqual(claude.steps, [
            .init(label: "Install it in Terminal:", command: "curl -fsSL https://claude.ai/install.sh | bash"),
            .init(label: "Sign in:", command: "claude auth login")
        ])
        XCTAssertTrue(claude.showsManualPath)
        XCTAssertEqual(claude.docsURL, "https://code.claude.com/docs/en/setup")
        XCTAssertFalse(claude.runsSignIn)
        none.pick(.codex)
        let codex = try XCTUnwrap(none.setup)
        XCTAssertEqual(codex.title, "Install Codex CLI")
        XCTAssertEqual(codex.steps.map(\.command), ["curl -fsSL https://chatgpt.com/codex/install.sh | sh", "codex login"])
    }

    func testSetupWhenSignedOutOrFailed() throws {
        let signedOut = try XCTUnwrap(choice(.signedOut, .notInstalled).setup)
        XCTAssertEqual(signedOut.title, "Sign in to Claude Code")
        XCTAssertEqual(signedOut.steps, [.init(label: "Or run it in your own Terminal:", command: "claude auth login")])
        XCTAssertFalse(signedOut.showsManualPath)
        XCTAssertTrue(signedOut.runsSignIn)
        XCTAssertNil(signedOut.docsURL)

        let failed = try XCTUnwrap(choice(.failed("timed out"), .notInstalled).setup)
        XCTAssertEqual(failed.title, "Couldn’t check Claude Code")
        XCTAssertEqual(failed.detail, "timed out")
        XCTAssertTrue(failed.steps.isEmpty)
    }

    func testNoSetupWhenReadyCheckingOrForbidden() {
        XCTAssertNil(choice(.ready, .ready).setup)
        XCTAssertNil(Choice().setup)
    }

    func testSetupButtonsAndHints() {
        XCTAssertEqual(Choice.Setup.checkAgain, "Check again")
        XCTAssertEqual(Choice.Setup.manualPath, "Choose the executable…")
        XCTAssertEqual(Choice.Setup.autoCheck, "Watchtower checks again when you come back to this window.")
        XCTAssertEqual(Choice.saveFailure, "Couldn’t save the AI agent.")
        XCTAssertEqual(Choice.Setup.pathSaveFailure, "Couldn’t save the executable’s path.")
        XCTAssertEqual(Choice.Setup.choosePanelMessage(.codex), "Select the Codex CLI executable")
    }

    func testContinueHint() {
        XCTAssertNil(choice(.ready, .ready).continueHint)
        XCTAssertEqual(choice(.notInstalled, .notInstalled).continueHint, "Continue unlocks once Claude Code is ready")
        var codex = choice(.notInstalled, .notInstalled)
        codex.pick(.codex)
        XCTAssertEqual(codex.continueHint, "Continue unlocks once Codex CLI is ready")
    }

    func testDevelopmentPitchNamesTheAgent() {
        var both = choice(.ready, .ready)
        XCTAssertEqual(both.developmentPitch, "Claude Code works your folder’s board. No connections needed")
        both.pick(.codex)
        XCTAssertEqual(both.developmentPitch, "Codex CLI works your folder’s board. No connections needed")
        XCTAssertEqual(Choice().developmentPitch, "Your AI agent works your folder’s board. No connections needed")
    }

    // MARK: Sign-in terminal (ask #1157)

    func testSignInOpensOnceForTheSignedOutPick() {
        var signedOut = choice(.signedOut, .notInstalled)
        XCTAssertEqual(signedOut.signInToOpen, .claude)
        signedOut.signInStarted()
        XCTAssertEqual(signedOut.signIn, .running)
        XCTAssertNil(signedOut.signInToOpen)
        signedOut.signInStopped()
        XCTAssertEqual(signedOut.signIn, .ended(nil))
        // Never reopens by itself after a Stop.
        XCTAssertNil(signedOut.signInToOpen)
        XCTAssertNil(choice(.ready, .signedOut).signInToOpen)
    }

    func testSignInEndCopy() throws {
        var signedOut = choice(.signedOut, .notInstalled)
        signedOut.signInStarted()
        let running = try XCTUnwrap(signedOut.setup)
        XCTAssertEqual(
            running.signInNote,
            "Your browser opens to sign in. When it’s done, this closes and Watchtower checks again."
        )
        XCTAssertFalse(running.signInNoteWarns)
        signedOut.signInEnded(exitCode: 1)
        let failed = try XCTUnwrap(signedOut.setup)
        XCTAssertEqual(failed.signInNote, "Sign-in stopped before it finished (exit code 1).")
        XCTAssertTrue(failed.signInNoteWarns)
        signedOut.signInEnded(exitCode: nil)
        XCTAssertEqual(signedOut.setup?.signInNote, "Sign-in stopped before it finished.")
        signedOut.signInStopped()
        XCTAssertEqual(signedOut.setup?.signInNote, "Sign-in stopped before it finished.")
        signedOut.signInEnded(exitCode: 0)
        XCTAssertEqual(signedOut.signIn, .idle)
        XCTAssertEqual(Choice.signInAgain, "Sign in again")
        XCTAssertEqual(Choice.stopSignIn, "Stop")
    }

    func testPickingAnotherAgentResetsSignIn() {
        var signedOut = choice(.signedOut, .ready)
        signedOut.pick(.claude)
        signedOut.signInStarted()
        signedOut.pick(.codex)
        XCTAssertEqual(signedOut.signIn, .idle)
    }

    /// I1: a recheck shows nothing stale — the tiles read Checking…, the
    /// sign-in note says it checks, and nothing invites a second login.
    func testRecheckShowsCheckingAndBlocksASecondSignIn() throws {
        var signedOut = choice(.signedOut, .notInstalled)
        signedOut.signInStarted()
        signedOut.signInEnded(exitCode: 0)
        signedOut.checkStarted()
        XCTAssertEqual(signedOut.tile(.claude).status, "Checking…")
        XCTAssertTrue(signedOut.tile(.claude).busy)
        XCTAssertTrue(signedOut.tile(.codex).busy)
        let panel = try XCTUnwrap(signedOut.setup)
        XCTAssertTrue(panel.busy)
        XCTAssertEqual(panel.signInNote, "Checking Claude Code again…")
        XCTAssertFalse(panel.signInNoteWarns)
        XCTAssertNil(signedOut.continueHint)
        signedOut.checkFinished()
        XCTAssertEqual(signedOut.tile(.claude).status, "Installed · not signed in")
        XCTAssertEqual(signedOut.setup?.busy, false)
        XCTAssertEqual(signedOut.continueHint, "Continue unlocks once Claude Code is ready")
    }

    func testRecheckKeepsForbiddenAndOtherPanelsBusy() throws {
        var missing = choice(.notInstalled, .forbidden)
        missing.checkStarted()
        XCTAssertEqual(missing.tile(.codex).status, "Turned off by your organization")
        XCTAssertFalse(missing.tile(.codex).busy)
        XCTAssertEqual(missing.setup?.busy, true)
        // A running terminal keeps its own line (Stop stays usable).
        var running = choice(.signedOut, .notInstalled)
        running.signInStarted()
        running.checkStarted()
        XCTAssertEqual(
            running.setup?.signInNote,
            "Your browser opens to sign in. When it’s done, this closes and Watchtower checks again."
        )
    }

    /// M4: an opened sign-in that is idle again (tile switched away and
    /// back) says the owner presses to open it — nothing opens by itself.
    func testOpenedIdleSignInAsksForAPress() throws {
        var signedOut = choice(.signedOut, .ready)
        signedOut.pick(.claude)
        signedOut.signInStarted()
        signedOut.pick(.codex)
        signedOut.pick(.claude)
        XCTAssertEqual(signedOut.signIn, .idle)
        XCTAssertNil(signedOut.signInToOpen)
        let panel = try XCTUnwrap(signedOut.setup)
        XCTAssertEqual(panel.signInNote, "Press Sign in again to open the sign-in here.")
        XCTAssertFalse(panel.signInNoteWarns)
        XCTAssertEqual(Choice.pressToSignIn, "Press Sign in again to open the sign-in here.")
    }

    /// M5: leaving the step with the terminal running is not a Stop: idle,
    /// opened, M4's line on return.
    func testLeavingTheStepEndsTheRunWithoutAWarning() throws {
        var signedOut = choice(.signedOut, .notInstalled)
        signedOut.signInStarted()
        signedOut.signInLeft()
        XCTAssertEqual(signedOut.signIn, .idle)
        XCTAssertNil(signedOut.signInToOpen)
        XCTAssertEqual(signedOut.setup?.signInNote, Choice.pressToSignIn)
        XCTAssertEqual(signedOut.setup?.signInNoteWarns, false)
        // An ended run stays ended.
        signedOut.signInStarted()
        signedOut.signInStopped()
        signedOut.signInLeft()
        XCTAssertEqual(signedOut.signIn, .ended(nil))
    }

    func testLookupFailureMessage() {
        XCTAssertEqual(
            Choice.lookupFailureMessage(.claude, error: "loading config: permission denied"),
            "Watchtower couldn’t look for Claude Code (loading config: permission denied). "
                + "Check that Watchtower’s config file is readable, then check again."
        )
        XCTAssertEqual(
            Choice.lookupFailureMessage(.codex, error: nil),
            "Watchtower couldn’t look for Codex CLI. Check that Watchtower’s config file is readable, then check again."
        )
    }

    func testFailureMessages() {
        XCTAssertEqual(
            Choice.failureMessage(.claude, code: "timeout", error: "x"),
            "Couldn’t reach Claude Code’s service. Check the network or VPN, then check again."
        )
        XCTAssertEqual(
            Choice.failureMessage(.codex, code: "transport", error: nil),
            "Couldn’t reach Codex CLI’s service. Check the network or VPN, then check again."
        )
        // Go's message names Codex even for Claude: never shown.
        XCTAssertEqual(
            Choice.failureMessage(.claude, code: "invalid_output", error: "Codex answered but ignored Watchtower's instructions."),
            "Claude Code answered but ignored Watchtower’s instructions. Update it and check again."
        )
        XCTAssertEqual(
            Choice.failureMessage(.codex, code: "invalid_output", error: nil),
            "Codex CLI answered but ignored Watchtower’s instructions. Update it and check again."
        )
        XCTAssertEqual(
            Choice.failureMessage(.claude, code: nil, error: "Provider request failed (unknown)."),
            "Claude Code didn’t answer (Provider request failed (unknown).). Run it once in Terminal to see what it says, then check again."
        )
        XCTAssertEqual(
            Choice.failureMessage(.claude, code: "x", error: ""),
            "Claude Code didn’t answer. Run it once in Terminal to see what it says, then check again."
        )
    }

    func testOtherProviderFailureBringsTilesBack() {
        var failed = Choice(
            statuses: [.claude: .ready, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled],
            otherProvider: "Ollama",
            otherProviderFailure: "Couldn’t reach the server."
        )
        failed.applyDefault(configured: "ollama")
        XCTAssertTrue(failed.showsTiles)
        XCTAssertEqual(failed.selected, .claude)
        XCTAssertTrue(failed.canContinue)
        XCTAssertEqual(failed.providerToSave(configured: "ollama"), "claude")
        XCTAssertEqual(
            failed.caption,
            "Ollama, set in Settings → AI, didn’t answer: Couldn’t reach the server. "
                + "Pick Claude Code, Codex CLI, OpenCode, Antigravity CLI or GitHub Copilot CLI instead, or fix it in Settings and check again."
        )
        XCTAssertEqual(Choice.Setup.docsLink, "Other ways to install")
    }

    // MARK: GitHub Copilot

    func testCopilotIsNeverPreselectedOverAReadyAgent() {
        XCTAssertEqual(choice(.ready, .ready, .ready).selected, .claude)
        XCTAssertEqual(choice(.notInstalled, .ready, .ready).selected, .codex)
        XCTAssertEqual(choice(.notInstalled, .notInstalled, .ready).selected, .copilot)
        XCTAssertEqual(choice(.ready, .ready, .signedOut, configured: "copilot").selected, .copilot)
    }

    func testCopilotReadyIsPickedAndSaved() {
        var picked = choice(.ready, .notInstalled, .ready)
        picked.pick(.copilot)
        XCTAssertTrue(picked.canContinue)
        XCTAssertNil(picked.setup)
        XCTAssertEqual(picked.tile(.copilot).title, "GitHub Copilot CLI")
        XCTAssertEqual(picked.tile(.copilot).status, "Ready · signed in")
        XCTAssertEqual(picked.providerToSave(configured: "claude"), "copilot")
    }

    /// A tile that is not ready says what to do next, with the commands.
    func testCopilotNotInstalledAndSignedOutNameTheNextStep() throws {
        var missing = choice(.ready, .ready, .notInstalled)
        missing.pick(.copilot)
        let install = try XCTUnwrap(missing.setup)
        XCTAssertEqual(install.title, "Install GitHub Copilot CLI")
        XCTAssertEqual(install.steps.map(\.command), ["brew install copilot-cli", "copilot login"])
        XCTAssertTrue(install.showsManualPath)
        XCTAssertNotNil(install.docsURL)
        XCTAssertFalse(missing.canContinue)

        var signedOut = choice(.ready, .ready, .signedOut)
        signedOut.pick(.copilot)
        XCTAssertEqual(signedOut.signInToOpen, .copilot)
        XCTAssertEqual(signedOut.terminalCommand, "copilot login")
        let signIn = try XCTUnwrap(signedOut.setup)
        XCTAssertEqual(signIn.title, "Sign in to GitHub Copilot CLI")
        XCTAssertTrue(signIn.runsSignIn)
        XCTAssertEqual(signedOut.continueHint, "Continue unlocks once GitHub Copilot CLI is ready")
    }

    func testCopilotFailureAndPolicy() throws {
        var failed = choice(.ready, .ready, .failed("timed out"))
        failed.pick(.copilot)
        XCTAssertEqual(try XCTUnwrap(failed.setup).title, "Couldn’t check GitHub Copilot CLI")
        XCTAssertEqual(failed.setup?.detail, "timed out")

        var forbidden = choice(.notInstalled, .notInstalled, .forbidden, configured: "copilot")
        forbidden.pick(.copilot)
        XCTAssertEqual(forbidden.selected, .claude)
        XCTAssertEqual(forbidden.tile(.copilot).status, "Turned off by your organization")
        XCTAssertTrue(forbidden.caption.contains("needs Claude Code, Codex CLI, OpenCode or Antigravity CLI on this Mac"), forbidden.caption)
    }

    func testPolicyForbidsBoth() {
        let both = choice(.forbidden, .forbidden, .forbidden, opencode: .forbidden, agy: .forbidden)
        XCTAssertNil(both.selected)
        XCTAssertFalse(both.canContinue)
        XCTAssertFalse(both.noneInstalled)
        XCTAssertEqual(both.continueHint, "Continue unlocks once an AI agent is ready")
    }

    // MARK: OpenCode

    func testOnlyOpenCodeReadyIsPreselectedAndSaved() {
        let only = choice(.notInstalled, .notInstalled, opencode: .ready)
        XCTAssertEqual(only.selected, .opencode)
        XCTAssertTrue(only.canContinue)
        XCTAssertNil(only.setup)
        XCTAssertEqual(only.tile(.opencode).title, "OpenCode")
        XCTAssertEqual(only.tile(.opencode).status, "Ready · signed in")
        XCTAssertEqual(only.providerToSave(configured: nil), "opencode")
    }

    func testClaudeReadyBeatsOpenCodeReady() {
        let all = choice(.ready, .ready, opencode: .ready)
        XCTAssertEqual(all.selected, .claude)
        XCTAssertEqual(all.providerToSave(configured: nil), "claude")
    }

    /// P15: installed and signed out is not ready. A ready agent wins over
    /// it. As the only installed agent it is still selected, by the shared
    /// "first installed" rule of `applyDefault` (the same for every agent),
    /// which shows its sign-in; Continue stays locked.
    func testOpenCodeSignedOutIsNotReady() throws {
        XCTAssertEqual(choice(.notInstalled, .ready, opencode: .signedOut).selected, .codex)

        let only = choice(.notInstalled, .notInstalled, opencode: .signedOut)
        XCTAssertEqual(only.tile(.opencode).status, "Installed · not signed in")
        XCTAssertEqual(only.tile(.opencode).tone, .warning)
        XCTAssertEqual(only.selected, .opencode)
        XCTAssertFalse(only.canContinue)
        XCTAssertNil(only.providerToSave(configured: nil))
        XCTAssertEqual(only.continueHint, "Continue unlocks once OpenCode is ready")
        XCTAssertEqual(
            choice(.signedOut, .notInstalled).continueHint, "Continue unlocks once Claude Code is ready",
            "the same hint as a signed-out Claude"
        )
        XCTAssertEqual(only.signInToOpen, .opencode)
        XCTAssertEqual(only.terminalCommand, "opencode auth login")
        let panel = try XCTUnwrap(only.setup)
        XCTAssertEqual(panel.title, "Sign in to OpenCode")
        XCTAssertTrue(panel.runsSignIn)
        // Its sign-in asks for a provider in the terminal before any browser.
        let line = "Pick a provider in the terminal below and sign in to it. "
            + "When it’s done, this closes and Watchtower checks again."
        XCTAssertEqual(panel.signInNote, line)
        var running = only
        running.signInStarted()
        XCTAssertEqual(running.setup?.signInNote, line)
        XCTAssertEqual(running.setup?.signInNoteWarns, false)
    }

    /// With no `login_note` in either source, the CLI's row and the bundled
    /// one, the row decodes and its sign-in reads the browser line.
    @MainActor
    func testARowWithoutALoginNoteShowsTheBrowserLine() throws {
        let saved = AgentRegistry.shared.snapshot
        addTeardownBlock { @MainActor in AgentRegistry.shared.replace(saved) }
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: AgentRegistry.bundledData) as? [String: Any])
        json["harnesses"] = try XCTUnwrap(json["harnesses"] as? [[String: Any]]).map { row in
            var row = row
            var setup = row["setup"] as? [String: Any]
            setup?["login_note"] = nil
            row["setup"] = setup
            return row
        }
        let data = try JSONSerialization.data(withJSONObject: json)
        AgentRegistry.shared.replace(try AgentRegistry.decode(data, over: nil))
        XCTAssertNotNil(AgentRegistry.shared.row("opencode"))

        let only = choice(.notInstalled, .notInstalled, opencode: .signedOut)
        XCTAssertEqual(
            only.setup?.signInNote,
            "Your browser opens to sign in. When it’s done, this closes and Watchtower checks again."
        )
    }

    /// An older CLI's OpenCode row knows no `login_note`: the app reads it over
    /// the bundled registry, so the bundled line stays.
    func testAnOlderCLIsRowKeepsTheBundledLoginNote() throws {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: AgentRegistry.bundledData) as? [String: Any])
        var older = try XCTUnwrap((json["harnesses"] as? [[String: Any]])?.first { $0["id"] as? String == "opencode" })
        var setup = try XCTUnwrap(older["setup"] as? [String: Any])
        XCTAssertNotNil(setup.removeValue(forKey: "login_note"))
        older["setup"] = setup
        json["harnesses"] = try XCTUnwrap(json["harnesses"] as? [[String: Any]]).map { row in
            row["id"] as? String == "opencode" ? older : row
        }
        let merged = try AgentRegistry.decode(try JSONSerialization.data(withJSONObject: json))
        let note = merged.rows.first { $0.id == "opencode" }?.setup.loginNote
        XCTAssertEqual(
            note,
            "Pick a provider in the terminal below and sign in to it. When it’s done, this closes and Watchtower checks again."
        )
    }

    func testOpenCodeNotInstalledNamesInstallAndSignIn() throws {
        var missing = choice(.notInstalled, .notInstalled)
        missing.pick(.opencode)
        let panel = try XCTUnwrap(missing.setup)
        XCTAssertEqual(panel.title, "Install OpenCode")
        XCTAssertEqual(panel.steps.map(\.command), ["curl -fsSL https://opencode.ai/v2/install | bash", "opencode auth login"])
        XCTAssertTrue(panel.showsManualPath)
        XCTAssertEqual(panel.docsURL, "https://opencode.ai/docs/")
        XCTAssertFalse(missing.canContinue)
    }

    func testOpenCodeTurnedOffByPolicy() {
        var forbidden = choice(.ready, .notInstalled, opencode: .forbidden)
        forbidden.pick(.opencode)
        XCTAssertEqual(forbidden.selected, .claude)
        XCTAssertFalse(forbidden.tile(.opencode).enabled)
        XCTAssertEqual(forbidden.tile(.opencode).status, "Turned off by your organization")
    }

    /// A connection test that failed for another reason than the sign-in is
    /// Check failed with a panel (its Check again button is
    /// `Setup.checkAgain`), never signed out.
    func testOpenCodeFailedTestIsCheckFailed() throws {
        let line = Choice.failureMessage(.opencode, code: "capability", error: nil)
        var failed = choice(.notInstalled, .notInstalled, opencode: .failed(line))
        XCTAssertEqual(failed.tile(.opencode).status, "Check failed")
        XCTAssertFalse(failed.canContinue)
        XCTAssertNil(failed.signInToOpen)
        let panel = try XCTUnwrap(failed.setup)
        XCTAssertEqual(panel.title, "Couldn’t check OpenCode")
        XCTAssertEqual(panel.detail, line)
        XCTAssertFalse(panel.busy)
        failed.checkStarted()
        XCTAssertEqual(failed.setup?.busy, true)
    }

    // MARK: Antigravity

    func testAgyReadyIsPickedAndSaved() {
        let only = choice(.notInstalled, .notInstalled, agy: .ready)
        XCTAssertEqual(only.selected, .agy)
        XCTAssertTrue(only.canContinue)
        XCTAssertNil(only.setup)
        XCTAssertEqual(only.tile(.agy).title, "Antigravity CLI")
        XCTAssertEqual(only.tile(.agy).status, "Ready · signed in")
        XCTAssertEqual(only.providerToSave(configured: nil), "agy")
    }

    func testClaudePreselectedWithAgyReady() {
        let all = choice(.ready, .ready, agy: .ready)
        XCTAssertEqual(all.selected, .claude)
        XCTAssertEqual(all.providerToSave(configured: nil), "claude")
    }

    func testAgySignedOutNamesItsSignIn() throws {
        let only = choice(.notInstalled, .notInstalled, agy: .signedOut)
        XCTAssertEqual(only.tile(.agy).status, "Installed · not signed in")
        XCTAssertEqual(only.signInToOpen, .agy)
        XCTAssertEqual(only.terminalCommand, "agy login")
        XCTAssertFalse(only.canContinue)
        let panel = try XCTUnwrap(only.setup)
        XCTAssertEqual(panel.title, "Sign in to Antigravity CLI")
        XCTAssertTrue(panel.runsSignIn)
    }

    func testAgyNotInstalledNamesInstallAndSignIn() throws {
        var missing = choice(.notInstalled, .notInstalled)
        missing.pick(.agy)
        let panel = try XCTUnwrap(missing.setup)
        XCTAssertEqual(panel.title, "Install Antigravity CLI")
        XCTAssertEqual(panel.steps.map(\.command), ["curl -fsSL https://antigravity.google/cli/install.sh | bash", "agy login"])
        XCTAssertTrue(panel.showsManualPath)
        XCTAssertFalse(missing.canContinue)
    }

    /// A failed check offers no sign-in and holds Continue. Which code means
    /// failed is `OnboardingAgentCheckTests`'.
    func testAgyCheckFailed() throws {
        var failed = choice(.ready, .ready, agy: .failed(Choice.failureMessage(.agy, code: "timeout", error: nil)))
        failed.pick(.agy)
        XCTAssertEqual(failed.tile(.agy).status, "Check failed")
        XCTAssertNil(failed.signInToOpen)
        XCTAssertFalse(failed.canContinue)
        XCTAssertEqual(try XCTUnwrap(failed.setup).title, "Couldn’t check Antigravity CLI")
    }

    /// `error_code: capability` (the private folder, a refused account): a
    /// neutral line naming the agent, never the CLI's own text; Continue
    /// waits until a ready agent is picked.
    func testAgyRefusedCheckBlocksContinue() throws {
        let line = Choice.failureMessage(.agy, code: "capability", error: "secret /path")
        XCTAssertEqual(line, "Antigravity CLI can’t run Watchtower’s AI on this Mac or with this account. "
            + "Pick another agent, or run it once in Terminal, then check again.")
        var refused = choice(.ready, .ready, agy: .failed(line))
        refused.pick(.agy)
        XCTAssertEqual(refused.tile(.agy).status, "Check failed")
        XCTAssertEqual(refused.setup?.detail, line)
        XCTAssertEqual(refused.setup?.runsSignIn, false)
        XCTAssertNil(refused.signInToOpen)
        XCTAssertNil(refused.terminalCommand)
        XCTAssertFalse(refused.canContinue)
        XCTAssertNil(refused.providerToSave(configured: nil))
        XCTAssertEqual(refused.continueHint, "Continue unlocks once Antigravity CLI is ready")
        for agent in [Choice.Agent.claude, .codex] {
            var other = refused
            other.pick(agent)
            XCTAssertTrue(other.canContinue, agent.rawValue)
        }
    }

    // MARK: Outdated CLI (asks #1161, #1163)

    /// `claude auth --help` of Claude Code 2.1.322.
    private let claudeAuthHelp = """
    Usage: claude auth [options] [command]

    Manage authentication

    Options:
      -h, --help        Display help for command

    Commands:
      help [command]    display help for command
      login [options]   Sign in to your Anthropic account
      logout            Log out from your Anthropic account
      status [options]  Show authentication status
    """

    /// An old Claude Code that doesn't know `auth`: its general help, exit 0.
    private let claudeGeneralHelp = """
    Usage: claude [options] [command] [prompt]

    Options:
      -p, --print       Print response and exit
      --login-hint <x>  Not a command

    Commands:
      config            Manage configuration
      mcp               Configure and manage MCP servers
      update            Check for updates and install if available
    """

    func testLoginSupportReadsTheHelpText() {
        XCTAssertTrue(Choice.Agent.claude.loginSupported(help: claudeAuthHelp))
        XCTAssertFalse(Choice.Agent.claude.loginSupported(help: claudeGeneralHelp))
        XCTAssertFalse(Choice.Agent.claude.loginSupported(help: ""))
        XCTAssertTrue(Choice.Agent.codex.loginSupported(help: "Manage login\n\nUsage: codex login [OPTIONS] [COMMAND]\n"))
        XCTAssertFalse(Choice.Agent.codex.loginSupported(help: "Usage: codex [OPTIONS] [PROMPT]\n"))
    }

    func testInstallKindFromTheResolvedPath() {
        let home = "/Users/owner"
        typealias Kind = Choice.InstallKind
        XCTAssertEqual(Kind.of(.claude, resolvedPath: "/Users/owner/.local/share/claude/versions/2.1.322", home: home), .native)
        XCTAssertEqual(Kind.of(.claude, resolvedPath: "/opt/homebrew/Caskroom/claude-code/2.1.3/claude", home: home), .homebrewCask)
        XCTAssertEqual(Kind.of(.claude, resolvedPath: "/opt/homebrew/Cellar/claude-code/2.1.3/bin/claude", home: home), .homebrewFormula)
        XCTAssertEqual(
            Kind.of(.claude, resolvedPath: "/opt/homebrew/lib/node_modules/@anthropic-ai/claude-code/cli.js", home: home), .npm
        )
        XCTAssertEqual(Kind.of(.codex, resolvedPath: "/opt/homebrew/lib/node_modules/@openai/codex/bin/codex.js", home: home), .npm)
        XCTAssertEqual(Kind.of(.codex, resolvedPath: "/opt/homebrew/Caskroom/codex/0.166.0/codex", home: home), .homebrewCask)
        XCTAssertEqual(Kind.of(.codex, resolvedPath: "/usr/local/Cellar/codex/0.30.0/bin/codex", home: home), .homebrewFormula)
        XCTAssertEqual(
            Kind.of(.codex, resolvedPath: "/Users/owner/.codex/packages/standalone/releases/0.166.0/bin/codex", home: home), .native
        )
        // A plain file in ~/.local/bin is not the script's install: unknown, no command.
        XCTAssertEqual(Kind.of(.codex, resolvedPath: "/Users/owner/.local/bin/codex", home: home), .unknown)
        XCTAssertEqual(Kind.of(.claude, resolvedPath: "/usr/local/bin/claude", home: home), .unknown)
        // The old local install is not a global npm one: `claude update`, never `npm install -g`.
        XCTAssertEqual(
            Kind.of(.claude, resolvedPath: "/Users/owner/.claude/local/node_modules/@anthropic-ai/claude-code/cli.js", home: home),
            .native
        )
    }

    func testUpdateCommandPerInstallKind() {
        XCTAssertEqual(Choice.Agent.claude.updateCommand(.native), "claude update")
        XCTAssertEqual(Choice.Agent.claude.updateCommand(.homebrewCask), "brew upgrade --cask claude-code")
        // Homebrew ships neither agent as a formula: a Cellar copy gets no command (stuck path).
        XCTAssertNil(Choice.Agent.claude.updateCommand(.homebrewFormula))
        XCTAssertEqual(Choice.Agent.claude.updateCommand(.npm), "npm install -g @anthropic-ai/claude-code@latest")
        XCTAssertEqual(Choice.Agent.codex.updateCommand(.native), "curl -fsSL https://chatgpt.com/codex/install.sh | sh")
        XCTAssertEqual(Choice.Agent.codex.updateCommand(.homebrewCask), "brew upgrade --cask codex")
        XCTAssertNil(Choice.Agent.codex.updateCommand(.homebrewFormula))
        XCTAssertEqual(Choice.Agent.codex.updateCommand(.npm), "npm install -g @openai/codex@latest")
        XCTAssertNil(Choice.Agent.claude.updateCommand(.unknown))
    }

    private func outdatedClaude(_ kind: Choice.InstallKind) -> Choice {
        var old = choice(.signedOut, .notInstalled)
        old.installs = [.claude: .init(path: "/opt/homebrew/Caskroom/claude-code/1.0.88/claude", kind: kind)]
        old.applyLoginProbe(outdated: [.claude])
        return old
    }

    func testOutdatedCLIUpdatesThenSignsIn() throws {
        var old = outdatedClaude(.homebrewCask)
        XCTAssertEqual(old.terminalCommand, "brew upgrade --cask claude-code")
        let setup = try XCTUnwrap(old.setup)
        XCTAssertEqual(setup.title, "Update Claude Code to sign in")
        XCTAssertEqual(setup.steps.map(\.command), ["brew upgrade --cask claude-code"])
        XCTAssertTrue(setup.runsSignIn)
        XCTAssertEqual(
            setup.signInNote,
            "This Claude Code is too old to sign in from here. It updates first; sign-in starts right after."
        )
        XCTAssertEqual(old.signInToOpen, .claude)
        old.signInStarted()
        old.signInEnded(exitCode: 1)
        XCTAssertEqual(old.retryLabel, "Update again")
        XCTAssertEqual(old.setup?.signInNote, "Update stopped before it finished (exit code 1).")
        XCTAssertEqual(old.setup?.steps.map(\.command), ["brew upgrade --cask claude-code"])
        old.signInStopped()
        XCTAssertEqual(old.setup?.signInNote, "Update stopped before it finished.")
        old.signInStarted()
        old.signInEnded(exitCode: 0)
        // The caller probes again: the login is there now, and it opens by itself.
        old.applyLoginProbe(outdated: [])
        XCTAssertEqual(old.terminalCommand, "'/opt/homebrew/Caskroom/claude-code/1.0.88/claude' auth login")
        XCTAssertEqual(old.signInToOpen, .claude)
        XCTAssertEqual(old.retryLabel, "Sign in again")
    }

    func testUpdateThatChangedNothingNeverLoops() throws {
        var old = outdatedClaude(.homebrewCask)
        old.signInStarted()
        old.signInEnded(exitCode: 0)
        // Another copy is first on PATH: the probe still finds no login.
        old.applyLoginProbe(outdated: [.claude])
        XCTAssertTrue(old.updateStuck(.claude))
        XCTAssertNil(old.terminalCommand)
        XCTAssertNil(old.signInToOpen)
        let setup = try XCTUnwrap(old.setup)
        XCTAssertFalse(setup.runsSignIn)
        XCTAssertTrue(setup.steps.isEmpty)
        XCTAssertTrue(setup.showsManualPath)
        XCTAssertEqual(setup.docsURL, "https://code.claude.com/docs/en/setup")
        XCTAssertTrue(setup.signInNoteWarns)
        XCTAssertEqual(
            setup.signInNote,
            "Updating didn’t change the Claude Code Watchtower uses (/opt/homebrew/Caskroom/claude-code/1.0.88/claude). "
                + "It may be installed twice. Update that copy the way you installed it, or choose another executable."
        )
    }

    func testUnknownInstallOffersNoUpdateCommand() throws {
        let old = outdatedClaude(.unknown)
        XCTAssertNil(old.terminalCommand)
        XCTAssertNil(old.signInToOpen)
        let setup = try XCTUnwrap(old.setup)
        XCTAssertFalse(setup.runsSignIn)
        XCTAssertEqual(
            setup.signInNote,
            "Watchtower can’t tell how this Claude Code was installed (/opt/homebrew/Caskroom/claude-code/1.0.88/claude). "
                + "Update it the way you installed it, then check again."
        )
    }

    func testTerminalRunsTheLocatedExecutable() {
        var signedOut = choice(.signedOut, .ready)
        signedOut.pick(.claude)
        signedOut.installs = [.claude: .init(
            path: "/Users/acme/.local/share/claude/versions/1", kind: .native, executable: "/Users/acme/.local/bin/claude"
        )]
        XCTAssertEqual(signedOut.terminalCommand, "'/Users/acme/.local/bin/claude' auth login")
        XCTAssertEqual(signedOut.setup?.steps.map(\.command), ["'/Users/acme/.local/bin/claude' auth login"])

        signedOut.installs = [.claude: .init(path: "/x", kind: .native, executable: "/Users/o'brien/bin/claude")]
        XCTAssertEqual(signedOut.terminalCommand, "'/Users/o'\\''brien/bin/claude' auth login")

        var old = choice(.signedOut, .ready)
        old.pick(.claude)
        old.installs = [.claude: .init(
            path: "/Users/acme/.local/share/claude/versions/1", kind: .native, executable: "/Users/acme/.local/bin/claude"
        )]
        old.applyLoginProbe(outdated: [.claude])
        XCTAssertEqual(old.terminalCommand, "'/Users/acme/.local/bin/claude' update")

        var codex = choice(.ready, .signedOut, configured: "codex")
        codex.installs = [.codex: .init(path: "/p/codex", kind: .npm, executable: "/opt/homebrew/bin/codex")]
        XCTAssertEqual(codex.terminalCommand, "'/opt/homebrew/bin/codex' login")
    }

    func testOtherProviderCopy() {
        XCTAssertEqual(AIModelCatalog.fallbackDisplayName("ollama"), "Ollama / Local")
        XCTAssertEqual(AIModelCatalog.fallbackDisplayName("acme-llm"), "acme-llm")
        XCTAssertEqual(Choice.otherFailureLine(code: "transport", error: nil), "Couldn’t reach it.")
        XCTAssertEqual(Choice.otherFailureLine(code: "timeout", error: "x"), "Couldn’t reach it.")
        XCTAssertEqual(Choice.otherFailureLine(code: "auth", error: nil), "It didn’t pass the check.")
        XCTAssertEqual(Choice.otherFailureLine(code: nil, error: nil), "It didn’t pass the check.")
    }
}
