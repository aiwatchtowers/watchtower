import SwiftUI
import WatchtowerCore

/// One terminal session in the panel: its state dot, its state label
/// ("Stopped", "Not running · 5m"; a standalone terminal's plain caption),
/// a workbench session's report line ("#314 · 14/15 · PR #147 open"),
/// where its agent works (#565), and the target it works on. A workbench's
/// rows also count the session's open asks and offer "▸ N closed"; that
/// button sits outside the row's open click, which would start the session.
struct TerminalSessionRow: View {
    let row: SessionSwitcherPresentation.Row
    let actions: SessionRowActions
    var openAsks = 0
    /// The session report's line (`WorkbenchesViewModel.reportLine`); a
    /// standalone terminal has none.
    var reportLine: String?
    /// The line's mini progress bar (`WorkbenchesViewModel.reportProgress`).
    var reportProgress: Double?
    /// The bar's merged share after the done share
    /// (`WorkbenchesViewModel.reportMergedProgress`, board #986); 0 = the
    /// plain bar.
    var reportMergedProgress: Double = 0
    var closedAsks: OwnerAskClosedButton?
    /// Deletes the row at once with Undo; set only when its agent is not
    /// working (`SessionDeletePolicy.isQuick`, board #480). VoiceOver offers
    /// it as an action; the ✕ shows while `showsDelete`.
    var quickDelete: (() -> Void)?
    /// A click on the ✕ (not VoiceOver's action) hands the keyboard to the
    /// sessions panel first, so ⌘⌫ goes on from the neighbour.
    var deleteButtonTakesKeyboard: (() -> Void)?
    /// The row is hovered or under the panel cursor.
    var showsDelete = false
    /// The panel has the keyboard and its cursor is on this row.
    var hasCursor = false
    /// The mode a workbench agent session opens in (#711): `.terminal` or
    /// `.chat` (Workchat); nil = no glyph (a standalone terminal or a shell).
    var opensIn: WorkspaceView?
    /// The session's bench folder on a bench of several (spec 2026-11-18
    /// §6.2, `SessionNestingPresentation.folderLabel`); nil on a one-folder
    /// bench, whose rows look as they did.
    var folderLabel: String?
    /// An agent's message may still sit typed in the session's prompt
    /// (§6.6): the state line says so in the warning tone.
    var messageInPrompt = false

    /// The report line at its narrowest: its bar and an ellipsis. Text alone
    /// claims it can shrink to nothing, and the closed-asks button would
    /// take that room.
    private static let detailTextMinWidth: CGFloat = 42

    private var session: TerminalSession { row.session }

    /// The details line has text to show. A running standalone terminal has
    /// none: its row stays one line, the controls beside the title. Lists
    /// the fields `opener` draws; a new one there is added here too.
    private var hasDetailText: Bool {
        row.caption != nil || row.place != nil || row.badge != nil || row.agentTag != nil || opensIn != nil
            || folderLabel != nil
    }

    var body: some View {
        // The panel's row (`PanelSessionRow`, shared with the Inbox): the
        // dot column, the title, the details line and the trailing controls.
        PanelSessionRow(
            title: session.title,
            isSelected: false,
            showsDetails: hasDetailText,
            titleModifier: TitleLineOpens(session: session, row: row, actions: actions) { accessibleOpener },
            detailsModifier: DetailsLineOpens(session: session, row: row, actions: actions)
        ) {
            SessionLiveDot(state: row.state)
                // The state label reads the state out.
                .accessibilityHidden(row.showsStateLabel)
        } details: {
            opener
        } trailing: {
            trailingControls
        }
        .overlay {
            if hasCursor {
                RoundedRectangle(cornerRadius: 5)
                    .strokeBorder(Color.accentColor, lineWidth: 2)
                    .padding(-3)
                    .allowsHitTesting(false)
            }
        }
        .listRowSeparator(.hidden)
        .contextMenu { TerminalSessionRowMenu(session: session, actions: actions) }
    }

