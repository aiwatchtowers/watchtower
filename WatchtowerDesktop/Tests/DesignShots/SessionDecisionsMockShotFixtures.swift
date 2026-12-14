import AppKit
import DesignKit
import SwiftUI
@testable import WatchtowerDesktop

/// The session decisions journal (spec 2026-12-04), design only: the list in
/// a session's Session tab, on a target panel and workbench-wide, its empty
/// state, and the embedded Discuss chat open on one decision. Static sample
/// data; no production view or model is used. `rows` is the fixture the
/// built screen's shot reuses.
enum SessionDecisionsMockShotFixtures {
    // MARK: - Copy

    static let allFilter = "All"
    static let withYouFilter = "With you"
    static let watchmanFilter = "Watchman"
    static let agentFilter = "Agent itself"
    static let removedSession = "session removed"
    static let discuss = "Discuss"
    static let emptyTitle = "No decisions yet"
    static let emptyDetail = "When the agent picks something you did not spell out, it lands here with why and what happens if it is wrong."

    enum Who: String {
        case owner = "You", watchman = "Watchman", agent = "Agent"

        var tone: Color {
            switch self {
            case .owner: Tone.status("blue")
            case .watchman: Tone.status("purple")
            case .agent: Tone.status("gray")
            }
        }
    }

    enum Source: Equatable {
        case none
        case ask(Int)
        case quote(String)
    }

    struct Row: Identifiable {
        let id: Int
        let who: Who
        let decision: String
        let why: String
        let ifWrong: String
        let source: Source
        let time: String
        let target: String?
        /// The session's name; nil is a session that was removed.
        let session: String?
    }

    static let rows: [Row] = [
        Row(id: 1, who: .agent, decision: "Lock file is created 0600",
            why: "the app is single-user", ifWrong: "a second user gets a permission error",
            source: .none, time: "10:42", target: "#2617", session: "Session 7"),
        Row(id: 2, who: .owner, decision: "The Learn card links to the projects tab",
            why: "it is the one place every workbench is listed", ifWrong: "the link opens an empty page for a new user",
            source: .ask(1801), time: "11:05", target: "#2619", session: "Session 7"),
        Row(id: 3, who: .agent, decision: "Keep the old export format for one more release",
            why: "two integrations still read it", ifWrong: "the old format lingers and doubles the tests",
            source: .none, time: "11:31", target: "#2617", session: "Session 7"),
        Row(id: 4, who: .owner, decision: "Skip the Linux build in this change",
            why: "the owner said it is out of scope", ifWrong: "a Linux user finds no installer",
            source: .quote("skip linux, we do it later"), time: "12:08", target: nil, session: "Session 4"),
        Row(id: 5, who: .watchman, decision: "Retry the failed upload once, then report it",
            why: "the twin read the owner's usual rule for flaky uploads", ifWrong: "a real outage is retried needlessly",
            source: .ask(1822), time: "13:20", target: "#2621", session: "Session 4"),
        Row(id: 6, who: .agent, decision: "Cache the list for 30 seconds",
            why: "it is read on every keystroke", ifWrong: "a new row shows up half a minute late",
            source: .none, time: "14:02", target: "#2621", session: nil)
    ]

    static var shots: [DesignShot] {
        [
            DesignShot(name: "session-decisions-session", size: NSSize(width: 640, height: 800)) {
                AnyView(SessionDecisionsMockShot(screen: .session))
            },
            DesignShot(name: "session-decisions-target", size: NSSize(width: 460, height: 560)) {
                AnyView(SessionDecisionsMockShot(screen: .target))
            },
            DesignShot(name: "session-decisions-workbench", size: NSSize(width: 760, height: 640)) {
                AnyView(SessionDecisionsMockShot(screen: .workbench))
            },
            DesignShot(name: "session-decisions-empty", size: NSSize(width: 640, height: 300)) {
                AnyView(SessionDecisionsMockShot(screen: .empty))
            },
            DesignShot(name: "session-decisions-discuss", size: NSSize(width: 440, height: 620)) {
                AnyView(SessionDecisionsMockShot(screen: .discuss))
            }
        ]
    }
}

private enum SessionDecisionFilter: Hashable { case all, withYou, watchman, agent }

@MainActor
struct SessionDecisionsMockShot: View {
    typealias Fixtures = SessionDecisionsMockShotFixtures

