import AppKit
import ChatWire
import SwiftUI
import XCTest
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Renders every `DesignShotCatalog` entry in light and dark mode (style
/// guide #719, spec §6) under `make desktop-shots`. Each shot must draw
/// something — more than one distinct colour — and lands as
/// `<dir>/<name>-light.png` and `<dir>/<name>-dark.png` in `DESKTOP_SHOTS_DIR`
/// for a by-eye before/after comparison. Nothing asserts pixels.
@MainActor
final class DesignShotsTests: XCTestCase {
    override static func tearDown() {
        MainActor.assumeIsolated { DesignShotFixtures.cleanUp() }
        super.tearDown()
    }

    /// A fixture that never finishes fails its shot within its turns, by
    /// name, instead of hanging the shots run.
    func testAFixtureThatNeverFinishesFailsInsteadOfHanging() throws {
        let gate = ShotGate()
        let shot = DesignShot(name: "never-finishes", prepare: {
            await gate.wait()
            return AnyView(EmptyView())
        }, size: NSSize(width: 10, height: 10))
        XCTAssertThrowsError(try Self.prepared(shot, turns: 1_000)) { error in
            XCTAssertEqual(String(describing: error),
                           "the fixture of shot never-finishes did not finish within 1000 run-loop turns")
        }
        Task { await gate.open() } // the waiting fixture ends with the test
    }

    /// Every background AI consent frame (#1886) has its shot.
    func testEveryBackgroundAIConsentFrameHasAShot() {
        let names = Set(BackgroundAIConsentShotFixtures.shots.map(\.name))
        for step in BackgroundAIConsentShotFixtures.Step.allCases {
            XCTAssertTrue(names.contains("ai-consent-step-\(step.rawValue)"))
        }
        for state in BackgroundAIConsentShotFixtures.Settings.allCases {
            XCTAssertTrue(names.contains("ai-consent-settings-\(state.rawValue)"))
        }
    }

    func testShotNamesAreUnique() {
        let shots = DesignShotCatalog.all
        XCTAssertFalse(shots.isEmpty, "the catalog registers no shots")
        XCTAssertEqual(Set(shots.map(\.name)).count, shots.count, "shot names are file stems and must be unique")
    }

    /// Rendering every shot costs ~100 s, so it runs only under
    /// `make desktop-shots` (which sets `DESKTOP_SHOTS_DIR`), never in the
    /// unfiltered suite (style guide spec §6).
    func testEveryShotRenders() throws {
        try renderShots(DesignShotCatalog.all)
    }

    /// The default agent's settings and Copilot's report rows alone (#3084).
    func testCopilotSettingsAndReportShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            $0.name.hasPrefix("settings-default-agent-") || $0.name.hasPrefix("analytics-copilot-")
        })
    }

    /// In Git's push question and the waiting row alone (#3778).
    func testPushRecipesShotsRender() throws {
        try renderShots(PushRecipesShotFixtures.shots)
    }

    /// The Quick Capture window alone (#3483).
    func testQuickCaptureShotsRender() throws {
        try renderShots(QuickCaptureShotFixtures.shots)
    }

    /// This Mac's load alone, against docs/design/mockups/mac-load.
    func testMacLoadShotsRender() throws {
        try renderShots(MacLoadShotFixtures.shots)
    }

    /// The Inbox's "Not set up" line alone (mockups inbox-not-set-up-line).
    func testInboxNotSetUpShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("inbox-not-set-up") })
    }

    /// The day card and its short brief alone (mockups quiet-start screen 3, short-brief).
    func testShortBriefShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            $0.name.hasPrefix("inbox-short-brief-") || $0.name.hasPrefix("inbox-day-card")
        })
    }

    /// Inbox builder A's shots alone (mockups a-01 … a-11).
    func testInboxBuilderAShotsRender() throws {
        try renderShots(InboxBuilderAShotFixtures.shots)
    }

    /// Inbox builder B's shots alone (mockups b-01 … b-04).
    func testInboxBuilderBShotsRender() throws {
        try renderShots(InboxBuilderBShotFixtures.shots)
    }

    /// The Inbox's list, card pane and "Inbox ⌄" menu (#2427, mockup §1–§3, §7).
    func testInboxListShotsRender() throws {
        try renderShots(InboxListShotFixtures.shots)
    }

    /// The Inbox's first setup alone (spec 2026-12-30-inbox-setup-mac).
    func testInboxSetupShotsRender() throws {
        try renderShots(InboxSetupShotFixtures.shots)
    }

    /// "What matters to you" in Tune alone (the same spec).
    func testInboxTuneSetupShotsRender() throws {
        try renderShots(InboxTuneSetupShotFixtures.shots)
    }

    /// Learned Rules with the Inbox section alone (the same spec, J).
    func testLearnedRulesShotsRender() throws {
        try renderShots(LearnedRulesShotFixtures.shots)
    }

    /// Jira board search and filters alone (spec 2026-12-01 §2).
    func testJiraBoardSearchShotsRender() throws {
        try renderShots(JiraBoardSearchShotFixtures.shots)
    }

    /// Chat action cards as compact rows alone (spec 2026-12-06-chat-compact-action-cards).
    func testCompactActionCardsShotsRender() throws {
        try renderShots(CompactActionCardsShotFixtures.shots)
    }

    /// The card of an artifact changed in passages and the editor's warning alone (spec 2026-12-19-chat-finish).
    func testEditedArtifactShotsRender() throws {
        try renderShots(EditedArtifactShotFixtures.shots)
    }

    /// The chat's live line and its helpers alone (spec 2026-12-19-chat-finish §6).
    func testChatHelperShotsRender() throws {
        try renderShots(ChatHelperShotFixtures.shots)
    }

    /// Modules on Home, in the menu, in Settings and in their tabs alone (mockup quiet-start-modules).
    func testModulesShotsRender() throws {
        try renderShots(ModulesShotFixtures.shots)
    }

    /// The menu's "?", its card and the help panel alone (quiet start mockup §7).
    func testScreenHelpShotsRender() throws {
        try renderShots(ScreenHelpShotFixtures.shots)
    }

    /// The hand-over sheet with its goal alone (mockup watchman-mode §3).
    func testWatchmanGoalSheetShotsRender() throws {
        try renderShots(WatchmanGoalSheetShotFixtures.shots)
    }

    /// The goal's side panel alone, against docs/design/mockups/watchman-manager.
    func testWatchmanPanelShotsRender() throws {
        try renderShots(WatchmanPanelShotFixtures.shots)
    }

    /// A blocked task, opened in the Watchman panel, alone (#1397).
    func testWatchmanBlockShotsRender() throws {
        try renderShots(WatchmanBlockShotFixtures.shots)
    }

    func testReviewerShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("branch-review-reviewer") })
    }

    func testSpecReviewShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("spec-review-") })
    }

    func testProviderFallbackShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("provider-") })
    }

    func testSessionRowReviewHoverShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("session-row-review-hover") })
    }

    func testSessionCapsShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            ["workchat-hold-caption", "settings-notifications-idle-caption"].contains($0.name)
        })
    }

    /// The Notifications rail item's states (notifications plan Task 11).
    func testNotificationsShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("notifications-") })
    }

    /// Home's shots alone (H2, Inbox redesign Task 15).
    func testHomeShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("home-") })
    }

    /// The tuning session panel's four states (spec 2026-11-28 §2.3).
    func testTuningSessionShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("tuning-session-") })
    }

    /// The journal's autofinish cards: a merge (and the owner's merge card
    /// first under Waiting for you, #3058), a task check with Undo, a target's
    /// start-cap park, an Undo that found nothing to undo; Home's merges part
    /// and a goal-less session's Journal ›.
    func testWatchmanAutofinishShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            ["watchman-journal-merge", "watchman-journal-relevance", "watchman-journal-drive-park",
             "watchman-journal-undo-nothing", "watchman-home-merges", "watchman-legacy-journal"].contains($0.name)
        })
    }

    /// The coach's pull-request states (spec 2026-11-19 §4.6).
    func testCoachRepoPRsShotsRender() throws {
        try renderShots(CoachRepoPRsShotFixtures.shots)
    }

    /// The coach v2 Accepted edits rows (#2594).
    func testCoachSignalsShotsRender() throws {
        try renderShots(CoachSignalsShotFixtures.shots)
    }

    /// The Workchat agents list and live steps spec's mockups (#2065).
    func testWorkchatAgentsMockShotsRender() throws {
        try renderShots(WorkchatAgentsMockShotFixtures.shots)
    }

    /// The Workchat polish spec's mockups (#2201).
    func testWorkchatPolishMockShotsRender() throws {
        try renderShots(WorkchatPolishMockShotFixtures.shots)
    }

    /// The agent text's highlights on the built feed (#2201 T2), beside mockup 04.
    func testWorkchatHighlightShotsRender() throws {
        try renderShots(WorkchatHighlightShotFixtures.shots)
    }

    /// The held line's caption and actions on the built bubble (#2201 T7), beside mockups 08 and 09.
    func testWorkchatHeldLineShotsRender() throws {
        try renderShots(WorkchatHeldLineShotFixtures.shots)
    }

    /// The agent-finished row as built (#2201 T4), beside mockup 05.
    func testWorkchatAgentFinishedShotsRender() throws {
        try renderShots(WorkchatAgentFinishedShotFixtures.shots)
    }

    /// The other polish states on the built pane (#2201 T8): 01–03, 06, 07, 10–12.
    func testWorkchatPolishRealShotsRender() throws {
        try renderShots(WorkchatPolishRealShotFixtures.shots)
    }

    /// A pasted image as a thumbnail in the owner's bubble (the echo and the outgoing line), a swept one as a chip.
    func testWorkchatPastedImageShotsRender() throws {
        try renderShots(WorkchatPastedImageShotFixtures.shots)
    }

    /// The same states on the built views (#2065), `workchat-agents-real-NN-…` beside each mockup.
    func testWorkchatAgentsShotsRender() throws {
        try renderShots(WorkchatAgentsShotFixtures.shots)
    }

    func testWorkchatActivityShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("workchat-activity-") })
    }

    /// The approval card's shots alone (#1822 T15): every card state, the chat's, and the older approval shots.
    func testApprovalCardShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            $0.name.hasPrefix("approval-") || $0.name.hasPrefix("inbox-b-approvals-")
                || ApprovalCardShotFixtures.comparedNames.contains($0.name)
        })
    }

    /// The connect assistant spec's mockups (#2133).
    func testConnectAssistantShotsRender() throws {
        try renderShots(ConnectAssistantShotFixtures.shots)
    }

    /// The waiting browser sign-in's mockups alone (#2132).
    func testSignInWaitShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            $0.name.hasPrefix("sign-in-wait-") && !$0.name.hasPrefix("sign-in-wait-built-")
        })
    }

    /// The same states as built (#2132 T8): the production views with a sign-in held.
    func testSignInWaitBuiltShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("sign-in-wait-built-") })
    }

    func testChatMarkdownShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("chat-markdown-") })
    }

    func testDictationShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("dictation-") })
    }

    func testClosedAsksShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("closed-asks-") })
    }

    /// An ask in a split, over the other pane (#1435).
    func testSplitDrawerShotsRender() throws {
        try renderShots(SplitDrawerShotFixtures.shots)
    }

    /// A review with questions: Send answer in Approve's place (#1260, mockups M1/M2).
    func testReviewQuestionsShotsRender() throws {
        try renderShots(ReviewQuestionsShotFixtures.shots)
    }

    /// The agent browser's panel, strip and switches (#3215, mockups webkit-agent-browser).
    func testAgentBrowserShotsRender() throws {
        try renderShots(AgentBrowserShotFixtures.shots)
    }

    /// The right panel of the Chats tab: the list, the empty list, one artifact (chat finish §9).
    func testChatArtifactsShotsRender() throws {
        try renderShots(ChatArtifactsShotFixtures.shots)
    }

    func testDatabaseKeyShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("launch-database-key-") })
    }

    /// The one-time encryption at launch: splash, notices, the key screen's
    /// R9 variants (db encryption Stage 3, mockup §1, §2, §4, §4b).
    func testDatabaseEncryptionShotsRender() throws {
        try renderShots(DatabaseEncryptionShotFixtures.shots)
    }

    /// Settings → System → Database and the Prepare to move sheet (Task 15).
    func testDatabaseSettingsShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            $0.name.hasPrefix("settings-database-") || $0.name == "prepare-sheet-cli-error"
        })
    }

    /// Home's one-time recovery phrase card (Task 15b).
    func testRecoveryPhraseHomeCardShotRenders() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name == "home-recovery-phrase-card" })
    }

    func testReportProblemShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("report-problem-") })
    }

    func testOnboardingAgentShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter {
            $0.name.hasPrefix("onboarding-agent-") || $0.name.hasPrefix("onboarding-step-live-")
        })
    }

    /// Onboarding with nothing chosen (quiet start, screen 15), and the
    /// Connect scenes that share its view.
    func testOnboardingNoGoalsShotsRender() throws {
        try renderShots(OnboardingNoGoalsShotFixtures.shots + ConnectAssistantScreenFixtures.shots)
    }

    /// The seven scenes of `docs/design/mockups/harness-opencode` alone.
    func testOpenCodeShotsRender() throws {
        try renderShots(OnboardingAgentShotFixtures.openCodeShots + HarnessSettingsShotFixtures.openCodeShots)
    }

    /// The scenes of `docs/design/mockups/harness-agy` alone.
    func testAgyShotsRender() throws {
        try renderShots(OnboardingAgentShotFixtures.agyShots + HarnessSettingsShotFixtures.agyShots
            + AgyStartPromptsShotFixtures.shots)
    }

    /// The plan limits without a token spec's mockups (#1885).
    func testPlanLimitsNoTokenShotsRender() throws {
        try renderShots(PlanLimitsNoTokenShotFixtures.shots)
    }

    /// Settings' On This Mac Only section, every state (spec 2026-12-24).
    func testLocalOnlyShotsRender() throws {
        try renderShots(LocalOnlyShotFixtures.shots)
    }

    /// The setup window of a local model and its row, every state (spec 2026-12-25).
    func testLocalModelSetupShotsRender() throws {
        try renderShots(LocalModelSetupShotFixtures.shots)
    }

    /// Settings → System → Privacy with the lines of a sample profile.
    func testOrganizationPolicyShotRenders() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name == "settings-organization-policy" })
    }

    /// What happens to ticked data without the local model, every state (same spec).
    func testLocalUnavailableShotsRender() throws {
        try renderShots(LocalUnavailableShotFixtures.shots)
    }

    /// A recording's Recap tab without a recap or chapters (same spec).
    func testRecapWaitShotsRender() throws {
        try renderShots(RecapWaitShotFixtures.shots)
    }

    /// The Slack Full / Live screens spec's mockups (#1779).
    func testBackgroundAIConsentShotsRender() throws {
        try renderShots(BackgroundAIConsentShotFixtures.shots)
    }

    func testSlackFullLiveShotsRender() throws {
        try renderShots(SlackFullLiveShotFixtures.shots)
    }

    /// A goal's sessions in the sessions panel alone (mockup watchman-sub-sessions, 1a–1d).
    func testGoalFoldShotsRender() throws {
        try renderShots(GoalFoldShotFixtures.shots)
    }

    /// The strip's line to the session that shows the goal (mockup watchman-sub-sessions, 2a–2c).
    func testWithWatchmanLineShotsRender() throws {
        try renderShots(WithWatchmanLineShotFixtures.shots)
    }

    /// The Watchman spec's mockups (#1824).
    func testWatchmanShotsRender() throws {
        try renderShots(WatchmanShotFixtures.shots)
    }

    /// Connections → Slack: the `slack-fl-pane-*` shots draw the real Slack
    /// mode section (`SlackModeSection`, screens spec §1), and its chip and
    /// summary say what the approved mockup said for the same frame.
    func testSlackModePaneShotsRender() throws {
        typealias Copy = SlackFullLiveMockCopy
        let expected: [SlackFullLiveShotFixtures.Pane: (String, String)] = [
            .full: (Copy.chipFull, Copy.summaryFull),
            .fullLive: (Copy.chipFullLive, Copy.summaryFullLive),
            .checking: (Copy.chipFullLive, Copy.summaryFullLive),
            .probeFailed: (Copy.chipFullLive, Copy.summaryFullLive),
            .live: (Copy.chipLive, Copy.summaryLive),
            .liveProblems: (Copy.chipLive, Copy.summaryLive),
            .off: (Copy.chipOff, Copy.summaryOff),
            .sharedApp: (Copy.chipShared, Copy.summaryShared)
        ]
        for (pane, copy) in expected {
            let presentation = SlackPaneModeFixture.presentation(pane)
            XCTAssertEqual(presentation.chip, copy.0, pane.rawValue)
            XCTAssertEqual(presentation.summary, copy.1, pane.rawValue)
        }
        XCTAssertEqual(SlackPaneModeFixture.presentation(.probeFailed).problem, Copy.probeFailed)
        XCTAssertEqual(SlackPaneModeFixture.presentation(.readFailed).problem, Copy.readFailed)
        XCTAssertEqual(SlackPaneModeFixture.presentation(.live).liveRows.map(\.status),
                       [Copy.liveNotConnected, Copy.liveOnTeamID])
        XCTAssertEqual(SlackPaneModeFixture.presentation(.fullLive).liveRows.map(\.age),
                       [Copy.checked5H, Copy.checked5H])
        try renderShots(SlackFullLiveShotFixtures.shots.filter { $0.name.hasPrefix("slack-fl-pane-") })
    }

    /// `needsFullSlack` (screens spec §2): the Digests, Catch-Up and
    /// Statistics shots draw the real `FeatureEmptyState`, the Home shot the
    /// real Getting ready row; their strings are the approved mockups'.
    func testSlackNeedsFullShotsRender() throws {
        typealias Copy = SlackFullLiveMockCopy
        XCTAssertEqual(FeatureReadiness.line(.needsFullSlack), Copy.needsFullLine)
        XCTAssertEqual(ReadinessSource.fullSlack.actionTitle, Copy.needsFullAction)
        XCTAssertEqual(SlackPaneModeFixture.presentation(.live).knowledgeNote, Copy.knowledgeNote)
        try renderShots(SlackFullLiveShotFixtures.shots.filter { $0.name.hasPrefix("slack-fl-needs-full-") })
    }

    /// The unified chat's new states and baselines (#1822 T0).
    /// The composer's shots and the existing shots that hold a composer (#1822 T13).
    func testComposerShotsRender() throws {
        let parts = [
            "composer-", "chat-daemon-", "other-provider", "chat-composer-ollama-capabilities", "workchat-hold-caption",
            "spec-review-thread-replying", "chat-project-page-", "embedded-chat-", "chat-remote-turn-live"
        ]
        try renderShots(DesignShotCatalog.all.filter { shot in parts.contains { shot.name.contains($0) } })
    }

    /// The routing pill, the fallback card and every shot that holds them, for the before/after comparison of the
    /// pill's move into ChatUI (#1822 T17).
    func testRoutingShotsRender() throws {
        let parts = ["routing-", "provider-chat-", "provider-fallback-", "chat-composer-ollama-capabilities", "composer-main-"]
        try renderShots(DesignShotCatalog.all.filter { shot in parts.contains { shot.name.hasPrefix($0) } }
            + ProviderFallbackShotFixtures.historicalActualShots)
    }

    func testUnifiedChatShotsRender() throws {
        try renderShots(UnifiedChatShotFixtures.shots)
    }

    /// The Chats panel's rows (final review I5), for the before/after comparison with the pre-umbrella row.
    func testChatSidebarShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("chat-sidebar-") })
    }

    /// Every main-chat shot (`chat-*`), for the before/after comparison of the
    /// chat's move onto the engine (#1822 T8).
    func testChatShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("chat-") })
    }

    /// The adaptive Slack sync plan's Statistics mockups (#1709).
    func testSlackAdaptiveSyncShotsRender() throws {
        try renderShots(SlackAdaptiveSyncShotFixtures.shots)
    }

    /// The session's Spec review state mockups (board #1945).
    func testSpecReviewStateShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("session-state-spec-review") })
    }

    /// The multi-folder workbench spec's mockups (#2003).
    func testMultiFolderShotsRender() throws {
        try renderShots(MultiFolderShotFixtures.shots)
    }

    /// The workbench terminal session's states (spec 2026-11-27).
    func testWorkbenchShellShotsRender() throws {
        try renderShots(WorkbenchShellShotFixtures.shots)
    }

    /// The workbench FILES tree's states (#2017).
    func testFilesSectionShotsRender() throws {
        try renderShots(FilesSectionShotFixtures.shots)
    }

    /// The Software Update window, required update included (#2096).
    func testSoftwareUpdateShotsRender() throws {
        try renderShots(SoftwareUpdateShotFixtures.shots)
    }

    /// The Slack Developer Policy hygiene spec's mockups (#1769).
    func testSlackPolicyShotsRender() throws {
        try renderShots(SlackPolicyShotFixtures.shots)
    }

    /// The Watchman tuning spec's mockups (#2134).
    func testWatchmanTuningShotsRender() throws {
        try renderShots(WatchmanTuningShotFixtures.shots)
    }

    /// The "Not clear?" on an ask spec's mockups (#2355).
    func testAskExplainShotsRender() throws {
        try renderShots(AskExplainMockShotFixtures.shots)
    }

    /// "Not clear?" on each item of an ask, design only (#2412).
    func testAskExplainItemsShotsRender() throws {
        try renderShots(AskExplainItemsMockShotFixtures.shots)
    }

    /// The session decisions journal, design only (#2640).
    func testSessionDecisionsShotsRender() throws {
        try renderShots(SessionDecisionsMockShotFixtures.shots)
    }

    /// The same list as built (#2640 T6), on the mockups' rows.
    func testSessionDecisionsBuiltShotsRender() throws {
        try renderShots(SessionDecisionsBuiltShotFixtures.shots)
    }

    /// The same states from the built views (#2412): an entry on each
    /// question and step, each item's chat with its card, plus the question
    /// view scrolled to question 3, that question's chat opened and closed
    /// over it: the scroll survives the chat.
    func testAskExplainBuiltShotsRender() throws {
        try renderShots(AskExplainBuiltShotFixtures.shots)
        let outputDir = try shotsDir()
        for (suffix, name) in [("light", NSAppearance.Name.aqua), ("dark", .darkAqua)] {
            let shot = try AskExplainBuiltShotFixtures.backScrolled(try XCTUnwrap(NSAppearance(named: name)))
            XCTAssertEqual(shot.offset, shot.bottom, accuracy: 1,
                           "the question view lost its bottom scroll across the chat (\(suffix))")
            try shot.png.write(to: outputDir.appendingPathComponent("ask-explain-built-back-scrolled-\(suffix).png"))
        }
    }

    /// The company setup screens spec's mockups (#1887).
    func testCompanySetupShotsRender() throws {
        try renderShots(CompanySetupShotFixtures.shots)
    }

    /// Invite colleagues (#2184): its page, the cards that open it, and
    /// Publish's invitation block.
    func testCompanyInviteShotsRender() throws {
        let touched: Set<String> = ["company-wizard-publish-done", "company-wizard-publish-done-narrow",
                                    "company-overview-companies", "company-overview-companies-narrow",
                                    "company-overview-mdm", "company-overview-relogin"]
        try renderShots(CompanyInviteShots.shots + CompanySetupShotFixtures.shots.filter { touched.contains($0.name) })
    }

    /// The hints for joining a company (#2510): the empty zone's line and
    /// the code field's caption.
    func testCompanyJoinHintShotsRender() throws {
        let hints: Set<String> = ["company-overview-empty", "company-overview-empty-narrow", "company-overview-codeOpen",
                                  "company-overview-codeOpen-narrow", "company-overview-codePaste"]
        try renderShots(CompanySetupShotFixtures.shots.filter { hints.contains($0.name) })
    }

    /// Where an automation's recipe is: the card, the deleted card and the list (#3778).
    func testAutomationGitShotsRender() throws {
        try renderShots(AutomationShotFixtures.gitShots)
    }

    /// The automation key launcher's shots alone (#2683 T6).
    func testKeyLauncherShotsRender() throws {
        try renderShots(KeyLauncherShotFixtures.shots)
    }

    /// The automation start form panel's states (#2683 T5).
    func testStartFormShotsRender() throws {
        try renderShots(StartFormShotFixtures.shots)
    }

    /// The session's Watchman view (#2732): chat, Progress, goal reached.
    func testWatchmanSessionShotsRender() throws {
        try renderShots(WatchmanSessionShotFixtures.shots)
    }

    /// The journal after the owner wrote in a session (#1509): a merge his line stopped, and words Watchman could not read.
    func testWatchmanOwnerLineShotsRender() throws {
        let names: Set<String> = ["watchman-journal-owner-wrote", "watchman-journal-unread"]
        try renderShots(WatchmanShotFixtures.shots.filter { names.contains($0.name) })
    }

    /// The Targets tab's Move to… sheet (spec 2026-12-20).
    func testTargetMoveSheetShotsRender() throws {
        try renderShots(TargetMoveSheetShotFixtures.shots)
    }

    /// The New Target sheet and a target's Details with Brainstorm, and the brainstorm chat (quiet start, part 3).
    func testNewTargetShotsRender() throws {
        try renderShots(NewTargetShotFixtures.shots)
    }

    /// Needs approval's Approve all header (spec 2026-12-20).
    func testApprovalGroupHeaderShotsRender() throws {
        try renderShots(ApprovalGroupHeaderShotFixtures.shots)
    }

    /// `DESKTOP_SHOTS_DIR`, made; the test is skipped without it.
    private func shotsDir() throws -> URL {
        guard let outputDir = ProcessInfo.processInfo.environment["DESKTOP_SHOTS_DIR"]
            .flatMap({ $0.isEmpty ? nil : URL(fileURLWithPath: $0, isDirectory: true) })
        else {
            throw XCTSkip("DESKTOP_SHOTS_DIR is not set; run `make desktop-shots`")
        }
        try FileManager.default.createDirectory(at: outputDir, withIntermediateDirectories: true)
        return outputDir
    }

    private func renderShots(_ shots: [DesignShot]) throws {
        let outputDir = try shotsDir()
        for shot in shots {
            let view = try Self.prepared(shot)
            // A zero height means "as tall as the content".
            var size = shot.size
            if size.height <= 0 {
                size.height = ViewRenderProbe.fittingHeight(view, width: size.width)
            }
            let probe = ViewRenderProbe(size: size)
            for (suffix, name) in [("light", NSAppearance.Name.aqua), ("dark", .darkAqua)] {
                let appearance = try XCTUnwrap(NSAppearance(named: name))
                let data = try probe.png(view, appearance)
                let bitmap = try XCTUnwrap(NSBitmapImageRep(data: data))
                XCTAssertGreaterThan(Self.distinctColours(bitmap, limit: 2), 1, "\(shot.name)-\(suffix) is blank")
                try data.write(to: outputDir.appendingPathComponent("\(shot.name)-\(suffix).png"))
            }
        }
    }

    /// The most run-loop turns a shot's fixture may take (each a pass that
    /// never waits, `before: .distantPast`): far above the slowest Inbox
    /// fixture, and a count, never a clock.
    static let preparationTurns = 50_000_000

    /// A fixture that did not finish within its turns.
    struct UnfinishedFixture: Error, CustomStringConvertible {
        let shot: String
        let turns: Int
        var description: String { "the fixture of shot \(shot) did not finish within \(turns) run-loop turns" }
    }

    /// The shot's view: built at once, or its fixture's async work run to
    /// its end first (an Inbox shot lists Go's feed). The main run loop turns
    /// without waiting, at most `turns` times: a fixture that never finishes
    /// fails its shot, naming it, instead of hanging the run. A test method
    /// runs outside the main actor's executor, so the fixture's main-actor
    /// work drains on these turns.
    static func prepared(_ shot: DesignShot, turns: Int = preparationTurns) throws -> AnyView {
        if let make = shot.make { return make() }
        final class Box { var result: Result<AnyView, Error>? }
        let box = Box()
        Task { @MainActor in
            do { box.result = .success(try await shot.prepare()) } catch { box.result = .failure(error) }
        }
        var left = turns
        while box.result == nil, left > 0 {
            RunLoop.main.run(mode: .default, before: .distantPast)
            left -= 1
        }
        guard let result = box.result else { throw UnfinishedFixture(shot: shot.name, turns: turns) }
        return try result.get()
    }

    /// Distinct raw RGBA values in `bitmap`, counting up to `limit` only.
    private static func distinctColours(_ bitmap: NSBitmapImageRep, limit: Int) -> Int {
        guard let data = bitmap.bitmapData else { return 0 }
        let bytesPerPixel = bitmap.bitsPerPixel / 8
        var seen = Set<UInt32>()
        for y in 0..<bitmap.pixelsHigh {
            let row = data + y * bitmap.bytesPerRow
            for x in 0..<bitmap.pixelsWide {
                let pixel = row + x * bytesPerPixel
                let value = UInt32(pixel[0]) << 24 | UInt32(pixel[1]) << 16 | UInt32(pixel[2]) << 8 | UInt32(pixel[3])
                seen.insert(value)
                if seen.count >= limit { return seen.count }
            }
        }
        return seen.count
    }
}