    /// The ask counts, Review Branch and the ✕: buttons of their own, outside
    /// the open click.
    @ViewBuilder private var trailingControls: some View {
        if openAsks > 0 {
            Text("\(openAsks)")
                .font(.caption2.weight(.semibold))
                .padding(.horizontal, Spacing.small)
                .background(Fill.on, in: Capsule())
                .help("\(openAsks) open ask\(openAsks == 1 ? "" : "s")")
                .accessibilityLabel("\(openAsks) open ask\(openAsks == 1 ? "" : "s")")
        }
        if let closedAsks {
            // The one wide control here, and it does not shrink: a narrow
            // panel gets "▸ N", the narrowest none while the icons show, so
            // the row never runs past the panel's edge. The priority offers
            // it the room before the details text, which truncates.
            ViewThatFits(in: .horizontal) {
                closedAsks
                closedAsks.short.accessibilityLabel(ClosedAskListCopy.entryLabel(closedAsks.count))
                Color.clear.frame(width: 0, height: 0)
            }
            .layoutPriority(1)
        }
        if showsDelete {
            hoverButtons
        } else {
            // Laid out unseen with no width: the line keeps the buttons'
            // height, so hovering never grows the row under the pointer.
            HStack(spacing: Spacing.small) { hoverButtons }
                .fixedSize()
                .hidden()
                .frame(width: 0)
        }
    }

    /// Review Branch on a Ready-to-check row and the ✕, shown on hover.
    /// Icons only: a text button does not shrink, and beside the ask counts
    /// it pushed the row past the panel's edge (board #1475).
    @ViewBuilder private var hoverButtons: some View {
        if row.state.kind == .readyToCheck, session.projectID != nil, let reviewChanges = actions.reviewChanges {
            Button { reviewChanges(session) } label: {
                Image(systemName: "plus.forwardslash.minus")
                    .foregroundStyle(.secondary)
            }
            .buttonStyle(.borderless)
            .help("Review Branch")
            .accessibilityLabel("Review Branch")
        }
        if let quickDelete {
            SessionRowDeleteButton {
                deleteButtonTakesKeyboard?()
                quickDelete()
            }
        }
    }

    /// The details under the title: the state label and report line (or a
    /// standalone terminal's caption), place, badge, agent tag and the mode
    /// glyph.
    private var opener: some View {
        HStack(spacing: 6) {
            VStack(alignment: .leading, spacing: 1) {
                if row.showsStateLabel, let caption = row.caption {
                    stateLine(caption)
                    if let reportLine {
                        HStack(spacing: 4) {
                            if let reportProgress, reportMergedProgress > 0 {
                                SessionProgressMiniBar(done: reportProgress, merged: reportMergedProgress)
                                    .frame(width: 32)
                                    .accessibilityLabel("Progress")
                            } else if let reportProgress {
                                ProgressView(value: reportProgress)
                                    .progressViewStyle(.linear)
                                    .controlSize(.mini)
                                    .frame(width: 32)
                                    .accessibilityLabel("Progress")
                            }
                            Text(reportLine)
                                .font(.caption2)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                                .truncationMode(.tail)
                        }
                    }
                } else if let caption = row.caption {
                    // A standalone terminal's caption repeats the dot's label
                    // for VoiceOver, except a not started one's age.
                    Text(caption)
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .accessibilityHidden(row.state.kind != .notStarted)
                }
                placeLine
                if let badge = row.badge {
                    Text(badge).font(.caption2).foregroundStyle(.secondary)
                }
                if let tag = row.agentTag { OutlineTag(text: tag) }
            }
            .frame(minWidth: Self.detailTextMinWidth, alignment: .leading)
            Spacer(minLength: 0)
            if let opensIn {
                Image(systemName: opensIn.icon)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .help("Opens in \(opensIn.title)")
                    .accessibilityLabel("Opens in \(opensIn.title)")
            }
        }
    }

