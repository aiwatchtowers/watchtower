import AppKit
@testable import ChatUI
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The tuning session panel beside the Analytics pane (spec 2026-11-28
/// §2.3, mockup `docs/design/mockups/tuning-session/`): the real
/// `TuningSessionPanel` in its four states inside the pane's `PanelSplit`,
/// the pane's real header on the left. The running state's Workchat is laid
/// out as `SessionChatView` lays it out (feed, hairline, composer) over
/// synthetic lines, as `WorkchatPolishRealShotFixtures` does: the live view
/// needs a running session host. Everything is synthetic.
@MainActor
enum TuningSessionShotFixtures {
    enum State: String, CaseIterable {
        case running, starting
        case startFailed = "start-failed"
        case notRunning = "not-running"
        /// The session ended with `finish_session`: only New Tuning Session.
        case finished

        var panel: TuningPanelState {
            switch self {
            case .running: .running(1)
            case .starting: .starting
            case .startFailed: .failed(TuningChatTexts.startFailed("your organization doesn't allow Codex."))
            case .notRunning: .notRunning(1)
            case .finished: .finished(1)
            }
        }
    }

    static let widthKey = "designShots.tuningSessionPanelWidth"

    static func cleanUp() {
        UserDefaults.standard.removeObject(forKey: widthKey)
    }

    static var shots: [DesignShot] {
        State.allCases.map { state in
            DesignShot(name: "tuning-session-\(state.rawValue)", size: NSSize(width: 1040, height: 620)) {
                screen(state)
            }
        } + [
            DesignShot(name: "tuning-session-analytics-header", size: NSSize(width: 900, height: 58)) {
                do {
                    return AnyView(header(try overview(), tuneOn: false)
                        .padding(Spacing.large)
                        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                        .detailBackground())
                } catch {
                    return DesignShotFixtures.failure(error)
                }
            },
            DesignShot(name: "tuning-session-statistics-codex-caption", size: NSSize(width: 900, height: 590)) {
                statistics()
            }
        ]
    }

    static func screen(_ state: State) -> AnyView {
        do {
            let overview = try overview()
            let width = PanelSplitWidth(key: widthKey, range: 360...720, ideal: 460)
            return AnyView(PanelSplit(isPanelShown: true, width: width) {
                VStack(alignment: .leading, spacing: Spacing.page) {
                    header(overview, tuneOn: true)
                    SectionHeader(title: "Statistics", systemImage: "chart.bar")
                    AgentAnalyticsContextView(context: overview.context, unmeasured: .some, actions: actions)
                }
                .padding(Spacing.large)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .detailBackground()
            } panel: {
                TuningSessionPanel(state: state.panel, agent: "Claude Code", hasStoredSession: false, onOpenTerminal: { _ in },
                                   onNewSession: {}, onTune: {}, onRetry: {}, workchat: { _ in TuningWorkchatShot() })
                .panelBackground()
            })
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    /// The Statistics blocks with Codex sessions in the period: the Context
    /// and Skills blocks carry main's caption "Not measured for Codex
    /// sessions." (ask #1132).
    static func statistics() -> AnyView {
        do {
            let overview = try overview()
            return AnyView(VStack(alignment: .leading, spacing: Spacing.page) {
                header(overview, tuneOn: false)
                SectionHeader(title: "Statistics", systemImage: "chart.bar")
                AgentAnalyticsContextView(context: overview.context, unmeasured: .some, actions: actions)
                AgentAnalyticsSkillsView(skills: overview.skills, unmeasured: .some)
            }
            .frame(maxWidth: 900, alignment: .leading)
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .detailBackground())
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static var actions: AgentAnalyticsActions {
        AgentAnalyticsActions(turnOn: {}, openSession: { _ in }, openTarget: { _ in }, openFile: { _ in },
                              openAsks: {}, tune: {}, asksWaiting: false)
    }

    /// The pane's header over the fixture report: a 7-day period with both
    /// agents in it, so the agent filter shows.
    static func header(_ overview: AgentReportOverview, tuneOn: Bool) -> AgentAnalyticsHeaderView {
        AgentAnalyticsHeaderView(overview: overview, period: .constant(.week), agent: .constant(.all), tuneOn: tuneOn,
                                 showsAgentPicker: AgentAnalyticsFormat.showsAgentPicker(overview, filter: .all)) {}
    }

    /// `agent-report-overview` moved to the mockups' week, with Claude Code
    /// and Codex sessions in it.
    static func overview() throws -> AgentReportOverview {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: fixture("agent-report-overview")) as? [String: Any])
        json["since"] = "2026-10-27T00:00:00Z"
        json["until"] = "2026-11-03T00:00:00Z"
        json["agents"] = ["claude", "codex"]
        json["agent_filter"] = ["claude", "codex"]
        return try JSONDecoder().decode(AgentReportOverview.self, from: JSONSerialization.data(withJSONObject: json))
    }

    nonisolated private static func fixture(_ name: String) throws -> Data {
        let tests = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        return try Data(contentsOf: tests.appendingPathComponent("Core/Fixtures/\(name).json"))
    }

    static let now = WorkchatPolishRealShotFixtures.now

    /// The mockup's exchange: the owner asks, the agent reads, then says a
    /// direct edit is unmeasured before it makes one.
    static var entries: [SessionFeedEntry] {
        let lines: [(owner: Bool, text: String)] = [
            (true, "Skills: 5 used, 31 never. Let's tune."),
            (false, "The plugin brings 12 skills; you used 4 in 90 days. I can copy those 4 into `~/.claude/skills` "
                + "now. That's a direct edit, so Watchtower won't measure it or roll it back. Go ahead?")
        ]
        return lines.enumerated().map { index, line in
            SessionFeedEntry(id: "t\(index)", kind: line.owner ? "owner" : "agent",
                             at: now - TimeInterval(120 - 60 * index), text: line.text)
        }
    }
}

/// The running state's Workchat as `SessionChatView` lays it out: the feed,
/// a hairline, the composer.
@MainActor
private struct TuningWorkchatShot: View {
    @State private var model = WorkchatPolishRealShotFixtures.model()

    var body: some View {
        VStack(spacing: 0) {
            feed
            Divider()
            WorkchatComposer(model: model, working: false)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private var feed: some View {
        let workchatFeed = WorkchatFeed(entries: TuningSessionShotFixtures.entries, markdown: SessionFeedMarkdownCache(),
                                        expandedEvents: []) { _ in }
        var context = workchatFeed.context()
        var follow = ChatFeedFollow(conversationID: 1)
        follow.anchorsBottom = true
        context.follow = follow
        return ChatUI.ChatFeedView(messages: workchatFeed.messages, context: context, reader: .none)
            .macChatStyle(hooks: .app, look: .workchat)
    }
}