extension DesignShotsTests {
    func testRuntimeFallbackChatShotsRender() throws {
        try renderShots(ProviderFallbackShotFixtures.runtimeShots)
    }
}

extension DesignShotsTests {
    func testHistoricalActualOnlyShotsRender() throws {
        try renderShots(ProviderFallbackShotFixtures.historicalActualShots)
    }
}

extension DesignShotsTests {
    func testRuntimeProviderApplyShotsRender() async throws {
        for provider in ["claude", "codex"] {
            for state in ["applying", "failed", "applied"] {
                let bytes = Data("""
                    {"preferred_provider":"\(provider)","enabled":true,"revision":"fixture-revision",
                     "saved_version":"fixture-file","providers":[],
                     "application":{"identity":"fixture-run","revision":"fixture-revision",
                     "saved_version":"fixture-file","preferred_provider":"\(provider)"}}
                    """.utf8)
                let model = ProviderRoutingApplication(attempts: 1, read: {
                    if state == "failed" { throw CocoaError(.fileReadNoPermission) }
                    return try ChatRoutingStatus.parse(bytes)
                }, pause: {})
                model.saved()
                if state != "applying" { await model.applyLatest() }
                let shot = DesignShot(name: "provider-apply-\(state)-\(provider)-narrow",
                                      size: CGSize(width: 360, height: 0)) {
                    AnyView(ProviderRoutingApplicationStatus(model: model) {}
                        .padding(.vertical, Spacing.large).background(Color(nsColor: .windowBackgroundColor)))
                }
                try renderShots([shot])
            }
        }
    }
}