    /// The state label, a parent's `· N sub-sessions` (not over a goal's
    /// fold, which counts them) and, while an agent's message sits in the prompt, its warning (§6.5, §6.6).
    private func stateLine(_ caption: String) -> some View {
        HStack(spacing: Spacing.small) {
            SessionStateLabel(state: row.state, caption: caption)
            if row.countsSubSessions, let suffix = SessionNestingPresentation.subSessionsSuffix(row.state.liveSubSessions) {
                Text(suffix).font(.caption2).foregroundStyle(.secondary).lineLimit(1)
            }
            if messageInPrompt {
                Text(SessionNestingPresentation.promptWaiting)
                    .font(.caption2)
                    .foregroundStyle(Tone.warning)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
        }
    }

    /// Where the agent works, after its folder on a bench of several.
    @ViewBuilder private var placeLine: some View {
        if let folderLabel {
            HStack(spacing: Spacing.small) {
                SessionFolderLabel(name: folderLabel)
                if let place = row.place {
                    Text("·").font(.caption2).foregroundStyle(.tertiary).accessibilityHidden(true)
                    SessionPlaceLine(label: place)
                }
            }
        } else if let place = row.place {
            SessionPlaceLine(label: place)
        }
    }

    /// VoiceOver gets one named session control while the visible title
    /// and details open independently of the closed-asks button. The control
    /// sits on the title line; the details line is hidden from VoiceOver.
    private var accessibleOpener: some View {
        VStack(alignment: .leading) {
            SessionLiveDot(state: row.state)
                // The state label reads the state out.
                .accessibilityHidden(row.showsStateLabel)
            Text(session.title)
            if hasDetailText { opener }
        }
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(hasCursor ? [.isButton, .isSelected] : .isButton)
        .accessibilityAction { actions.open(session) }
        .accessibilityActions {
            if let quickDelete { Button("Delete session", action: quickDelete) }
        }
    }
}

/// The dot and the title across the row's whole width; VoiceOver reads
/// it as the row's one named open control (`accessibleOpener`).
private struct TitleLineOpens<Opener: View>: ViewModifier {
    let session: TerminalSession
    let row: SessionSwitcherPresentation.Row
    let actions: SessionRowActions
    @ViewBuilder let opener: () -> Opener

    func body(content: Content) -> some View {
        content
            .opensSession(session, row: row, actions: actions)
            .accessibilityRepresentation { opener() }
    }
}

/// The details line opens the session too; VoiceOver skips it (the title
/// line reads it out).
private struct DetailsLineOpens: ViewModifier {
    let session: TerminalSession
    let row: SessionSwitcherPresentation.Row
    let actions: SessionRowActions

    func body(content: Content) -> some View {
        content
            .opensSession(session, row: row, actions: actions)
            .accessibilityHidden(true)
    }
}

extension View {
    /// A click opens the session (a not running one starts); both lines of
    /// the row carry it with its tooltip, its buttons do not.
    func opensSession(
        _ session: TerminalSession,
        row: SessionSwitcherPresentation.Row,
        actions: SessionRowActions
    ) -> some View {
        opensOnClick(session, actions: actions)
            .help(row.state.live ? session.title : "Not running — click to start")
    }

    /// The click alone: the layer behind the panel's row
    /// (`SessionsPanelSessionRow`), which needs no tooltip.
    func opensOnClick(_ session: TerminalSession, actions: SessionRowActions) -> some View {
        contentShape(Rectangle())
            .simultaneousGesture(TapGesture().onEnded { actions.open(session) })
    }
}

/// A session's state dot (`SessionStatePresentation`): its kind's colour,
/// filled while its process runs and a ring when not — the panel's rows,
/// both session switchers and the go-to palette draw the same one. Its
/// accessibility label is the state's caption.
struct SessionLiveDot: View {
    let state: SessionSwitcherPresentation.State

    var body: some View {
        // Background agents run: the dot pulses.
        PulsingSymbol(SessionStatePresentation.isRing(state) ? "circle" : "circle.fill",
                      font: .system(size: IconSize.stateDot),
                      color: SessionStatePresentation.color(for: state).color,
                      isActive: SessionStatePresentation.pulses(state))
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(SessionStatePresentation.caption(for: state))
    }
}

/// A session's state glyph and caption ("? Waiting for you · ask #12"),
/// where a site has room for more than the dot: the panel row, the session
/// strip, the header switcher button and its popover rows. One accessibility
/// element reading the caption; a session the Mac cannot watch ("Working ·
/// not watched", U6) names the reason in its tooltip.
struct SessionStateLabel: View {
    let state: SessionSwitcherPresentation.State
    /// The row's caption (with a not started session's age), else the
    /// state's own.
    var caption: String?

