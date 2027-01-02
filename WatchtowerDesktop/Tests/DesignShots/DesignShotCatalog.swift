import AppKit
import ChatWire
import GRDB
import SwiftUI
import XCTest
@testable import DesignKitCatalog
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// One rendered shot of the Desktop design kit's reference screens (style
/// guide #719, spec §6): `name` is the PNG's file stem, `size` the fixed
/// frame it is rendered at, `make` builds the view on fixed sample data.
struct DesignShot {
    let name: String
    let size: NSSize
    /// The view, built at once; nil for a shot whose fixture awaits its state.
    let make: (@MainActor () -> AnyView)?
    /// The view, its fixture's async work awaited first (an Inbox shot lists
    /// Go's feed through the fake tower): no run-loop spin, no deadline.
    let prepare: @MainActor () async throws -> AnyView

    init(name: String, size: NSSize, make: @escaping @MainActor () -> AnyView) {
        self.name = name
        self.size = size
        self.make = make
        prepare = { make() }
    }

    /// `prepare` comes before `size` so a trailing closure always means `make`.
    init(name: String, prepare: @escaping @MainActor () async throws -> AnyView, size: NSSize) {
        self.name = name
        self.size = size
        make = nil
        self.prepare = prepare
    }
}

/// Every shot `make desktop-shots` renders (`DesignShotsTests`). The kit's
/// promotion steps compare these before and after a move; every new screen
/// appends its own shot here. Sample data is `acme` / `example.com` only.
/// Each shot paints the surface its view sits on in the app (the detail
/// backdrop, or the window colour for the buttons), so dark mode is not
/// rendered over a transparent, white-looking page.
enum DesignShotCatalog {
    @MainActor static var all: [DesignShot] {
        PlansShotFixtures.shots + WorktreeCleanupShotFixtures.shots + AgentBrowserShotFixtures.shots + [
            DesignShot(name: "workbench-header", size: NSSize(width: 760, height: 44)) {
                AnyView(DesignShotFixtures.workbenchHeader().padding(8).shotFrame().detailBackground())
            },
            // The pane chrome the Workbench and the Inbox share (#2427), each piece alone.
            DesignShot(name: "kit-pane-header", size: NSSize(width: 640, height: 48)) {
                AnyView(PaneChromeSample.header().shotFrame().detailBackground())
            },
            DesignShot(name: "kit-pane-strip", size: NSSize(width: 640, height: 34)) {
                AnyView(PaneChromeSample.strip().shotFrame().detailBackground())
            },
            DesignShot(name: "workbench-board-cards", size: NSSize(width: 480, height: 280)) {
                AnyView(DesignShotFixtures.boardCards().padding(12).shotFrame().detailBackground())
            },
            DesignShot(name: "project-setup-board-columns", size: NSSize(width: 720, height: 360)) {
                AnyView(BoardColumnsShotFixtures.kanbanColumns().shotFrame().detailBackground())
            },
            DesignShot(name: "workbench-new-task", size: NSSize(width: 620, height: 240)) {
                AnyView(DesignShotFixtures.newTask().shotFrame().panelBackground())
            },
            DesignShot(name: "workbench-panel-parts", size: NSSize(width: 440, height: 120)) {
                AnyView(DesignShotFixtures.panelParts().padding(12).shotFrame().detailBackground())
            },
            DesignShot(name: "sessions-panel", size: NSSize(width: 300, height: 140)) {
                AnyView(DesignShotFixtures.sessionsPanel())
            },
            // U6 (spec 2026-11-05 §3.5): Working beside Working · not watched.
            DesignShot(name: "session-state-not-watched", size: NSSize(width: 320, height: 0)) {
                DesignShotFixtures.sessionNotWatched()
            },
            DesignShot(name: "session-drag-preview", size: NSSize(width: 300, height: 140)) {
                DesignShotFixtures.sessionDragPreview(width: 276, busy: false)
            },
            DesignShot(name: "session-drag-preview-narrow-busy", size: NSSize(width: 190, height: 140)) {
                DesignShotFixtures.sessionDragPreview(width: 166, busy: true)
            },
            DesignShot(name: "session-rows-title", size: NSSize(width: 300, height: 0)) {
                DesignShotFixtures.sessionRowsTitle(width: 276)
            },
            DesignShot(name: "session-rows-title-narrow", size: NSSize(width: 214, height: 0)) {
                DesignShotFixtures.sessionRowsTitle(width: 190)
            },
            // Board #1475: a hovered Ready-to-check row stays inside the panel.
            DesignShot(name: "session-row-review-hover", prepare: {
                try DesignShotFixtures.sessionRowReviewHover(width: 220)
            }, size: NSSize(width: 244, height: 0)),
            DesignShot(name: "session-row-review-hover-narrow", prepare: {
                try DesignShotFixtures.sessionRowReviewHover(width: 183)
            }, size: NSSize(width: 207, height: 0)),
            // #2850 Task 10 (spec P1): a kind no registry row has, as "unknown agent gemini".
            DesignShot(name: "session-row-unknown-agent", size: NSSize(width: 300, height: 0)) {
                UnknownAgentShotFixtures.sessionRows(width: 276)
            },
            // Board #1945: Spec review beside Working, Ready for review, Idle.
            DesignShot(name: "session-state-spec-review", size: NSSize(width: 300, height: 0)) {
                SpecReviewStateShotFixtures.rows(width: 276)
            },
            DesignShot(name: "session-state-spec-review-narrow", size: NSSize(width: 214, height: 0)) {
                SpecReviewStateShotFixtures.rows(width: 190)
            },
            DesignShot(name: "chat-rows", size: NSSize(width: 560, height: 280)) {
                AnyView(DesignShotFixtures.chatRows().padding(12).shotFrame().detailBackground())
            },
            // #1170 Task 12, mockup §8: a press through the tower on another screen.
            DesignShot(name: "ideas-row-states", size: NSSize(width: 620, height: 0)) {
                AnyView(DesignShotFixtures.ideasRowStates().shotFrame())
            },
            DesignShot(name: "chat-knowledge-marks", size: NSSize(width: 560, height: 260)) {
                AnyView(DesignShotFixtures.chatKnowledgeMarks().padding(12).shotFrame().detailBackground())
            },
            // Native text runs (§5b): finished and streaming must match.
            DesignShot(name: "chat-markdown-finished", size: NSSize(width: 784, height: 0)) {
                AnyView(ChatMarkdownShotFixtures.finished(width: 760).shotFrame().detailBackground())
            },
            DesignShot(name: "chat-markdown-streaming", size: NSSize(width: 784, height: 0)) {
                AnyView(ChatMarkdownShotFixtures.streaming(width: 760).shotFrame().detailBackground())
            },
            DesignShot(name: "chat-markdown-finished-narrow", size: NSSize(width: 344, height: 0)) {
                AnyView(ChatMarkdownShotFixtures.finished(width: 320).shotFrame().detailBackground())
            },
            DesignShot(name: "chat-markdown-streaming-narrow", size: NSSize(width: 344, height: 0)) {
                AnyView(ChatMarkdownShotFixtures.streaming(width: 320).shotFrame().detailBackground())
            },
            // A table wider than the column wraps its long column (ask #1197).
            DesignShot(name: "chat-markdown-wide-table-finished", size: NSSize(width: 544, height: 0)) {
                AnyView(ChatMarkdownShotFixtures.finished(width: 520, text: ChatMarkdownShotFixtures.wideTable)
                    .shotFrame()
                    .detailBackground())
            },
            DesignShot(name: "chat-markdown-wide-table-streaming", size: NSSize(width: 544, height: 0)) {
                AnyView(ChatMarkdownShotFixtures.streaming(width: 520, text: ChatMarkdownShotFixtures.wideTable)
                    .shotFrame()
                    .detailBackground())
            },
            DesignShot(name: "chat-composer-ollama-capabilities", size: NSSize(width: 620, height: 0)) {
                AnyView(ProviderCapabilitiesShotFixtures.ollamaComposer().shotFrame().detailBackground())
            },
            DesignShot(name: "workchat-hold-caption", size: NSSize(width: 560, height: 0)) {
                AnyView(SessionCapsShotFixtures.workchatHoldCaption().shotFrame().detailBackground())
            },
            DesignShot(name: "settings-notifications-idle-caption", prepare: {
                AnyView(await SessionCapsShotFixtures.notificationSettings().shotFrame().detailBackground())
            }, size: NSSize(width: 620, height: 300)),
            DesignShot(name: "workchat-activity-busy", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .busy, narrow: false, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-narrow", size: NSSize(width: 340, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .busy, narrow: true, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-agents-open", size: NSSize(width: 720, height: 480)) {
                AnyView(WorkchatLiveProposalShot(model: .busy, narrow: false, agentsOpen: true))
            },
            DesignShot(name: "workchat-activity-overflow", size: NSSize(width: 720, height: 480)) {
                AnyView(WorkchatLiveProposalShot(model: .overflow, narrow: false, agentsOpen: true))
            },
            DesignShot(name: "workchat-activity-empty", size: NSSize(width: 720, height: 300)) {
                AnyView(WorkchatLiveProposalShot(model: .empty, narrow: false, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-loading", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .loading, narrow: false, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-thinking", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .thinking, narrow: false, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-error", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .error, narrow: false, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-stale", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .stale, narrow: false, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-agents-unknown", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .unknownAgents, narrow: false, agentsOpen: false))
            },
            DesignShot(name: "workchat-activity-actual-busy", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .busy, narrow: false, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-narrow", size: NSSize(width: 340, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .busy, narrow: true, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-agents-open", size: NSSize(width: 720, height: 480)) {
                AnyView(WorkchatLiveProposalShot(model: .busy, narrow: false, agentsOpen: true, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-overflow", size: NSSize(width: 720, height: 480)) {
                AnyView(WorkchatLiveProposalShot(model: .overflow, narrow: false, agentsOpen: true, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-empty", size: NSSize(width: 720, height: 300)) {
                AnyView(WorkchatLiveProposalShot(model: .empty, narrow: false, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-loading", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .loading, narrow: false, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-thinking", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .thinking, narrow: false, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-error", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .error, narrow: false, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-stale", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .stale, narrow: false, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-activity-actual-agents-unknown", size: NSSize(width: 720, height: 400)) {
                AnyView(WorkchatLiveProposalShot(model: .unknownAgents, narrow: false, agentsOpen: false, usesLiveImplementation: true))
            },
            DesignShot(name: "workchat-live-line", size: NSSize(width: 560, height: 120)) {
                AnyView(DesignShotFixtures.workchatLiveLine().padding(12).shotFrame().detailBackground())
            },
            DesignShot(name: "calendar-rows", size: NSSize(width: 480, height: 200)) {
                AnyView(DesignShotFixtures.calendarRows().padding(12).shotFrame().detailBackground())
            },
            DesignShot(name: "buttons", size: NSSize(width: 460, height: 64)) {
                AnyView(DesignShotFixtures.buttons().padding(12).shotFrame().panelBackground())
            },
            // The chat project page (spec 2026-10-26 §7): the cards beside
            // the chats from 900 pt of content, below them under it.
            DesignShot(name: "chat-project-page-wide", size: NSSize(width: 1100, height: 720)) {
                ProjectPageShotFixtures.page()
            },
            DesignShot(name: "chat-project-page-narrow", size: NSSize(width: 640, height: 1000)) {
                ProjectPageShotFixtures.page()
            },
            DesignShot(name: "chat-project-page-empty", size: NSSize(width: 1100, height: 520)) {
                ProjectPageShotFixtures.page(empty: true)
            },
            // Home with switches (#1198), each shot against its mockup PNG in
            // docs/design/mockups/home-switches/. The defaults, two columns at
            // 3 : 2 with the Learn block (weekday.png); one column below 900 pt
            // (state-narrow.png).
            DesignShot(name: "home-wide", size: NSSize(width: 1440, height: 1183)) {
                HomeShotFixtures.home(learn: LearnShotFixtures.selection())
            },
            DesignShot(name: "home-narrow", size: NSSize(width: 820, height: 2024)) {
                HomeShotFixtures.home(learn: LearnShotFixtures.selection())
            },
            // Nothing waits at all: one line (state-all-clear.png).
            DesignShot(name: "home-waiting-empty", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(inbox: .empty)
            },
            // Nothing New waits: the all-clear, then the older hint (state-all-clear-with-older.png).
            DesignShot(name: "home-waiting-all-clear", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(inbox: .allClear)
            },
            // Older: the lead line, oldest first, amber ages, Review only.
            DesignShot(name: "home-waiting-older", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(waitingView: .older)
            },
            // Older's Dismiss (Home switches, Task 8): the button, the run's
            // progress, a partial failure and a failed fresh read.
            DesignShot(name: "home-dismiss-button", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(waitingView: .older)
            },
            // No confirm shot: the system draws the confirmation dialog, which
            // ImageRenderer never renders; HomeViewTests.testDismissConfirmationText pins its title and button.
            DesignShot(name: "home-dismiss-progress", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(waitingView: .older, dismiss: HomeDismissState(progressDone: 40, progressOf: 85))
            },
            DesignShot(name: "home-dismiss-partial", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(
                    waitingView: .older,
                    dismiss: HomeDismissState(resultLine: "Dismissed 80 of 85. 5 couldn't be dismissed."))
            },
            DesignShot(name: "home-dismiss-read-failed", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(waitingView: .older, dismiss: HomeDismissState(readFailed: true))
            },
            // Older with nothing older than 7 days.
            DesignShot(name: "home-waiting-older-empty", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(inbox: .manyNew, waitingView: .older)
            },
            // D15: Workbench hidden, Waiting fills Day's floor with rows.
            DesignShot(name: "home-waiting-fills-day", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(inbox: .manyNew, workbenchHidden: true)
            },
            // The Inbox read failed: said with Retry, never the all-clear;
            // Brief of the day says the same for its part.
            DesignShot(name: "home-waiting-read-failed", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(inbox: .readFailed, brief: .readFailed)
            },
            // Before today's brief: the all-day line, the timeline, "Brief at
            // 8:00 AM" in Urgent's place, no Whole brief (state-day-before-brief.png).
            DesignShot(name: "home-day-before-brief", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(inbox: .allClear, brief: .before, dayShot: .beforeBrief)
            },
            // The day of the fresh start: "Next brief tomorrow at 8:00 AM" in the same place.
            DesignShot(name: "home-day-next-brief", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(inbox: .allClear, brief: .madeAndGone, dayShot: .beforeBrief)
            },
            // A day without meetings: "No meetings", then the next meeting (state-day-no-meetings.png).
            DesignShot(name: "home-day-no-meetings", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(dayShot: .noMeetings)
            },
            // The calendar and brief reads failed: the line and Retry, never an empty day; the
            // failed calendar read lists no event (state-day-failed.png).
            DesignShot(name: "home-day-failed", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(brief: .readFailed, dayShot: .failed)
            },
            // The asks read failed: the line and Retry over the live session (state-workbench-failed.png).
            DesignShot(name: "home-workbench-failed", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(workbenchFailed: true)
            },
            // Day on Tomorrow and on Week (Home switches, Task 9).
            DesignShot(name: "home-day-tomorrow", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(dayView: .tomorrow)
            },
            DesignShot(name: "home-day-week", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(dayView: .week)
            },
            // Week with Thursday expanded, the block alone at its content's height.
            DesignShot(name: "home-day-week-expanded", size: NSSize(width: 440, height: 0)) {
                AnyView(HomeShotFixtures.dayWeekExpanded().shotFrame().detailBackground())
            },
            // Watchman off: its tile is the Turn On empty state.
            DesignShot(name: "home-watchman-off", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(watchman: .off)
            },
            // Watchman on a quiet night, and a failed read (C11): never the quiet line.
            DesignShot(name: "home-watchman-quiet", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(watchman: .quiet)
            },
            DesignShot(name: "home-watchman-failed", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(watchman: .failed)
            },
            // Numbers on Week (Home switches, Task 12); home-wide shows Today.
            DesignShot(name: "home-numbers-week", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(numbersView: .week)
            },
            // Zeros show as 0; a field whose read failed shows "—" (state-numbers-zero-and-failed.png).
            DesignShot(name: "home-numbers-zero", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(numbers: .zero)
            },
            DesignShot(name: "home-numbers-failed", size: NSSize(width: 1280, height: 960)) {
                HomeShotFixtures.home(numbers: .messagesFailed)
            },
            // A wide window: the columns fill it; Getting ready on top.
            DesignShot(name: "home-getting-ready", size: NSSize(width: 1800, height: 1100)) {
                HomeShotFixtures.home(gettingReady: true)
            },
            // Account purge notice (#601): the banner above Getting ready.
            DesignShot(name: "home-account-purge", size: NSSize(width: 1280, height: 720)) {
                HomeShotFixtures.home(purges: HomeShotFixtures.purges)
            },
            // Learn Watchtower (Home switches D4): home-wide draws the block in
            // row 3; every card seen, the links line carries the link and row 3
            // is Numbers left, Watchman right (D14, state-learn-done.png).
            DesignShot(name: "home-learn-done", size: NSSize(width: 1280, height: 1200)) {
                HomeShotFixtures.home(learn: LearnShotFixtures.allSeen())
            },
            DesignShot(name: "learn-all-sheet", size: NSSize(width: 680, height: 760)) {
                AnyView(LearnShotFixtures.sheet().shotFrame())
            },
            DesignShot(name: "settings-privacy", size: NSSize(width: 640, height: 420)) {
                AnyView(HomeShotFixtures.privacySettings().shotFrame().detailBackground())
            },
            DesignShot(name: "settings-organization-policy", size: NSSize(width: 640, height: 760)) {
                AnyView(HomeShotFixtures.organizationPolicy().shotFrame().detailBackground())
            },
            // The launch screen the database key screen shares its place with (db encryption Stage 2, #1277).
            DesignShot(name: "launch-ambiguous-workspace", size: NSSize(width: 900, height: 560)) {
                AnyView(AmbiguousWorkspaceView(candidates: ["acme", "acme-labs"]) {}.detailBackground())
            }
        ] + DatabaseKeyShotFixtures.shots + DatabaseSettingsShotFixtures.shots + DatabaseEncryptionShotFixtures.shots + [
            DesignShot(name: "connections-blocked", size: NSSize(width: 900, height: 520)) {
                AnyView(HomeShotFixtures.connectionsBlocked().shotFrame().detailBackground())
            },
            DesignShot(name: "connections-overview", size: NSSize(width: 900, height: 620)) {
                AnyView(HomeShotFixtures.connectionsOverview().shotFrame().detailBackground())
            },
            DesignShot(name: "connections-jira-pages", prepare: {
                AnyView(try await ConnectionPagesShotFixtures.jira().shotFrame().detailBackground())
            }, size: NSSize(width: 900, height: 620)),
            DesignShot(name: "connections-slack-pages", size: NSSize(width: 900, height: 420)) {
                AnyView(ConnectionPagesShotFixtures.slack().shotFrame().detailBackground())
            },
            DesignShot(name: "automation-list", size: NSSize(width: 1280, height: 760)) {
                AutomationShotFixtures.list()
            },
            DesignShot(name: "automation-list-collapsed", size: NSSize(width: 1280, height: 760)) {
                AutomationShotFixtures.list(collapsed: true)
            },
            DesignShot(name: "automation-card", size: NSSize(width: 900, height: 720)) {
                AnyView(AutomationShotFixtures.card().detailBackground())
            },
            DesignShot(name: "automation-draft-column", size: NSSize(width: 560, height: 760)) {
                AnyView(AutomationShotFixtures.draftColumn().shotFrame().detailBackground())
            },
            DesignShot(name: "automation-save-card", size: NSSize(width: 560, height: 520)) {
                AnyView(AutomationShotFixtures.saveCard().padding(12).shotFrame().detailBackground())
            },
            DesignShot(name: "automation-new-panel", size: NSSize(width: 900, height: 640)) {
                AnyView(AutomationShotFixtures.newPanel(fixedToAcme: false).detailBackground())
            },
            DesignShot(name: "automation-new-panel-workbench", size: NSSize(width: 900, height: 640)) {
                AnyView(AutomationShotFixtures.newPanel(fixedToAcme: true).detailBackground())
            },
            DesignShot(name: "automation-template-panel", size: NSSize(width: 1000, height: 760)) {
                AnyView(AutomationShotFixtures.templatePanel().detailBackground())
            },
            DesignShot(name: "automation-editor-panel", size: NSSize(width: 1280, height: 800)) {
                AnyView(AutomationShotFixtures.editorPanel(review: false).detailBackground())
            },
            DesignShot(name: "automation-editor-review", size: NSSize(width: 1280, height: 800)) {
                AnyView(AutomationShotFixtures.editorPanel(review: true).detailBackground())
            },
            // The Inbox read like mail (spec B1).
            DesignShot(name: "inbox-reading-pane", prepare: {
                await InboxShotFixtures.readingPane()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-reading-pane-narrow", size: NSSize(width: 420, height: 560)) {
                InboxShotFixtures.narrowPane()
            },
            DesignShot(name: "inbox-proposal-pane", prepare: {
                await InboxShotFixtures.proposalPane()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-message-pane", prepare: {
                await InboxShotFixtures.messagePane()
            }, size: NSSize(width: 1180, height: 720)),
            // The one Inbox (C1) without its filters (inbox builder B): today's
            // day card in the root and the root's legacy lists, at a fixed moment.
            DesignShot(name: "inbox-day-card", prepare: {
                await OneInboxShotFixtures.dayCard()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-day-card-regenerate", prepare: {
                await OneInboxShotFixtures.dayCardRegenerate()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-day-card-empty", prepare: {
                await OneInboxShotFixtures.dayCardEmpty()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-track-card", prepare: {
                await OneInboxShotFixtures.trackCard()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-tracks-stopped", prepare: {
                await OneInboxShotFixtures.tracksStopped()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-idea-card", prepare: {
                await OneInboxShotFixtures.ideaCard()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-decision-card", prepare: {
                await OneInboxShotFixtures.decisionCard()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-chat-decision-card", prepare: {
                await OneInboxShotFixtures.chatDecisionCard()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-message-card", prepare: {
                await OneInboxShotFixtures.messageCard()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-ideas-new", prepare: {
                await OneInboxShotFixtures.ideasNew()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-cheat-sheet", prepare: {
                await OneInboxShotFixtures.cheatSheet()
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-day-card-narrow", size: NSSize(width: 420, height: 560)) {
                OneInboxShotFixtures.dayCardNarrow()
            },
            // Built-in automations (C2): the Inbox notice of a failed move.
            DesignShot(name: "inbox-builtin-notice", prepare: {
                await OneInboxShotFixtures.builtinNotice()
            }, size: NSSize(width: 1180, height: 720))
        ] + OneInboxShotFixtures.paneShots + InboxFeedStateShotFixtures.shots + ChatArtifactsShotFixtures.shots + [
            // Built-in automations (C2): the Built in section and Morning brief's card.
            DesignShot(name: "automation-builtin-list", size: NSSize(width: 1280, height: 760)) {
                BuiltinShotFixtures.list()
            },
            DesignShot(name: "automation-builtin-card", size: NSSize(width: 900, height: 720)) {
                BuiltinShotFixtures.card(.shipped)
            },
            DesignShot(name: "automation-builtin-card-updated", size: NSSize(width: 900, height: 900)) {
                BuiltinShotFixtures.card(.updated)
            },
            DesignShot(name: "automation-builtin-card-reset", size: NSSize(width: 900, height: 720)) {
                BuiltinShotFixtures.card(.resetting)
            },
            DesignShot(name: "settings-features-builtin", size: NSSize(width: 640, height: 620)) {
                BuiltinShotFixtures.featuresSettings()
            },
            // C3: the Reactions and Idea finder cards, Watch for something, the track card through its watch.
            DesignShot(name: "automations-builtin-reactions", size: NSSize(width: 900, height: 820)) {
                BuiltinShotFixtures.c3Card(reactions: true)
            },
            DesignShot(name: "automations-builtin-ideas", size: NSSize(width: 900, height: 620)) {
                BuiltinShotFixtures.c3Card(reactions: false)
            },
            DesignShot(name: "automations-new-watch", size: NSSize(width: 900, height: 720)) {
                AnyView(AutomationShotFixtures.newPanel(fixedToAcme: false).detailBackground())
            },
            DesignShot(name: "inbox-track-card-watch", prepare: {
                await OneInboxShotFixtures.trackCard(.bound)
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-track-card-watch-edited", prepare: {
                await OneInboxShotFixtures.trackCard(.edited)
            }, size: NSSize(width: 1180, height: 720)),
            DesignShot(name: "inbox-track-card-unbound", prepare: {
                await OneInboxShotFixtures.trackCard(.unbound)
            }, size: NSSize(width: 1180, height: 720)),
            // Branch review (#712, artboards A–C).
            DesignShot(name: "branch-review-changes", size: NSSize(width: 1180, height: 760)) {
                ReviewShotFixtures.changes()
            },
            DesignShot(name: "branch-review-chat-panel", size: NSSize(width: 1180, height: 760)) {
                ReviewShotFixtures.changesWithChat()
            },
            DesignShot(name: "branch-review-empty", size: NSSize(width: 1180, height: 520)) {
                ReviewShotFixtures.empty()
            },
            DesignShot(name: "branch-review-default-branch", size: NSSize(width: 1180, height: 520)) {
                ReviewShotFixtures.defaultBranch()
            },
            DesignShot(name: "branch-review-deep-meaning", size: NSSize(width: 1180, height: 760)) {
                ReviewShotFixtures.deepMeaning()
            },
            // Branch review of a big branch (#1025, mockup frames 1–4b).
            DesignShot(name: "big-branch-1-running", size: NSSize(width: 1280, height: 860)) {
                BigBranchReviewShotFixtures.running()
            },
            DesignShot(name: "big-branch-1b-waiting", size: NSSize(width: 1280, height: 860)) {
                BigBranchReviewShotFixtures.waiting()
            },
            DesignShot(name: "big-branch-2a-done", size: NSSize(width: 1280, height: 860)) {
                BigBranchReviewShotFixtures.doneMeaning()
            },
            DesignShot(name: "big-branch-2b-failed-chapter", size: NSSize(width: 1280, height: 860)) {
                BigBranchReviewShotFixtures.failedChapter()
            },
            DesignShot(name: "big-branch-2c-summary-failed", size: NSSize(width: 1280, height: 620)) {
                BigBranchReviewShotFixtures.summaryFailed()
            },
            DesignShot(name: "big-branch-3-small-pr", size: NSSize(width: 1280, height: 620)) {
                BigBranchReviewShotFixtures.smallPR()
            },
            DesignShot(name: "big-branch-4a-past-cap", size: NSSize(width: 1280, height: 620)) {
                BigBranchReviewShotFixtures.pastTheCap()
            },
            DesignShot(name: "big-branch-4b-map-failed", size: NSSize(width: 1280, height: 620)) {
                BigBranchReviewShotFixtures.mapFailed()
            },
            // The reviewer beside the diff (#1025, mockup frame 5).
            DesignShot(name: "branch-review-reviewer", size: NSSize(width: 1280, height: 800)) {
                ReviewerShotFixtures.reviewer()
            },
            DesignShot(name: "branch-review-reviewer-author", size: NSSize(width: 1280, height: 800)) {
                ReviewerShotFixtures.author()
            },
            DesignShot(name: "branch-review-reviewer-no-round", size: NSSize(width: 1280, height: 800)) {
                ReviewerShotFixtures.noRound()
            },
            // Spec review in the review ask drawer (spec 2026-10-25 §7).
            DesignShot(name: "spec-review-meaning", size: NSSize(width: 760, height: 1200)) {
                SpecReviewShotFixtures.screen(.meaning)
            },
            // A narrow drawer: the four mark buttons (Fix / Skip /
            // Discuss / Not useful) wrap to two rows inside the card. Below about 480 the Chapters
            // screen's two columns overflow on their own.
            DesignShot(name: "spec-review-chapters-narrow", size: NSSize(width: 480, height: 1100)) {
                SpecReviewShotFixtures.screen(.chapters)
            },
            DesignShot(name: "spec-review-chapters", size: NSSize(width: 760, height: 900)) {
                SpecReviewShotFixtures.screen(.chapters)
            },
            DesignShot(name: "spec-review-wrapup", size: NSSize(width: 760, height: 900)) {
                SpecReviewShotFixtures.screen(.wrapup)
            },
            DesignShot(name: "spec-review-loop", size: NSSize(width: 760, height: 1180)) {
                SpecReviewShotFixtures.loop()
            },
            // Spec review polish (spec 2026-10-28): a loop's chapter with
            // Fix / Comment, and the footer's verdicts with and without comments.
            DesignShot(name: "spec-review-loop-chapters", size: NSSize(width: 760, height: 1000)) {
                SpecReviewShotFixtures.loopChapters()
            },
            // An unanswered question above the verdicts, wide and narrow (board #2787).
            DesignShot(name: "spec-review-question", size: NSSize(width: 760, height: 900)) {
                SpecReviewShotFixtures.openQuestion()
            },
            DesignShot(name: "spec-review-question-narrow", size: NSSize(width: 480, height: 900)) {
                SpecReviewShotFixtures.openQuestion()
            },
            DesignShot(name: "spec-review-footer", size: NSSize(width: 760, height: 110)) {
                SpecReviewShotFixtures.footers()
            },
            DesignShot(name: "spec-review-running", size: NSSize(width: 760, height: 360)) {
                SpecReviewShotFixtures.running()
            },
            DesignShot(name: "spec-review-strips", size: NSSize(width: 760, height: 150)) {
                SpecReviewShotFixtures.strips()
            },
            // Spec review: summary, Discuss threads, per-kind buttons and the
            // loop's new end lines (spec 2026-11-08), on fixtures.
            DesignShot(name: "spec-review-summary", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.summary()
            },
            DesignShot(name: "spec-review-thread-open", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("open")
            },
            DesignShot(name: "spec-review-thread-replying", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("replying")
            },
            DesignShot(name: "spec-review-thread-question-pending", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("pending")
            },
            DesignShot(name: "spec-review-thread-question-answered", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("answered")
            },
            DesignShot(name: "spec-review-thread-question-expired", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("expired")
            },
            DesignShot(name: "spec-review-thread-finding-proposed", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("proposed")
            },
            DesignShot(name: "spec-review-thread-finding-refused", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("refused")
            },
            DesignShot(name: "spec-review-thread-folded", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.threadCard("folded")
            },
            // Discuss on a chapter and on the whole document (spec 2026-12-08 §4).
            DesignShot(name: "spec-review-chapter-thread", size: NSSize(width: 900, height: 1000)) {
                SpecReviewShotFixtures.partThread(.chapters)
            },
            DesignShot(name: "spec-review-document-thread", size: NSSize(width: 900, height: 1000)) {
                SpecReviewShotFixtures.partThread(.meaning)
            },
            DesignShot(name: "spec-review-buttons-findings", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.findingKinds()
            },
            DesignShot(name: "spec-review-buttons-loop", size: NSSize(width: 620, height: 0)) {
                SpecReviewShotFixtures.loopKinds()
            },
            DesignShot(name: "spec-review-loop-stalled", size: NSSize(width: 760, height: 1100)) {
                SpecReviewShotFixtures.loopEnded("loop-owner-items", end: "stalled", round: 4)
            },
            DesignShot(name: "spec-review-loop-cap", size: NSSize(width: 760, height: 420)) {
                SpecReviewShotFixtures.loopEnded("loop-cap", end: "cap", round: 8, ownerItems: false)
            },
            // A question raised from the terminal: the reason as a caption,
            // the question once, on its card.
            DesignShot(name: "ask-raised-from-chat", size: NSSize(width: 560, height: 520)) {
                AnyView(RaisedAskShotFixtures.drawerTop().shotFrame().detailBackground())
            },
            // Approve / Request changes (#964, mockup 3).
            DesignShot(name: "branch-review-approve-popover", size: NSSize(width: 400, height: 260)) {
                ReviewShotFixtures.approvePopover()
            },
            DesignShot(name: "branch-review-approved", size: NSSize(width: 1180, height: 560)) {
                ReviewShotFixtures.approved()
            },
            // Branch review polish (#958–#962): the preview and the chapter's risks.
            DesignShot(name: "branch-review-preview", size: NSSize(width: 1180, height: 560)) {
                ReviewShotFixtures.preview()
            },
            DesignShot(name: "branch-review-chapter-risks", size: NSSize(width: 1180, height: 760)) {
                ReviewShotFixtures.chapterRisks()
            },
            // Project setup as a page screen (#2731, Agent Settings before it, #1150).
            DesignShot(name: "workbench-project-setup", size: NSSize(width: 1040, height: 2700)) {
                AgentSettingsShotFixtures.screen()
            },
            // The coach on the Analytics pane (#1120, Plan 2).
            DesignShot(name: "analytics-coach", size: NSSize(width: 900, height: 1700)) {
                CoachShotFixtures.screen(.sections)
            },
            DesignShot(name: "analytics-statistics", size: NSSize(width: 900, height: 2000)) {
                StatisticsShotFixtures.screen()
            },
            // The agent token report on the Analytics pane (#3124).
            DesignShot(name: "analytics-spend", size: NSSize(width: 900, height: 340)) {
                StatisticsShotFixtures.spend()
            },
            DesignShot(name: "analytics-spend-narrow", size: NSSize(width: 560, height: 600)) {
                StatisticsShotFixtures.spend()
            },
            DesignShot(name: "analytics-watchtower-cost", size: NSSize(width: 900, height: 200)) {
                StatisticsShotFixtures.watchtowerCost()
            },
            DesignShot(name: "analytics-context-cost", size: NSSize(width: 900, height: 480)) {
                StatisticsShotFixtures.contextCost()
            },
            // The History screen (#3124 Task 8): every workbench, then one.
            DesignShot(name: "analytics-history-all", size: NSSize(width: 900, height: 1200)) {
                StatisticsShotFixtures.historyAll()
            },
            DesignShot(name: "analytics-history-workbench", size: NSSize(width: 900, height: 1200)) {
                StatisticsShotFixtures.historyWorkbench()
            },
            // A narrow split: the pickers wrap instead of clipping.
            DesignShot(name: "analytics-history-narrow", size: NSSize(width: 520, height: 1400)) {
                StatisticsShotFixtures.historyWorkbench()
            },
            // Codex sessions on the Analytics pane (U4, board #975).
            DesignShot(name: "analytics-codex-blocks", size: NSSize(width: 900, height: 1340)) {
                CodexAnalyticsShotFixtures.blocks()
            },
            DesignShot(name: "analytics-codex-sessions", size: NSSize(width: 900, height: 260)) {
                CodexAnalyticsShotFixtures.sessions()
            },
            DesignShot(name: "analytics-codex-sessions-narrow", size: NSSize(width: 480, height: 260)) {
                CodexAnalyticsShotFixtures.sessions()
            },
            DesignShot(name: "analytics-copilot-sessions", size: NSSize(width: 900, height: 200)) {
                CodexAnalyticsShotFixtures.unmeteredSessions()
            },
            DesignShot(name: "analytics-copilot-sessions-narrow", size: NSSize(width: 480, height: 240)) {
                CodexAnalyticsShotFixtures.unmeteredSessions()
            },
            DesignShot(name: "analytics-coach-edit-sheet", size: NSSize(width: 520, height: 320)) {
                CoachShotFixtures.screen(.editSheet)
            },
            DesignShot(name: "analytics-coach-rollback-sheet", size: NSSize(width: 520, height: 300)) {
                CoachShotFixtures.screen(.rollbackSheet)
            },
            // The coach's entry points outside the Analytics pane (#1120).
            DesignShot(name: "home-coach-row", size: NSSize(width: 440, height: 360)) {
                CoachPointerShotFixtures.homeRow()
            },
            DesignShot(name: "settings-instructions-coach-pointer", size: NSSize(width: 560, height: 220)) {
                CoachPointerShotFixtures.pointer(settings: true)
            },
            DesignShot(name: "agent-settings-coach-pointer", size: NSSize(width: 560, height: 420)) {
                CoachPointerShotFixtures.pointer(settings: false)
            },
            // Usage → Watchtower (LLM usage ledger): filled (every gap line on), empty ledger, failed read.
            DesignShot(name: "usage-watchtower-filled", size: NSSize(width: 860, height: 760)) {
                LLMUsageShotFixtures.filled()
            },
            DesignShot(name: "usage-watchtower-empty", size: NSSize(width: 860, height: 360)) {
                LLMUsageShotFixtures.screen(.emptyLedger)
            },
            DesignShot(name: "usage-watchtower-error", size: NSSize(width: 860, height: 360)) {
                LLMUsageShotFixtures.screen(.failed(.timedOut))
            },
            DesignShot(name: "usage-watchtower-loading", size: NSSize(width: 860, height: 560)) {
                LLMUsageShotFixtures.screen(.loading)
            },
            // The run log and the Progress tab: no tokens, a pointer to Usage → Watchtower.
            DesignShot(name: "usage-run-log", size: NSSize(width: 860, height: 360)) {
                LLMUsageShotFixtures.runLog()
            },
            DesignShot(name: "usage-progress-run", size: NSSize(width: 860, height: 420)) {
                LLMUsageShotFixtures.progress()
            },
            // Settings -> Profile -> Allowed without asking (chat workbench parity mockup §4).
            DesignShot(name: "chat-tool-rules", size: NSSize(width: 640, height: 300)) {
                ChatToolRulesShotFixtures.section(empty: false)
            },
            DesignShot(name: "chat-tool-rules-empty", size: NSSize(width: 640, height: 160)) {
                ChatToolRulesShotFixtures.section(empty: true)
            },
            // The tray's Pause Sync / Resume Sync (mobile Inbox spec §3, mockup §8).
            DesignShot(name: "tray-menu-running", size: NSSize(width: 300, height: 280)) {
                TrayPauseShotFixtures.menu(paused: false)
            },
            DesignShot(name: "tray-menu-paused", size: NSSize(width: 300, height: 280)) {
                TrayPauseShotFixtures.menu(paused: true)
            },
            // The one-time v1-host restart (go hub phase 3 Task 19): the notice waiting, busy,
            // failed with Retry and narrow; the other workspaces' wait lines, wide and narrow.
            DesignShot(name: "hostRestartNotice", size: NSSize(width: 760, height: 64)) {
                HostRestartShotFixtures.notice(.waitingForContinue)
            },
            DesignShot(name: "hostRestartBusy", size: NSSize(width: 760, height: 72)) {
                HostRestartShotFixtures.notice(.stopping(done: 2, total: 5))
            },
            DesignShot(name: "hostRestartError", size: NSSize(width: 760, height: 72)) {
                HostRestartShotFixtures.notice(.failed(HostRestartStep.hostDidNotStart))
            },
            DesignShot(name: "hostRestartNotice-narrow", size: NSSize(width: 360, height: 96)) {
                HostRestartShotFixtures.notice(.waitingForContinue)
            },
            DesignShot(name: "hostRestartListUnreadable", size: NSSize(width: 760, height: 88)) {
                HostRestartShotFixtures.notice(.listUnreadable)
            },
            DesignShot(name: "workspaceSwitcherWaitLine", size: NSSize(width: 420, height: 150)) {
                HostRestartShotFixtures.waitLines()
            },
            DesignShot(name: "workspaceSwitcherWaitLine-narrow", size: NSSize(width: 220, height: 190)) {
                HostRestartShotFixtures.waitLines()
            },
            DesignShot(name: "mobileAdoptionLoading", size: NSSize(width: 640, height: 130)) {
                HubAdoptionShotFixtures.screen(.checking)
            },
            DesignShot(name: "mobileAdoptionLoading-narrow", size: NSSize(width: 320, height: 130)) {
                HubAdoptionShotFixtures.screen(.checking)
            },
            DesignShot(name: "mobileHandOverInProgress", size: NSSize(width: 640, height: 150)) {
                HubAdoptionShotFixtures.screen(.inProgress(step: "rename"))
            },
            DesignShot(name: "mobileHandOverInProgress-narrow", size: NSSize(width: 320, height: 150)) {
                HubAdoptionShotFixtures.screen(.inProgress(step: "rename"))
            },
            DesignShot(name: "mobileAdoptionFailed", size: NSSize(width: 640, height: 150)) {
                HubAdoptionShotFixtures.screen(.failed(reason: "swift_schema"))
            },
            DesignShot(name: "mobileAdoptionFailed-noKeys", size: NSSize(width: 640, height: 150)) {
                HubAdoptionShotFixtures.screen(.failed(reason: "no_keys"))
            },
            DesignShot(name: "mobileAdoptionFailed-narrow", size: NSSize(width: 320, height: 200)) {
                HubAdoptionShotFixtures.screen(.failed(reason: "swift_schema"))
            }
        ] + ProviderFallbackShotFixtures.shots
        + SoftwareUpdateShotFixtures.shots // The Software Update window, required update included (#2096).
        + QuickCaptureShotFixtures.shots // A plain text window over macOS dictation (#3483).
        + PushRecipesShotFixtures.shots // In Git asks before it pushes (#3778).
        + OnboardingAgentShotFixtures.shots
        + OnboardingStepLiveShotFixtures.shots
        + MobileSettingsShotFixtures.Frame.allCases.map { frame in
            // Settings → Mobile over `watchtower hub …` (go hub phase 3 Task 23), mockup §1–§9.
            DesignShot(name: frame.name, size: frame.size) { MobileSettingsShotFixtures.screen(frame) }
        } + MobileSettingsShotFixtures.Pairing.allCases.map { shot in
            // The pairing sheet over `hub pair --json --stream`, mockup §11–§13.
            DesignShot(name: shot.rawValue, size: shot.size) { MobileSettingsShotFixtures.pairing(shot) }
        } + MobileDiagnosticsShotFixtures.Frame.allCases.map { frame in
            // Settings → Mobile → Diagnostics (go hub phase 4 Task 9), mockup §22–§23.
            DesignShot(name: frame.name, size: frame.size) { MobileDiagnosticsShotFixtures.screen(frame) }
        } + AOHPhase1MockShotFixtures.shots // Always-on host Phase 1 UI spec (#2903), design only.
        + AlwaysOnHostShotFixtures.shots // The production Always-on host section (AOH Task 29).
        + CleanupShotFixtures.Frame.allCases.map { frame in
            // The Clean Up screen (#1107), mockup frames A–G; leftovers (#2404) H–N.
            DesignShot(name: "workbench-cleanup-\(frame.rawValue)", size: NSSize(width: 1040, height: frame.height)) {
                CleanupShotFixtures.screen(frame)
            }
        } + ReportProblemShotFixtures.shots + CatalogPage.allCases.map { page in
            DesignShot(name: "catalog-\(page.rawValue)", size: NSSize(width: 900, height: 0)) {
                // A fixed moment, so the Typography page's live counter is the same every run.
                AnyView(CatalogPageBody(page: page)
                    .environment(\.galleryFrozenDate, Date(timeIntervalSinceReferenceDate: 812_345.6))
                    .shotFrame()
                    .detailBackground())
            }
        } + ProviderFallbackShotFixtures.runtimeShots + InboxBuilderAShotFixtures.shots + InboxBuilderBShotFixtures.shots
            + InboxListShotFixtures.shots // The Inbox list and card pane (#2427).
            + InboxSetupShotFixtures.shots // The Inbox's first setup (spec 2026-12-30-inbox-setup-mac).
            + InboxTuneSetupShotFixtures.shots // "What matters to you" in Tune (the same spec).
            + LearnedRulesShotFixtures.shots // The Inbox rules in Learned Rules (the same spec, J).
            + AutoCleanupShotFixtures.shots
            + ClosedAsksShotFixtures.shots
            + SplitDrawerShotFixtures.shots // An ask in the other pane's place (#1435).
            + GoalFoldShotFixtures.shots // A goal's sessions folded in the sessions panel (#1509).
            + WithWatchmanLineShotFixtures.shots // The strip of a session another one shows the goal of (#1509).
            + SpecReviewFailedCommentsShotFixtures.shots // Comments whose write failed (#3642).
            + ReviewQuestionsShotFixtures.shots // Send answer on a review with questions (#1260, spec 2026-12-11 §5.1).
            + TuningSessionShotFixtures.shots // The tuning session panel beside the Analytics pane (#2425).
            + CoachRepoPRsShotFixtures.shots // Coach repository edits as pull requests (spec 2026-11-19 §4.6).
            + CoachSignalsShotFixtures.shots // Coach v2 Accepted edits: signal, context, not measured (#2594).
            + SlackFullLiveShotFixtures.shots // Slack Full / Live screens spec (#1779), design only.
            + SlackAdaptiveSyncShotFixtures.shots // Adaptive Slack sync, Statistics → Channels (#1709).
            + JiraBoardSearchShotFixtures.shots // Jira board search and filters (spec 2026-12-01 §2).
            + EditedArtifactShotFixtures.shots // Artifacts changed in passages (spec 2026-12-19-chat-finish).
            + ScreenHelpShotFixtures.shots // The menu's "?", its card and the help panel (quiet start mockup §7).
            + ChatHelperShotFixtures.shots // The chat's live line and its helpers (spec 2026-12-19-chat-finish §6).
            + CompactActionCardsShotFixtures.shots // Chat action cards as compact rows (spec 2026-12-06).
            + SlackPolicyShotFixtures.shots // Slack Developer Policy hygiene (#1769): People frames real, the rest design only.
            + PlanLimitsNoTokenShotFixtures.shots // Plan limits without a token spec (#1885), design only.
            + FilesSectionShotFixtures.shots // The workbench FILES tree polished to the multi-folder mockup (#2017).
            + IPhoneChatShotFixtures.shots // The iPhone chat's Mac side (#1791), mockup 4b.
            + UnifiedChatShotFixtures.shots // The unified chat's new states and baselines (#1822 T0).
            + ComposerShotFixtures.shots // The composer on every Mac surface, before and after ChatUI (#1822 T13).
            + ApprovalCardShotFixtures.shots // The approval card before and after its move to ChatUI (#1822 T15).
            + RoutingPillShotFixtures.shots // The routing pill and fallback card before and after ChatUI (#1822 T17).
            + CompanySetupShotFixtures.shots // Company setup screens spec (#1887), design only.
            + MultiFolderShotFixtures.shots // The multi-folder workbench spec's mockups (#2003), design only.
            + WorkbenchShellShotFixtures.shots // The workbench terminal session's states (spec 2026-11-27).
            + DictationShotFixtures.shots // "Turn on Dictation" at the mic (#3483).
            + WorkbenchStripChipShotFixtures.shots // The compact session strip's popovers (spec 2026-12-09).
            + BackgroundAIConsentShotFixtures.shots // Background AI consent spec (#1886), design only.
            + LocalOnlyShotFixtures.shots // Settings' On This Mac Only section (spec 2026-12-24).
            + LocalModelSetupShotFixtures.shots // Its setup window and the Local model row (spec 2026-12-25).
            + LocalUnavailableShotFixtures.shots // What happens without the local model (same spec).
            + RecapWaitShotFixtures.shots // A recording whose recap or chapters wait for the local model (same spec).
            + WatchmanShotFixtures.shots // Watchman spec (#1824), design only.
            + WatchmanGoalSheetShotFixtures.shots // Hand over with a goal (#2732, mockup §3).
            + WatchmanBlockShotFixtures.shots // A blocked task, opened (#1397, mockup watchman-panel-progress).
            + WatchmanSessionShotFixtures.shots // The session's Watchman view (#2732, mockup §4–§7).
            + WatchmanTuningShotFixtures.shots // Watchman tuning spec (#2134), design only.
            + WorkchatAgentsMockShotFixtures.shots // Workchat agents list and live steps spec (#2065), design only.
            + AskExplainMockShotFixtures.shots // "Not clear?" on an ask (#2355), design only.
            + AskExplainBuiltShotFixtures.shots // "Not clear?" on each ask item, as built (#2412).
            + AskExplainItemsMockShotFixtures.shots // "Not clear?" on each ask item (#2412), design only.
            + SpecReviewReadableMockShotFixtures.shots // Readable spec review screen (#2685), design only.
            + SessionDecisionsMockShotFixtures.shots // Session decisions journal (#2640), design only.
            + SessionDecisionsBuiltShotFixtures.shots // The same list as built (#2640 T6), against the mockups.
            + WorkchatAgentsShotFixtures.shots // The same states on the built views (#2065), against the mockups.
            + WorkchatPolishMockShotFixtures.shots // Workchat polish spec (#2201), design only.
            + WorkchatHighlightShotFixtures.shots // The agent text's highlights on the built feed (#2201 T2).
            + WorkchatHeldLineShotFixtures.shots // The held line's caption and actions on the built bubble (#2201 T7).
            + WorkchatAgentFinishedShotFixtures.shots // The agent-finished row as built (#2201 T4), beside mockup 05.
            + WorkchatPolishRealShotFixtures.shots // The other polish states on the built pane (#2201 T8).
            + WorkchatPastedImageShotFixtures.shots // Pasted images read `[Image #N]` in the owner's bubble, not their paths.
            + ConnectAssistantShotFixtures.shots // Connect with an agent spec (#2133), the panel's states and the overview.
            + SignInWaitShotFixtures.shots // Cancel for a waiting browser sign-in (#2132), design only.
            + SignInWaitBuiltShots.shots // the same, as built (#2132 T8).
            + CompanyInviteShots.shots // Invite colleagues on a stored company (#2184).
            + AutomationShotFixtures.gitShots // Where an automation's recipe is (#3778).
            + KeyLauncherShotFixtures.shots // The automation key launcher, Keys row and leader row (#2683 T6).
            + StartFormShotFixtures.shots // The automation start form panel (#2683 T5), against its mockup.
            + WelcomeTourShotFixtures.shots // The welcome tour screen: toolbar, Explore, fallback (spec 2026-12-10).
            + NotificationsShotFixtures.shots // The Notifications rail item (notifications plan Task 11).
            + HarnessSettingsShotFixtures.shots // GitHub Copilot in the agent lists, against docs/design/mockups/harness-copilot.
            + TargetMoveSheetShotFixtures.shots // The Targets tab's Move to… sheet (spec 2026-12-20).
            + MeetingsShotFixtures.shots // The Meetings tab and its search in recordings (spec 2026-12-25).
            + AgyStartPromptsShotFixtures.shots // A session that may wait at its terminal, docs/design/mockups/harness-agy.
            + MacLoadShotFixtures.shots // Usage → This Mac, the tray line and the switch (spec 2026-12-27).
            + OnboardingNoGoalsShotFixtures.shots // Onboarding with nothing chosen (quiet start, screen 15).
            + NewTargetShotFixtures.shots // The New Target sheet and Brainstorm on a target's Details (quiet start, part 3).
            + ModulesShotFixtures.shots // Modules on Home, in the menu and in Settings (docs/design/mockups/quiet-start-modules).
    }
}

private extension View {
    /// Fills the shot's whole frame, content at the top leading corner, so
    /// the surface behind it covers the PNG.
    func shotFrame() -> some View {
        frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }
}

/// The sample data behind the catalog's shots. A fixture that fails to
/// build fails the running test and renders its error as text, so the shot
/// never passes as a blank or stand-in PNG.
@MainActor
enum DesignShotFixtures {
    private static var poolPath: String?
    private static var hoverRowPoolPaths: [String] = []
    private static var newTaskPoolPath: String?
    /// Every fixture's defaults suite, removed by `cleanUp`.
    static let defaultsSuite = "DesignShotsTests"

    /// Removes the header's database and layout defaults (`DesignShotsTests`
    /// calls it once, after the class).
    static func cleanUp() {
        if let poolPath { TestDatabase.cleanup(path: poolPath) }
        poolPath = nil
        hoverRowPoolPaths.forEach(TestDatabase.cleanup(path:))
        hoverRowPoolPaths = []
        ReviewShotFixtures.cleanUp()
        FilesSectionShotFixtures.cleanUp()
        ReviewerShotFixtures.cleanUp()
        SpecReviewShotFixtures.cleanUp()
        InboxShotFixtures.cleanUp()
        InboxListShotFixtures.cleanUp()
        InboxSetupShotFixtures.cleanUp()
        InboxTuneSetupShotFixtures.cleanUp()
        LearnedRulesShotFixtures.cleanUp()
        InboxTuneShotFixtures.cleanUp()
        OneInboxShotFixtures.cleanUp()
        AutomationShotFixtures.cleanUp()
        BuiltinShotFixtures.cleanUp()
        CleanupShotFixtures.cleanUp()
        AutoCleanupShotFixtures.cleanUp()
        AgentSettingsShotFixtures.cleanUp()
        WorktreeCleanupShotFixtures.cleanUp()
        AgentBrowserShotFixtures.cleanUp()
        CoachShotFixtures.cleanUp()
        CoachRepoPRsShotFixtures.cleanUp()
        CoachSignalsShotFixtures.cleanUp()
        InboxFolderMenuShotFixtures.cleanUp()
        InboxApprovalsShotFixtures.cleanUp()
        InboxFeedStateShotFixtures.cleanUp()
        TuningSessionShotFixtures.cleanUp()
        ProjectPageShotFixtures.cleanUp()
        ReportProblemShotFixtures.cleanUp()
        ClosedAsksShotFixtures.cleanUp()
        SplitDrawerShotFixtures.cleanUp()
        GoalFoldShotFixtures.cleanUp()
        WithWatchmanLineShotFixtures.cleanUp()
        EditedArtifactShotFixtures.cleanUp()
        ChatArtifactsShotFixtures.cleanUp()
        ChatHelperShotFixtures.cleanUp()
        ScreenHelpShotFixtures.cleanUp()
        ReviewQuestionsShotFixtures.cleanUp()
        SpecReviewFailedCommentsShotFixtures.cleanUp()
        WatchmanArmingShotFixture.cleanUp()
        WatchmanSessionShotFixtures.cleanUp()
        WorkbenchShellShotFixtures.cleanUp()
        WorkbenchStripChipShotFixtures.cleanUp()
        IPhoneChatShotFixtures.cleanUp()
        WorkchatPolishRealShotFixtures.cleanUp()
        cleanUpIdeaRows()
        UnifiedChatShotFixtures.cleanUp()
        ComposerShotFixtures.cleanUp()
        ApprovalCardShotFixtures.cleanUp()
        SignInWaitBuiltShots.cleanUp()
        AskExplainBuiltShotFixtures.cleanUp()
        SessionDecisionsBuiltShotFixtures.cleanUp()
        RoutingPillShotFixtures.cleanUp()
        NotificationsShotFixtures.cleanUp()
        MeetingsShotFixtures.cleanUp()
        NewTargetShotFixtures.cleanUp()
        ModulesShotFixtures.cleanUp()
        if let newTaskPoolPath { TestDatabase.cleanup(path: newTaskPoolPath) }
        newTaskPoolPath = nil
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    static func failure(_ error: Error) -> AnyView {
        XCTFail("design shot fixture failed: \(error)")
        return AnyView(Text("fixture failed: \(String(describing: error))").foregroundStyle(.red))
    }

    // MARK: - Workbench

    /// The header's view buttons with Terminal on and Board off (a session
    /// pane alone). No CLI and no sessions, so Changes and Chat show disabled.
    static func workbenchHeader() -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            if let poolPath { TestDatabase.cleanup(path: poolPath) }
            poolPath = path
            let project = try pool.write { db in
                let id = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
                return try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
            }
            let defaults = try XCTUnwrap(UserDefaults(suiteName: defaultsSuite))
            let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
            var layout = WorkspaceLayout.default
            layout.primary = .session(1)
            vm.setLayout(layout, projectID: project.id)
            return AnyView(WorkbenchHeaderControls(vm: vm, project: project, onDelete: {}, onCleanUpOldWorktrees: {}))
        } catch {
            return failure(error)
        }
    }

    /// A collapsed parent, a leaf and a selected leaf, with every priority
    /// and three statuses between them.
    static func boardCards() -> AnyView {
        do {
            let queue = try TestDatabase.create()
            let (rows, parentID) = try queue.write { db -> ([WorkbenchBoardRow], Int64) in
                let pid = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
                let parent = try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: "Billing export for acme",
                                                                    status: "in_progress", priority: "high")
                try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: "CSV columns", status: "done",
                                                       parentID: parent)
                try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: "Nightly schedule", status: "in_progress",
                                                       parentID: parent)
                try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: "Fix the login redirect",
                                                       status: "todo", priority: "low")
                try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: "Invoice PDF layout",
                                                       status: "blocked", priority: "medium")
                let roots = try WorkbenchQueries.board(db, projectID: pid)
                return (WorkbenchBoardOutline.rows(roots, collapsed: [Int(parent)], showDone: true), parent)
            }
            let selectedID = rows.last?.node.target.id
            return AnyView(VStack(spacing: 6) {
                ForEach(rows, id: \.node.target.id) { row in
                    WorkbenchBoardCardView(row: row, isSelected: row.node.target.id == selectedID,
                                           isCollapsed: Int64(row.node.target.id) == parentID) {}
                }
                Spacer(minLength: 0)
            })
        } catch {
            return failure(error)
        }
    }

    /// The New Task panel (AI-14 §2), opened for a sub-task of a group.
    static func newTask() -> AnyView {
        do {
            let (pool, path) = try TestDatabase.createPool()
            if let newTaskPoolPath { TestDatabase.cleanup(path: newTaskPoolPath) }
            newTaskPoolPath = path
            let (pid, parent) = try pool.write { db -> (Int64, Int64) in
                let pid = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
                let parent = try TestDatabase.insertWorkbenchTarget(db, projectID: pid, text: "Billing export for acme",
                                                                    status: "in_progress", priority: "high")
                return (pid, parent)
            }
            let vm = WorkbenchBoardViewModel(dbPool: pool, projectID: pid, tower: FakeScreenTower.applying(pool))
            vm.load()
            return AnyView(WorkbenchNewTargetSheet(
                request: WorkbenchNewTargetRequest(parentID: Int(parent)), vm: vm, workbenchName: "acme"
            ))
        } catch {
            return failure(error)
        }
    }

    /// The target panel's small parts: a section header with a count, a
    /// status menu label and a read-only one, the `#id` badge and an agent tag.
    static func panelParts() -> AnyView {
        AnyView(VStack(alignment: .leading, spacing: 12) {
            SectionHeader(title: "Sub-tasks", systemImage: "checklist", count: 3)
            HStack(spacing: 8) {
                MenuLabel(text: "In progress", systemImage: "circle.lefthalf.filled", color: .blue)
                MenuLabel(text: "Done", systemImage: "checkmark.circle.fill", color: .green, isMenu: false)
                CountBadge(text: "#42")
                OutlineTag(text: "Codex")
            }
            Spacer(minLength: 0)
        })
    }

    /// Three tab rows of a side panel, the middle one selected.
    static func sessionsPanel() -> AnyView {
        AnyView(HStack(spacing: 0) {
            List {
                ForEach(Array(["acme setup", "Billing export", "Login redirect"].enumerated()), id: \.offset) { index, title in
                    Label(title, systemImage: "terminal")
                        .panelTab(isSelected: index == 1)
                }
            }
            .clearPlainList()
            .frame(width: 220)
            .panelSurface()
            Color.clear.detailBackground()
        })
    }

    /// Two live codex sessions' state lines: one watched, one the session
    /// host cannot watch (U6), as the sessions panel and the strip draw them.
    static func sessionNotWatched() -> AnyView {
        let rows: [(String, SessionSwitcherPresentation.State)] = [
            ("Billing export", .init(kind: .working, live: true)),
            ("Login redirect", .init(kind: .working, live: true, watchIssue: "compressed"))
        ]
        return AnyView(VStack(alignment: .leading, spacing: 8) {
            ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                HStack(spacing: 6) {
                    SessionLiveDot(state: row.1)
                    Text(row.0).lineLimit(1)
                    Spacer(minLength: 8)
                    SessionStateLabel(state: row.1)
                }
            }
        }
        .padding(12)
        .shotFrame()
        .panelBackground())
    }

    /// The same preview wrapper and row as a live drag, including a title
    /// much wider than the narrow panel. No live session or VM is needed.
    static func sessionDragPreview(width: CGFloat, busy: Bool) -> AnyView {
        let session = TerminalSession(
            id: 42, projectID: 1, kind: .codex,
            title: "acme billing export and invoice reconciliation",
            titleSource: .user, folderPath: "/tmp/acme",
            createdAt: "2026-10-01T12:00:00Z", lastActiveAt: "2026-10-01T12:00:00Z"
        )
        let row = SessionSwitcherPresentation.Row(
            session: session, state: busy ? .live(.working) : .notStarted,
            caption: busy ? "Working" : "Not running", badge: nil, shortcut: nil
        )
        let content = TerminalSessionRow(
            row: row, actions: SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }),
            reportLine: "#42 · 3/5", reportProgress: 0.6, opensIn: .chat
        )
        .panelTab(isSelected: true)
        let height = ViewRenderProbe.fittingHeight(AnyView(content), width: width)
        return AnyView(SessionRowDragPreview(size: CGSize(width: width, height: height)) { content }
            .padding(Spacing.medium)
            .shotFrame()
            .panelBackground())
    }

    /// Session rows with a title wider than the panel (#1088): a workbench
    /// session with open asks and the ✕ (the title keeps the whole first
    /// line), and a running standalone terminal, which stays one line.
    static func sessionRowsTitle(width: CGFloat) -> AnyView {
        func session(_ id: Int64, projectID: Int64?, kind: TerminalSession.Kind, title: String) -> TerminalSession {
            TerminalSession(id: id, projectID: projectID, kind: kind, title: title, titleSource: .user,
                            folderPath: "/tmp/acme", createdAt: "2026-10-01T12:00:00Z",
                            lastActiveAt: "2026-10-01T12:00:00Z")
        }
        let actions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in })
        let agent = SessionSwitcherPresentation.Row(
            session: session(42, projectID: 1, kind: .codex, title: "acme billing export and invoice reconciliation"),
            state: .live(.working), caption: "Working", badge: nil, shortcut: nil
        )
        let shell = SessionSwitcherPresentation.Row(
            session: session(43, projectID: nil, kind: .shell, title: "acme deploy logs on the staging host"),
            state: .live(.running), caption: nil, badge: nil, shortcut: nil
        )
        return AnyView(VStack(alignment: .leading, spacing: Spacing.medium) {
            TerminalSessionRow(row: agent, actions: actions, openAsks: 2, reportLine: "#42 · 3/5",
                               reportProgress: 0.6, quickDelete: {}, showsDelete: true, opensIn: .terminal)
                .panelTab(isSelected: true)
            TerminalSessionRow(row: shell, actions: actions)
        }
        .frame(width: width)
        .padding(Spacing.medium)
        .shotFrame()
        .panelBackground())
    }

    /// A Ready-to-check row at rest, then hovered: Review Branch and the ✕
    /// join its details line.
    static func sessionRowReviewHover(width: CGFloat) throws -> AnyView {
        // Only the closed-asks button holds it, for its click.
        let (pool, path) = try TestDatabase.createPool()
        hoverRowPoolPaths.append(path)
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil,
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: defaultsSuite)))
        let closed = OwnerAskClosedButton(vm: vm, projectID: 1, sessionID: 42, count: 12)
        let session = TerminalSession(
            id: 42, projectID: 1, kind: .codex, title: "acme billing export and invoice reconciliation",
            titleSource: .user, folderPath: "/tmp/acme",
            createdAt: "2026-10-01T12:00:00Z", lastActiveAt: "2026-10-01T12:00:00Z"
        )
        let row = SessionSwitcherPresentation.Row(
            session: session, state: .live(.readyToCheck, openAsks: 1, openQuestionAsks: 0, openReviewAsks: 1),
            caption: "Ready for review", badge: nil, shortcut: nil
        )
        let actions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }, reviewChanges: { _ in })
        return AnyView(VStack(alignment: .leading, spacing: Spacing.medium) {
            ForEach([false, true], id: \.self) { hovered in
                TerminalSessionRow(row: row, actions: actions, openAsks: 1, reportLine: "#42 · 3/5",
                                   reportProgress: 0.6, closedAsks: closed, quickDelete: {}, showsDelete: hovered,
                                   opensIn: .terminal)
                    .panelTab(isSelected: hovered)
            }
        }
        .frame(width: width)
        .padding(Spacing.medium)
        .shotFrame()
        .panelBackground())
    }

    // MARK: - Chat

    static func chatRows() -> AnyView {
        do {
            let queue = try TestDatabase.create()
            let items = try queue.write { db -> [ChatThreadItem] in
                let conv = try TestDatabase.insertChatConversation(db)
                let texts = [("user", "What changed in the acme billing export this week?"),
                             ("assistant", "The export gained **two columns** and now runs nightly.\n\n- `invoice_id`\n- `paid_at`")]
                return try texts.map { role, text in
                    let id = try TestDatabase.insertChatMessage(db, conversationID: conv, role: role, text: text)
                    let message = try XCTUnwrap(ChatMessageRecord.fetchOne(
                        db, sql: "SELECT * FROM chat_messages WHERE id = ?", arguments: [id]))
                    return ChatThreadItem(message: message, steps: [], siblingIndex: 1, siblingCount: 1)
                }
            }
            return AnyView(VStack(alignment: .leading, spacing: 12) {
                ForEach(Array(items.enumerated()), id: \.offset) { _, item in
                    ChatUIShotRow.row(item)
                }
                HStack {
                    Spacer()
                    FloatingButtonLabel(title: "Jump to latest", systemImage: "arrow.down")
                    Spacer()
                }
                Spacer(minLength: 0)
            })
        } catch {
            return failure(error)
        }
    }

    /// An owner message that saved a decision, and each other mark state.
    static func chatKnowledgeMarks() -> AnyView {
        let marks: [(ChatKnowledgeMark, String)] = [
            (.saved(kind: "note", ideaID: 2), "note"), (.empty, "decision"), (.changed(ideaID: 3), "decision"),
            (.undone, "decision"), (.failed("database is locked"), "decision")
        ]
        return AnyView(VStack(alignment: .trailing, spacing: 12) {
            ChatUIShotRow.message(ChatFeed.Message(id: 1, role: "user", text: "decided: release acme on Tuesdays from next week",
                                                   createdAt: .distantPast))
            ChatKnowledgeMarkLine(mark: .saved(kind: "decision", ideaID: 1), prefixKind: "decision",
                                  undo: {}, openInInbox: { _ in })
            ForEach(Array(marks.enumerated()), id: \.offset) { _, entry in
                ChatKnowledgeMarkLine(mark: entry.0, prefixKind: entry.1, undo: {}, openInInbox: { _ in })
            }
            Spacer(minLength: 0)
        })
    }

    // MARK: - Workchat

    /// The live line with a tool step and its timer, Thinking…, and the
    /// empty row that keeps its height.
    static func workchatLiveLine() -> AnyView {
        let now = Date()
        let tool = WorkchatActivityPresenter.line(
            activity: SessionFeedActivity(tool: "Bash", summary: "make test FILTER=AcmeExportTests", startedAt: now.addingTimeInterval(-75)),
            working: true, background: false, runningSubagents: 0, stateAt: now, lastAgentAt: nil)
        let thinking = WorkchatActivityPresenter.line(
            activity: nil, working: true, background: false, runningSubagents: 0,
            stateAt: now.addingTimeInterval(-12), lastAgentAt: nil)
        return AnyView(VStack(spacing: 0) {
            WorkchatActivityLine(line: tool)
            Divider()
            WorkchatActivityLine(line: thinking)
            Divider()
            WorkchatActivityLine(line: nil)
            Divider()
            Spacer(minLength: 0)
        })
    }

    // MARK: - Calendar

    /// A past event, one starting within the hour and one happening now.
    /// The times follow the clock (the row reads `Date()`), so the time
    /// texts differ between runs; the styles do not.
    static func calendarRows() -> AnyView {
        let now = Date()
        let events = [
            event("past", title: "acme weekly sync", start: now.addingTimeInterval(-3 * 3600), minutes: 60, location: "Room 2"),
            event("now", title: "Billing export review", start: now.addingTimeInterval(-15 * 60), minutes: 45,
                  location: "meet.example.com"),
            event("soon", title: "Design critique", start: now.addingTimeInterval(40 * 60), minutes: 30, location: "")
        ]
        return AnyView(VStack(spacing: 6) {
            ForEach(events, id: \.id) { CalendarEventRow(event: $0, recordingCount: $0.id == "past" ? 1 : 0) }
            Spacer(minLength: 0)
        })
    }

    private static func event(_ id: String, title: String, start: Date, minutes: Double, location: String) -> CalendarEvent {
        let iso = ISO8601DateFormatter()
        let row: Row = [
            "id": id, "calendar_id": "cal1", "title": title, "description": "", "location": location,
            "start_time": iso.string(from: start), "end_time": iso.string(from: start.addingTimeInterval(minutes * 60)),
            "organizer_email": "owner@example.com",
            "attendees": #"[{"email":"a@example.com","display_name":"A","response_status":"accepted","slack_user_id":""}]"#,
            "is_recurring": 0, "is_all_day": 0, "event_status": "confirmed", "event_type": "", "html_link": "",
            "raw_json": "{}", "synced_at": "", "updated_at": ""
        ]
        return CalendarEvent(row: row)
    }

    // MARK: - Buttons

    static func buttons() -> AnyView {
        AnyView(HStack(spacing: 10) {
            Button("Save") {}.buttonStyle(.kitPrimary)
            Button("Save") {}.buttonStyle(.kitPrimary).disabled(true)
            Button("Stop") {}.buttonStyle(.kitDestructive).controlSize(.small)
            Button("Stop") {}.buttonStyle(.kitDestructive)
            Spacer(minLength: 0)
        })
    }
}