    enum Screen { case session, target, workbench, empty, discuss }
    let screen: Screen

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            switch screen {
            case .session: sessionTab
            case .target: targetPanel
            case .workbench: workbenchPage
            case .empty: emptyState
            case .discuss: discussChat
            }
        }
        .font(.callout)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .detailBackground()
    }

    private typealias Counts = (all: Int, withYou: Int, watchman: Int, agent: Int)

    private func counts(_ rows: [Fixtures.Row]) -> Counts {
        (rows.count, rows.filter { $0.who == .owner }.count, rows.filter { $0.who == .watchman }.count,
         rows.filter { $0.who == .agent }.count)
    }

    // MARK: - Session tab

    private var sessionTab: some View {
        let rows = Fixtures.rows.filter { $0.session == "Session 7" }
        return ScrollView {
            VStack(alignment: .leading, spacing: Spacing.wide) {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Text("Session 7").font(.headline)
                    Text("Finished 14:10 · 6 steps done").font(.caption).foregroundStyle(.secondary)
                }
                // The line the report shows above "On you"; it opens the list below.
                HStack(spacing: Spacing.compact) {
                    Image(systemName: "list.bullet.clipboard").foregroundStyle(.secondary)
                    Text("Decisions: \(rows.count) — agent \(counts(rows).agent)").fontWeight(.medium)
                    Spacer(minLength: Spacing.compact)
                    Image(systemName: "chevron.right").font(.caption).foregroundStyle(.tertiary)
                }
                .padding(Spacing.medium)
                .card()
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    SectionHeader(title: "On you", systemImage: "person.crop.circle")
                    Text("Approve the queued settings write").font(.caption).foregroundStyle(.secondary)
                }
                decisionsSection(rows: rows, showSession: false)
            }
            .padding(Spacing.large)
        }
    }

    // MARK: - Target panel

    private var targetPanel: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.large) {
                HStack(spacing: Spacing.compact) {
                    Chip(text: "#2617", color: Tone.status("blue"))
                    Text("Single-user lock file").font(.headline).lineLimit(1)
                }
                decisionsSection(rows: Fixtures.rows.filter { $0.target == "#2617" }, showSession: false,
                                 showTarget: false)
            }
            .padding(Spacing.large)
        }
    }

    // MARK: - Workbench page

    private var workbenchPage: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                HStack(spacing: Spacing.regular) {
                    SectionHeader(title: "Decisions", systemImage: "list.bullet.clipboard", count: 6)
                    Spacer(minLength: Spacing.compact)
                    MenuLabel(text: "All sessions", systemImage: "terminal", color: Tone.status("gray"))
                }
                filterRow(selected: .all, counts: counts(Fixtures.rows))
                rowsList(Fixtures.rows, showSession: true)
            }
            .padding(Spacing.large)
        }
    }

    // MARK: - Empty

    private var emptyState: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            SectionHeader(title: "Decisions", systemImage: "list.bullet.clipboard")
            VStack(spacing: Spacing.regular) {
                Image(systemName: "list.bullet.clipboard")
                    .font(.system(size: IconSize.tile))
                    .foregroundStyle(.tertiary)
                Text(Fixtures.emptyTitle).font(.headline)
                Text(Fixtures.emptyDetail)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: PaneWidth.narrowPage)
            }
            .frame(maxWidth: .infinity)
            .padding(.vertical, Spacing.hero)
            .card()
        }
        .padding(Spacing.large)
    }

    // MARK: - Shared list pieces

    private func decisionsSection(
        rows: [Fixtures.Row], showSession: Bool, showTarget: Bool = true
    ) -> some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            SectionHeader(title: "Decisions", systemImage: "list.bullet.clipboard", count: rows.count)
            filterRow(selected: .all, counts: counts(rows))
            rowsList(rows, showSession: showSession, showTarget: showTarget)
        }
    }

    private func filterRow(selected: SessionDecisionFilter, counts: Counts) -> some View {
        KitSegmentedPicker(
            title: "Who decided",
            selection: .constant(selected),
            segments: [
                KitSegment(value: .all, title: "\(Fixtures.allFilter) \(counts.all)"),
                KitSegment(value: .withYou, title: "\(Fixtures.withYouFilter) \(counts.withYou)"),
                KitSegment(value: .watchman, title: "\(Fixtures.watchmanFilter) \(counts.watchman)"),
                KitSegment(value: .agent, title: "\(Fixtures.agentFilter) \(counts.agent)")
            ]
        )
        .fixedSize()
    }

    private func rowsList(_ rows: [Fixtures.Row], showSession: Bool, showTarget: Bool = true) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(rows) { row in
                SessionDecisionRowMock(row: row, showSession: showSession, showTarget: showTarget)
            }
        }
    }

    // MARK: - Discuss chat

    private var discussChat: some View {
        let row = Fixtures.rows[1]
        return VStack(spacing: 0) {
            HStack(spacing: Spacing.compact) {
                Button {} label: {
                    Label("Back to decisions", systemImage: "chevron.left").font(.caption)
                }
                .buttonStyle(.kitQuiet)
                .fixedSize()
                Spacer(minLength: Spacing.compact)
                Text("Decision 2").font(.caption).foregroundStyle(.secondary).monospacedDigit()
            }
            .padding(.horizontal, Spacing.medium)
            .padding(.vertical, Spacing.regular)
            // The compact card of the decision, pinned under the strip.
            SessionDecisionRowMock(row: row, showSession: false, showTarget: true, compact: true)
                .padding(.horizontal, Spacing.medium)
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Text("You and the agent settled this in ask #1801. The projects tab lists every workbench, "
                        + "so a Learn card that points there always has somewhere to land.")
                    Text("If it is wrong, a user with no workbench yet sees an empty page, and the card promises "
                        + "something that is not there.")
                    Text("What if the user has no workbench?")
                        .padding(.horizontal, Spacing.medium)
                        .padding(.vertical, Spacing.regular)
                        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.container))
                        .frame(maxWidth: .infinity, alignment: .trailing)
                    Text("Then the tab shows its first-run empty state with a Create workbench button, so the link "
                        + "is never a dead end. The risk is only the extra click.")
                }
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(Spacing.large)
            }
            .defaultScrollAnchor(.bottom)
            .frame(maxHeight: .infinity)
            HStack(spacing: Spacing.compact) {
                Text("Ask about this decision…").foregroundStyle(.tertiary).lineLimit(1)
                Spacer(minLength: Spacing.compact)
                Image(systemName: "arrow.up")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(Tone.status("blue"))
                    .frame(width: IconSize.composerLarge, height: IconSize.composerLarge)
            }
            .padding(Spacing.cozy)
            .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.container))
            .padding(Spacing.medium)
        }
    }
}

