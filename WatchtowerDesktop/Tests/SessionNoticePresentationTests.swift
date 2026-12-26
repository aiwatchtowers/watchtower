import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// U7 (plan Task G7, S10): Codex, OpenCode, Antigravity and Copilot report no idle prompt, so the
/// Notifications screen says so under "Session stopped or finished" (it was
/// Settings → Notifications' Workbench row before the notifications module).
/// The line comes from the capability rows, never from a kind check.
@MainActor
final class SessionNoticePresentationTests: XCTestCase {
    func testIdleNoticeDisclosedAsUnavailableForCodexOpenCodeAndCopilot() async throws {
        XCTAssertEqual(AgentSessionCaps.idleNoticeCaption(), "Idle notices are not available for Codex, OpenCode, Antigravity and Copilot sessions.")

        let state = NotificationsShotFixtures.state()
        let stopped = try XCTUnwrap(state.kinds.first { $0.id == "agent.session_stopped" })
        let caption = NotificationsKindCard.rowCaption(kind: stopped, idleCaption: AgentSessionCaps.idleNoticeCaption())
        XCTAssertEqual(
            caption,
            "Stopped, finished, a goal reached or a check-in.\nIdle notices are not available for Codex, OpenCode, Antigravity and Copilot sessions."
        )
        let vm = NotificationsViewModel(tower: NotificationsShotFixtures.tower(state), defaults: .standard, now: Date.init)
        await vm.load()
        let card = NotificationsKindCard(
            model: vm, categoryID: "agents", title: "Agents & Workbench", idleCaption: AgentSessionCaps.idleNoticeCaption()
        )
        XCTAssertNoThrow(try card.inspect().find(text: try XCTUnwrap(caption)))

        // Only that row carries it.
        let ask = try XCTUnwrap(state.kinds.first { $0.id == "agent.ask" })
        XCTAssertNil(NotificationsKindCard.rowCaption(kind: ask, idleCaption: AgentSessionCaps.idleNoticeCaption()))

        // Codex alone without one: its line is what it always was.
        let codexOnly = AgentSessionCaps.idleNoticeCaption { $0 == .codex ? .of($0) : .of(.claude) }
        XCTAssertEqual(codexOnly, "Idle notices are not available for Codex sessions.")

        // Every kind with an idle signal: the line is gone.
        let allIdle = AgentSessionCaps.idleNoticeCaption { _ in
            AgentSessionCaps(
                midturnInput: true, phoneInput: true, permissionWait: true, idleSignal: true, elicitation: true
            )
        }
        XCTAssertNil(allIdle)
        XCTAssertEqual(
            NotificationsKindCard.rowCaption(kind: stopped, idleCaption: allIdle),
            "Stopped, finished, a goal reached or a check-in."
        )
    }
}
