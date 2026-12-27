import SwiftUI
import WatchtowerCore

/// The session strip's status chip (spec 2026-12-09 workbench-header-compact
/// §3): the state's glyph, its ask count and a short word ("Ask #12",
/// "2 agents", "Idle") in place of the full caption, which is the tooltip.
/// A click opens what is inside the state — the background work, the
/// session's open asks and its sub-sessions; with nothing inside it is a
/// plain label.
struct SessionStatusChip: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let session: TerminalSession
    /// The strip's own pane: "Show in Workchat" opens the Workchat there,
    /// never in the other split slot (header spec 2026-10-20, call 8).
    let pane: WorkspacePane
    @State private var showsPopover = false

    var body: some View {
        let state = vm.sessionState(session)
        let content = vm.statusPopoverContent(session: session, projectID: project.id)
        Group {
            if content.isEmpty {
                SessionStatusChipLabel(state: state, opens: false)
            } else {
                Button {
                    showsPopover.toggle()
                } label: {
                    SessionStatusChipLabel(state: state, opens: true)
                }
                .buttonStyle(.borderless)
                .popover(isPresented: $showsPopover, arrowEdge: .bottom) {
                    SessionStatusPopover(vm: vm, project: project, sessionID: session.id, pane: pane,
                                         content: content) {
                        showsPopover = false
                    }
                    .popoverSurface()
                }
            }
        }
        // The popover hangs on the Button, which goes away with the last
        // ask or child; drop the flag then so the next one does not pop
        // the popover open by itself.
        .onChange(of: content.isEmpty) { _, empty in
            if empty { showsPopover = false }
        }
        .help(SessionStatePresentation.chipHelp(for: state))
        .accessibilityLabel(SessionStatePresentation.chipHelp(for: state))
    }
}

/// The chip's face: glyph, ask count, short caption, a chevron when it opens.
struct SessionStatusChipLabel: View {
    let state: SessionSwitcherPresentation.State
    let opens: Bool

    var body: some View {
        let tone = SessionStatePresentation.color(for: state).color
        HStack(spacing: Spacing.tight) {
            if let glyph = SessionStatePresentation.glyph(for: state) {
                Image(systemName: glyph)
                    .font(.system(size: IconSize.chevron, weight: .semibold))
                    .foregroundStyle(tone)
                if state.kind == .working || (state.kind == .background && state.openAsks > 0) {
                    Text("\(state.openAsks)")
                        .font(.caption2.weight(.semibold))
                        .foregroundStyle(tone)
                }
            }
            if state.watchIssue != nil {
                Image(systemName: "exclamationmark.triangle")
                    .font(.caption2)
                    .foregroundStyle(.orange)
            }
            Text(SessionStatePresentation.shortCaption(for: state))
                .font(.caption2)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            if opens {
                Image(systemName: "chevron.down")
                    .font(.system(size: IconSize.chevron, weight: .semibold))
                    .foregroundStyle(.secondary)
            }
        }
        .fixedSize()
        .contentShape(Rectangle())
        .accessibilityElement(children: .ignore)
    }
}

