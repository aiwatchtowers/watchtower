import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The Swift twin of Go's `sessionagent.Caps`, decoded from the agent
/// registry and pinned to Go's generated fixture and to the shared
/// `internal/sessionagent/agent_capabilities.json` (plan Task A5).
final class AgentSessionCapsTests: XCTestCase {
    func testTerminalPermissionPromptSupport() {
        XCTAssertTrue(AgentKind.codex.session.reportsTerminalPermissionPrompt)
        XCTAssertFalse(AgentKind.claude.session.reportsTerminalPermissionPrompt)
        for kind in AgentKind.allCases {
            let row = AgentFixtures.row(kind.rawValue)
            XCTAssertEqual(kind.session.reportsTerminalPermissionPrompt, !(row?.permissionPrompt.isEmpty ?? true), kind.rawValue)
        }
    }

    /// The decoded registry's caps equal the generated fixture's, key by key.
    func testDecodedRegistryEqualsTheGeneratedFixture() throws {
        XCTAssertEqual(AgentKind.allCases.map(\.rawValue), AgentFixtures.sessionKinds)
        for kind in AgentKind.allCases {
            let row = try XCTUnwrap(AgentFixtures.row(kind.rawValue), kind.rawValue)
            let caps = AgentSessionCaps.of(kind)
            XCTAssertEqual(row.sessionCaps["midturn_input"], caps.midturnInput, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["phone_input"], caps.phoneInput, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["permission_wait"], caps.permissionWait, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["idle_signal"], caps.idleSignal, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["elicitation"], caps.elicitation, kind.rawValue)
            XCTAssertEqual(row.failureSignal == "pull", caps.rolloutWatch && !caps.pullEndsApproval, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["launch_hooks"], caps.launchHooks, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["app_session_id"], caps.appSessionID, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["start_prompts"], caps.startPrompts, kind.rawValue)
            XCTAssertEqual(row.sessionCaps["analytics_context"], caps.analyticsContext, kind.rawValue)
        }
        XCTAssertEqual(AgentSessionCaps.of(AgentKind(registryID: "gemini")), .none, "an unknown agent has no caps")
    }