extension DesignShotsTests {
    func testRuntimeProviderSettingsShotsRender() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        // The Go-written rows: the reserve and saved-limits sections read them.
        let catalog = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        for provider in ["claude", "codex"] {
            let other = provider == "claude" ? "codex" : "claude"
            for (name, metadata) in [("unverified", ProviderConnection.Metadata.notVerified),
                                     ("notInstalled", .missingCLI), ("signInRequired", .missingSignIn), ("networkError", .networkError)] {
                let connection = ProviderConnection(catalog: catalog) { _ in metadata }
                let path = directory.appendingPathComponent("\(provider)-\(name).yaml").path
                let yaml = """
                ai:
                  provider: \(provider)
                  fallback: {enabled: false, provider: \(other)}
                  providers:
                    \(provider): {models: {light: sample-light, strong: sample-strong}}
                    \(other): {models: {light: reserve-light, strong: reserve-strong}}
                """
                try yaml.write(toFile: path, atomically: true, encoding: .utf8)
                let config = ConfigService(configPath: path, connection: connection, catalog: catalog)
                await connection.check(.init(provider: other, model: "reserve-strong", path: "", configPath: path), policy: .none)
                for narrow in [false, true] {
                    let shot = DesignShot(name: "provider-settings-\(name)-\(provider)\(narrow ? "-narrow" : "")",
                                          size: CGSize(width: narrow ? 360 : 640, height: 0)) {
                        AnyView(ProviderSettings(config: config, catalog: catalog, policy: .none)
                            .padding(Spacing.page).detailBackground())
                    }
                    try renderShots([shot])
                }
            }
        }
    }
}