/// The chip's popover: the full caption, then each part of the state with
/// where it leads — the Workchat for background work, the ask, the
/// sub-session.
struct SessionStatusPopover: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let sessionID: Int64
    let pane: WorkspacePane
    let content: SessionStatusPopoverPresentation.Content
    let dismiss: () -> Void

    /// The popover's width; its height grows with its rows up to
    /// `maxHeight`, then scrolls.
    static let width: CGFloat = 320
    static let maxHeight: CGFloat = 420

    /// The session's running agents by name, read from its live feed when
    /// the popover opens; empty until then (the count line shows).
    @State var agents: [SessionStatusPopoverPresentation.Agent] = []

    var body: some View {
        ScrollView {
            sections
                .padding(Spacing.medium)
                .frame(width: Self.width, alignment: .leading)
        }
        .frame(width: Self.width)
        .frame(maxHeight: Self.maxHeight)
        .fixedSize(horizontal: false, vertical: true)
        .task(id: content.background != nil) {
            if content.background == nil {
                agents = []
            } else {
                let read = await vm.backgroundAgents(sessionID: sessionID)
                // A read a newer task replaced must not land over its answer.
                if !Task.isCancelled { agents = read }
            }
        }
    }

    private var sections: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(content.caption).font(.callout.weight(.semibold))
            if let error = content.error {
                section("Error") {
                    Text(error).font(.caption).fixedSize(horizontal: false, vertical: true)
                    if let failedAt = content.failedAt {
                        Text("Stopped at \(failedAt.formatted(date: .omitted, time: .shortened))")
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                    }
                }
            }
            if let issue = content.watchIssue {
                section("Not watched") {
                    Text(issue).font(.caption).fixedSize(horizontal: false, vertical: true)
                }
            }
            if let background = content.background {
                section("In the background") {
                    ForEach(agents) { agent in
                        HStack(spacing: Spacing.small) {
                            VStack(alignment: .leading, spacing: 0) {
                                Text(agent.name).lineLimit(1).truncationMode(.tail)
                                if let doing = agent.doing {
                                    Text(doing)
                                        .font(.caption2)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(1)
                                        .truncationMode(.tail)
                                }
                            }
                            Spacer(minLength: Spacing.regular)
                            if let startedAt = agent.startedAt {
                                Text(startedAt, style: .relative)
                                    .font(.caption2.monospacedDigit())
                                    .foregroundStyle(.secondary)
                                    .fixedSize()
                            }
                        }
                        .font(.caption)
                    }
                    row(background, action: "Show in Workchat", disabled: Self.workchatOnScreen(
                        sessionID: sessionID, layout: vm.layout(projectID: project.id))
                        && vm.coveredPane(projectID: project.id) != .sessionChat(sessionID)) {
                        Task { await vm.showSession(sessionID, workchat: true, inPane: pane, projectID: project.id) }
                    }
                }
            }
            if !content.asks.isEmpty {
                section("Waiting for you") {
                    ForEach(content.asks, id: \.id) { ask in
                        row("#\(ask.id) \(ask.title)", action: "Open") {
                            Task { await vm.showAsk(ask.id, projectID: project.id) }
                        }
                    }
                }
            }
            if !content.children.isEmpty {
                section("Sub-sessions") {
                    ForEach(content.children, id: \.id) { child in
                        HStack(spacing: Spacing.small) {
                            SessionLiveDot(state: child.state)
                            Text(child.title).lineLimit(1).truncationMode(.middle)
                            SessionStateLabel(state: child.state).layoutPriority(-1)
                            Spacer(minLength: Spacing.regular)
                            Button("Go to") {
                                dismiss()
                                Task { await vm.goToChildSession(id: child.id, projectID: project.id) }
                            }
                            .buttonStyle(.kitQuiet)
                            .fixedSize()
                        }
                        .font(.caption)
                    }
                }
            }
        }
    }

    private func section(_ title: String, @ViewBuilder rows: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(title.uppercased())
                .font(.caption2.weight(.semibold))
                .foregroundStyle(.secondary)
            rows()
        }
    }

    /// The session's Workchat is already a pane: the action would only swap
    /// the panes (the strip's mode button disables the same case). Nor is
    /// there one to show while Watchman has the session.
    static func workchatOnScreen(sessionID: Int64, layout: WorkspaceLayout) -> Bool {
        layout.visiblePanes.contains(.sessionChat(sessionID)) || layout.isWithWatchman(sessionID)
    }

    private func row(_ text: String,
                     action title: String,
                     disabled: Bool = false,
                     perform: @escaping () -> Void) -> some View {
        HStack(spacing: Spacing.small) {
            Text(text).lineLimit(1).truncationMode(.tail)
            Spacer(minLength: Spacing.regular)
            Button(title) {
                dismiss()
                perform()
            }
            .buttonStyle(.kitQuiet)
            .disabled(disabled)
            .fixedSize()
        }
        .font(.caption)
    }
}