    /// Every row the Desktop decides by equals the Go adapters' fixture, and
    /// the fixture lists every agent kind.
    func testRowsMatchTheGoFixture() throws {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/sessionagent/agent_capabilities.json")
        let raw = try JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any]
        let agents = try XCTUnwrap(raw?["agents"] as? [String: [String: Any]])
        XCTAssertEqual(Set(agents.keys), Set(AgentKind.allCases.map(\.rawValue)))
        for kind in AgentKind.allCases {
            let row = try XCTUnwrap(agents[kind.rawValue], kind.rawValue)
            let caps = AgentSessionCaps.of(kind)
            XCTAssertEqual(row["midturn_input"] as? Bool, caps.midturnInput, kind.rawValue)
            XCTAssertEqual(row["phone_input"] as? Bool, caps.phoneInput, kind.rawValue)
            XCTAssertEqual(row["permission_wait"] as? Bool, caps.permissionWait, kind.rawValue)
            XCTAssertEqual(row["idle_signal"] as? Bool, caps.idleSignal, kind.rawValue)
            XCTAssertEqual(row["elicitation"] as? Bool, caps.elicitation, kind.rawValue)
            let pulls = (failure: (row["failure_signal"] as? String) == "pull", interrupt: (row["interrupt_signal"] as? String) == "pull")
            XCTAssertEqual(pulls.failure || pulls.interrupt, caps.rolloutWatch, kind.rawValue)
            XCTAssertEqual(pulls.interrupt && !pulls.failure, caps.pullEndsApproval, kind.rawValue)
            XCTAssertEqual(row["launch_hooks"] as? Bool, caps.launchHooks, kind.rawValue)
            XCTAssertEqual(row["app_session_id"] as? Bool, caps.appSessionID, kind.rawValue)
            XCTAssertEqual(row["analytics_context"] as? Bool, caps.analyticsContext, kind.rawValue)
        }
    }

    /// The rows G7's spikes on codex 0.159.2 support, and Go's.
    func testRowsMatchGo() {
        XCTAssertEqual(AgentSessionCaps.of(AgentKind.claude), AgentSessionCaps(
            midturnInput: true, phoneInput: true, permissionWait: true, idleSignal: true, elicitation: true,
            appSessionID: true, analyticsContext: true
        ))
        XCTAssertEqual(AgentSessionCaps.of(AgentKind.codex), AgentSessionCaps(
            midturnInput: true, phoneInput: true, permissionWait: false, idleSignal: false, elicitation: false,
            rolloutWatch: true, launchHooks: true
        ))
        XCTAssertEqual(AgentSessionCaps.of(AgentKind(registryID: "copilot")), AgentSessionCaps(
            midturnInput: false, phoneInput: true, permissionWait: false, idleSignal: false, elicitation: false,
            rolloutWatch: true, pullEndsApproval: true, launchHooks: true, appSessionID: true
        ))
        XCTAssertFalse(AgentSessionCaps.of(AgentKind.claude).rolloutWatch, "Claude's StopFailure hook reports a failed turn")
    }

    /// Claude reports every mid-turn dialog; Codex's MCP forms raise no
    /// state, so nothing goes to it while it works and the phone sends it no Esc.
    func testDerivedGates() {
        XCTAssertTrue(AgentSessionCaps.of(AgentKind.claude).takesLineWhileWorking)
        XCTAssertTrue(AgentSessionCaps.of(AgentKind.claude).takesInterrupt)
        XCTAssertFalse(AgentSessionCaps.of(AgentKind.codex).takesLineWhileWorking)
        XCTAssertFalse(AgentSessionCaps.of(AgentKind.codex).takesInterrupt)
    }

    /// Analytics' caption names the agents whose transcripts record no
    /// context breakdown, from the capability rows; nil when every one does.
    func testContextNotMeasuredCaption() {
        XCTAssertEqual(AgentSessionCaps.contextNotMeasuredCaption(), "Not measured for Codex, OpenCode, Antigravity and Copilot sessions.")
        let all = AgentSessionCaps(midturnInput: false, phoneInput: false, permissionWait: false, idleSignal: false,
                                   elicitation: false, analyticsContext: true)
        XCTAssertNil(AgentSessionCaps.contextNotMeasuredCaption { _ in all })
        XCTAssertEqual(AgentSessionCaps.contextNotMeasuredCaption { $0 == .codex ? .of($0) : all },
                       "Not measured for Codex sessions.")
    }
    func testSubscriptionCapabilitiesMatchPublishedContracts() throws {
        let legacy = AgentKind.claude.session.subscriptionUsage
        XCTAssertEqual(legacy.title, "Claude")
        XCTAssertEqual(legacy.layout, .compact)
        XCTAssertFalse(legacy.scopedIdentity)
        XCTAssertTrue(legacy.retainsSavedLimits)
        XCTAssertTrue(legacy.legacyDurations)
        XCTAssertTrue(legacy.suppliesSurfaceBreakdown)
        XCTAssertTrue(legacy.sendsNotifications)
        XCTAssertEqual(PlanUsageProvider.claude.subscription.title, legacy.title)

        let scoped = AgentKind.codex.session.subscriptionUsage
        XCTAssertEqual(scoped.title, "Codex")
        XCTAssertEqual(scoped.layout, .grouped)
        XCTAssertTrue(scoped.scopedIdentity)
        XCTAssertFalse(scoped.retainsSavedLimits)
        XCTAssertFalse(scoped.legacyDurations)
        XCTAssertFalse(scoped.suppliesSurfaceBreakdown)
        XCTAssertFalse(scoped.sendsNotifications)
        XCTAssertEqual(PlanUsageProvider.codex.subscription.title, scoped.title)

        var withoutPlan: [String] = []
        for kind in AgentKind.allCases {
            let row = try XCTUnwrap(AgentFixtures.row(kind.rawValue), kind.rawValue)
            guard row.hasPlanUsage else {
                // No plan contract to show: no plan surface lists the agent.
                XCTAssertNil(PlanUsageProvider(rawValue: kind.rawValue), kind.rawValue)
                XCTAssertFalse(PlanUsageProvider.allCases.contains { $0.rawValue == kind.rawValue }, kind.rawValue)
                let screen = PlansScreenPresentation(statuses: [:], now: Date())
                XCTAssertFalse(screen.providers.contains { $0.id.rawValue == kind.rawValue }, kind.rawValue)
                withoutPlan.append(kind.rawValue)
                continue
            }
            let usage = kind.session.subscriptionUsage
            // An agent without a plan contract reads as an empty compact card titled by its id.
            XCTAssertEqual(usage.title, row.planTitle.isEmpty ? kind.rawValue : row.planTitle, kind.rawValue)
            XCTAssertEqual(usage.layout == .grouped ? "grouped" : "compact", row.planLayout.isEmpty ? "compact" : row.planLayout, kind.rawValue)
            XCTAssertEqual(usage.scopedIdentity ? "identity_scoped" : "legacy", row.planStorage.isEmpty ? "legacy" : row.planStorage,
                           kind.rawValue)
            XCTAssertEqual(usage.defaultQuotaBucket, row.planDefaultBucket, kind.rawValue)
            XCTAssertEqual(usage.suppliesSurfaceBreakdown, row.planSurfaceBreakdown, kind.rawValue)
            XCTAssertEqual(usage.sendsNotifications, row.planNotify, kind.rawValue)
            XCTAssertEqual(usage.tint, row.tint, kind.rawValue)
            XCTAssertEqual(usage.icon, row.icon, kind.rawValue)
        }
        XCTAssertEqual(withoutPlan, ["opencode", "copilot"], "the others keep the checks above")
    }

}