extension DesignShotsTests {
    /// The big-branch review frames only (board #1025), for iterating on them.
    func testBigBranchReviewShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("big-branch-") })
    }
}

/// A wait a test opens (the never-finishing fixture's).
private actor ShotGate {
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

extension DesignShotsTests {
    /// The Clean Up screen's states only (#1107, leftovers #2404).
    func testCleanupShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("workbench-cleanup-") })
    }

    /// The launch screens and Home only: the host screens of db encryption Stage 2's mockups (#1277).
    func testLaunchShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("launch-") || $0.name == "home-wide" })
    }

    /// The auto-cleanup states only (board #1716), for iterating on them.
    func testAutoCleanupShotsRender() throws {
        try renderShots(DesignShotCatalog.all.filter { $0.name.hasPrefix("auto-cleanup-") })
    }

    /// The first workbench's explanation (quiet start, screen 5): as it opens,
    /// from Watchman's Try, and after a create that failed.
    func testFirstWorkbenchShotsRender() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let app = AppState.isolated()
        let store = ModuleStateStore(
            manager: app.featureManager,
            environment: ModuleStateStore.Environment(
                featuresRead: { true }, sourcesRead: { true }, inputs: { ReadinessInputs(now: Date()) },
                policy: { .none }, turnOn: { _ in nil }, restart: {}, open: { _, _ in }))
        store.start(pool: pool)
        await store.outputsChanged([])
        var shots: [DesignShot] = []
        for state in ["empty", "watchman", "failed"] {
            let defaults = try XCTUnwrap(UserDefaults(suiteName: "first-workbench-\(UUID().uuidString)"))
            let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
            await vm.reload()
            if state == "watchman" { vm.showFirstWorkbenchExplanation(forWatchman: true) }
            if state == "failed" { vm.errorMessage = "Could not create the workbench: permission denied: /Users/owner/acme" }
            shots.append(DesignShot(name: "first-workbench-\(state)", size: NSSize(width: 760, height: 420)) {
                AnyView(FirstWorkbenchView(vm: vm, modules: store) {}.detailBackground())
            })
        }
        try renderShots(shots)
    }
}