/// One decision: who chip, the decision, a muted "why · if wrong" line, then
/// source, time, target and Discuss. The compact form (the Discuss card) has
/// no Discuss button.
@MainActor
private struct SessionDecisionRowMock: View {
    typealias Fixtures = SessionDecisionsMockShotFixtures
    let row: Fixtures.Row
    let showSession: Bool
    let showTarget: Bool
    var compact = false

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                Chip(text: row.who.rawValue, color: row.who.tone)
                Text(row.decision).fontWeight(.medium).lineLimit(1)
                Spacer(minLength: Spacing.compact)
                Text(row.time).font(.caption).foregroundStyle(.secondary).monospacedDigit()
            }
            Text("why: \(row.why) · if wrong: \(row.ifWrong)")
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(2)
                .fixedSize(horizontal: false, vertical: true)
            HStack(spacing: Spacing.compact) {
                sourceLabel
                if showSession {
                    if let session = row.session {
                        OutlineTag(text: session)
                    } else {
                        Text(Fixtures.removedSession).font(.caption2).italic().foregroundStyle(.tertiary)
                    }
                }
                if showTarget, let target = row.target {
                    Chip(text: target, color: Tone.status("gray"))
                }
                Spacer(minLength: Spacing.compact)
                if !compact {
                    Button(Fixtures.discuss) {}
                        .buttonStyle(.kitQuiet)
                        .font(.caption)
                }
            }
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.cozy)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }

    @ViewBuilder
    private var sourceLabel: some View {
        switch row.source {
        case .none:
            EmptyView()
        case let .ask(number):
            Text("ask #\(String(number))").font(.caption).foregroundStyle(SyntaxTint.ref)
        case let .quote(words):
            Text("\u{201C}\(words)\u{201D}").font(.caption).italic().foregroundStyle(.secondary).lineLimit(1)
        }
    }
}