    var body: some View {
        let text = caption ?? SessionStatePresentation.caption(for: state)
        HStack(spacing: 3) {
            if let glyph = SessionStatePresentation.glyph(for: state) {
                Image(systemName: glyph)
                    .font(.system(size: 8, weight: .semibold))
                    .foregroundStyle(SessionStatePresentation.color(for: state).color)
                // The ask count beside `questionmark` / `checklist`, never a 0 beside `person.2.fill`.
                if state.kind == .working || (state.kind == .background && state.openAsks > 0) {
                    Text("\(state.openAsks)")
                        .font(.caption2.weight(.semibold))
                        .foregroundStyle(SessionStatePresentation.color(for: state).color)
                }
            }
            Text(text)
                .font(.caption2)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.tail)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(text)
        .help(SessionStatePresentation.watchIssueHelp(for: state) ?? "")
    }
}

extension SessionStatePresentation.Tone {
    /// The system colour of a state's tone, light and dark.
    var color: Color {
        switch self {
        case .green: .green
        case .orange: .orange
        case .blue: .blue
        case .red: .red
        case .purple: .purple
        case .secondary: .secondary
        }
    }
}

/// The submenu's items: a checkmark on the current one, a group as a
/// submenu whose first item is the group itself.
private struct SessionTargetMenuItems: View {
    let items: [SessionTargetMenu.Item]
    let choose: (Int64?) -> Void

    var body: some View {
        ForEach(Array(items.enumerated()), id: \.offset) { _, item in
            switch item {
            case let .none(checked):
                entry(SessionTargetMenu.noneTitle, checked: checked) { choose(nil) }
            case let .target(id, title, checked, children):
                if children.isEmpty {
                    entry(title, checked: checked) { choose(id) }
                } else {
                    Menu(title) { Self(items: children, choose: choose) }
                }
            }
        }
    }

    private func entry(_ title: String, checked: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            if checked {
                Label(title, systemImage: "checkmark")
            } else {
                Text(title)
            }
        }
    }
}

/// A session row's mini bar with a merged share (board #986): the done share
/// in the accent colour, then the merged share lighter, on the track.
private struct SessionProgressMiniBar: View {
    /// 0...1.
    let done: Double
    /// 0...1; done + merged is capped at the bar's end.
    let merged: Double

    var body: some View {
        GeometryReader { geo in
            ZStack(alignment: .leading) {
                Capsule().fill(Fill.card)
                Capsule().fill(Fill.on)
                    .frame(width: geo.size.width * min(1, max(0, done + merged)))
                Capsule().fill(Color.accentColor)
                    .frame(width: geo.size.width * min(1, max(0, done)))
            }
        }
        .frame(height: 4)
        .accessibilityElement(children: .ignore)
        .accessibilityValue(SessionReportPresentation.miniBarValue(done: done, merged: merged))
    }
}

/// A session row's context menu (its own view so tests can read it): an
/// agent's actions — Session Target, Clean Up…, Review Branch, Open in —
/// only on a workbench agent row; a shell (spec 2026-11-27 rules 5–6) and a
/// standalone terminal get Rename… and Delete… as any session does.
struct TerminalSessionRowMenu: View {
    let session: TerminalSession
    let actions: SessionRowActions

    var body: some View {
        Button("Rename…") { actions.rename(session) }
        if let projectID = session.projectID, session.kind.isAgent, let setTarget = actions.setTarget {
            Menu(SessionTargetMenu.title) {
                SessionTargetMenuItems(
                    items: SessionTargetMenu.items(roots: actions.targetRoots(projectID), current: session.targetID)
                ) { setTarget(session, $0) }
            }
        }
        if session.projectID != nil, session.kind.isAgent, let cleanUp = actions.cleanUp {
            Button("Clean Up…") { cleanUp(session) }
        }
        // A placed session's folder is its worktree (spec 2026-10-14
        // §7, D9); shown only while the directory exists.
        if session.worktreeBranch != nil, FileManager.default.fileExists(atPath: session.folderPath) {
            Button("Show Worktree in Finder") {
                NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: session.folderPath)])
            }
        }
        if session.projectID != nil, session.kind.isAgent, let reviewChanges = actions.reviewChanges {
            Button("Review Branch") { reviewChanges(session) }
        }
        if session.projectID != nil, session.kind.isAgent, let openIn = actions.openIn, !actions.isWithWatchman(session) {
            Button("Open in Terminal") { openIn(session, false) }
            Button("Open in Workchat") { openIn(session, true) }
        }
        Divider()
        Button("Delete…", role: .destructive) { actions.delete(session) }
    }
}
