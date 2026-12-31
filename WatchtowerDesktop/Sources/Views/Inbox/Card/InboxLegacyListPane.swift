import SwiftUI
import WatchtowerCore
import ChatUI

/// A legacy list card in the card pane (Inbox redesign P6, mockup §7):
/// Track my threads, Idea finder or Messages shows its items here — today's
/// rows (`InboxListRow`) under their section titles — and an item opens in
/// their place with "‹ <card title>" back to the list. There is no separate
/// list column any more. Escape goes back too; Done, Dismiss, Hide or Snooze
/// on the shown item opens the next one, as mail does, and opening an item
/// marks it read (`ActionStripViewModel.select`).
struct InboxLegacyListPane<EmptyList: View>: View {
    static var identifier: String { "inbox.legacyListPane" }

    let vm: ActionStripViewModel
    /// A proposal's card in the item's pane.
    let proposalCard: (AgentAction) -> MacAgentActionCard
    /// A pending `save_automation` proposal in the item's pane.
    let saveProposal: ((AgentAction) -> SaveAutomationProposalPane)?
    /// The workbenches a card's agent press can go to.
    let workbenches: [Workbench]
    /// A built-in notice's **Retry** (its built-in id).
    let onRetryBuiltin: ((String) -> Void)?
    let onCardAction: (InboxCardCommand) -> Void
    /// The Your day card's pane; nil shows its title and source line.
    let dayPane: ((InboxDayCard) -> InboxDayPane?)?
    /// The idea card; nil shows its title and source line.
    let ideaPane: ((Idea) -> InboxIdeaPane?)?
    let onOpenAutomationRun: ((Int64) -> Void)?
    /// The moment Today starts from; nil is now (design shots fix it).
    let now: Date?
    /// The track card's view model and a custom track's controls; nil
    /// (tests, design shots) shows a track card's title and source line.
    let tracks: TracksViewModel?
    let trackControls: (any CustomTrackControlling)?
    /// The pane when the list has nothing.
    let emptyList: EmptyList
    /// A message card's Reply (`messageReply(_:onPress:)`); nil draws none.
    private(set) var messageReplyContent: (HomeFeedInboxRow) -> InboxRowActionsContent? = { _ in nil }
    private(set) var onMessageReplyPress: (Int, InboxRowPress) -> Void = { _, _ in }

    @Environment(\.inboxCardNavScreens) private var navScreens

    init(
        vm: ActionStripViewModel,
        proposalCard: @escaping (AgentAction) -> MacAgentActionCard,
        saveProposal: ((AgentAction) -> SaveAutomationProposalPane)? = nil,
        workbenches: [Workbench] = [],
        onRetryBuiltin: ((String) -> Void)? = nil,
        onCardAction: @escaping (InboxCardCommand) -> Void,
        dayPane: ((InboxDayCard) -> InboxDayPane?)? = nil,
        ideaPane: ((Idea) -> InboxIdeaPane?)? = nil,
        onOpenAutomationRun: ((Int64) -> Void)? = nil,
        now: Date? = nil,
        tracks: TracksViewModel? = nil,
        trackControls: (any CustomTrackControlling)? = nil,
        @ViewBuilder emptyList: () -> EmptyList
    ) {
        self.vm = vm
        self.proposalCard = proposalCard
        self.saveProposal = saveProposal
        self.workbenches = workbenches
        self.onRetryBuiltin = onRetryBuiltin
        self.onCardAction = onCardAction
        self.dayPane = dayPane
        self.ideaPane = ideaPane
        self.onOpenAutomationRun = onOpenAutomationRun
        self.now = now
        self.tracks = tracks
        self.trackControls = trackControls
        self.emptyList = emptyList()
    }

    /// This pane with Reply on its item's message card
    /// (`InboxReadingPane.messageReply(_:onPress:)`).
    func messageReply(
        _ content: @escaping (HomeFeedInboxRow) -> InboxRowActionsContent?,
        onPress: @escaping (Int, InboxRowPress) -> Void
    ) -> Self {
        var pane = self
        pane.messageReplyContent = content
        pane.onMessageReplyPress = onPress
        return pane
    }

    var body: some View {
        let now = now ?? Date()
        let sections = vm.sections
        let shown = vm.selection.flatMap { id in sections.flatMap(\.items).first { $0.id == id } }
        Group {
            if let shown {
                VStack(alignment: .leading, spacing: 0) {
                    Button("‹ \(vm.legacyList?.title ?? "Back")") { Task { await vm.select(nil) } }
                        .buttonStyle(.kitQuiet)
                        .controlSize(.small)
                        .help("Back to the list (Esc)")
                        // Esc goes back while the item is shown; an open Reply
                        // composer takes Esc first (its Cancel).
                        .keyboardShortcut(Self.composing(shown.id, vm: vm) ? nil : .cancelAction)
                        .padding(.horizontal, Spacing.medium)
                        .padding(.top, Spacing.regular)
                    pane(shown, in: sections, now: now)
                }
            } else {
                list(sections, now: now)
            }
        }
        .accessibilityIdentifier(Self.identifier)
    }

    /// A Reply composer is open on the shown message.
    static func composing(_ item: InboxSelection, vm: ActionStripViewModel) -> Bool {
        guard case let .message(id) = item else { return false }
        return vm.replyDrafts[id] != nil
    }

    // MARK: - The list

    @ViewBuilder
    private func list(_ sections: [InboxSection], now: Date) -> some View {
        if sections.isEmpty {
            ScrollView {
                emptyList.padding(.top, Spacing.wide)
            }
        } else {
            List(selection: selection) {
                // Each title is a plain row that cannot be selected, not a
                // Section header: a plain List pins its header and draws a
                // hairline under it.
                ForEach(sections, id: \.title) { section in
                    sectionTitle(section)
                        .padding(.top, Spacing.regular)
                        .selectionDisabled()
                        .listRowSeparator(.hidden)
                    ForEach(section.items) { item in
                        InboxListRow(item: item, now: now, isOld: section.fold == .older, newsAt: section.newsAt[item.id])
                            .tag(item.id)
                            .listRowSeparator(.hidden)
                    }
                }
            }
            .clearPlainList()
        }
    }

    /// A section's title; the Stopped and Older folds open and close here.
    @ViewBuilder
    private func sectionTitle(_ section: InboxSection) -> some View {
        switch section.fold {
        case .stopped:
            foldTitle(section, name: "Stopped", icon: "pause.circle", what: "the tracks you stopped watching",
                      isOpen: vm.showsStopped) {
                vm.showsStopped.toggle()
            }
        case .older:
            foldTitle(section, name: "Older", icon: "clock.arrow.circlepath",
                      what: "what has nothing new since the Inbox was cleared", isOpen: vm.showsOlder) {
                vm.showsOlder.toggle()
            }
        case nil:
            SectionHeader(title: section.title, systemImage: Self.icon(section.title), count: section.items.count)
        }
    }

    /// `name` tells the two folds' buttons apart for VoiceOver.
    private func foldTitle(
        _ section: InboxSection, name: String, icon: String, what: String, isOpen: Bool, onToggle: @escaping () -> Void
    ) -> some View {
        let press = isOpen ? "Hide" : "Show"
        return HStack(spacing: Spacing.regular) {
            SectionHeader(title: section.title, systemImage: icon)
            Spacer()
            Button(press, action: onToggle)
                .buttonStyle(.kitQuiet)
                .controlSize(.small)
                .help("\(press) \(what)")
                .accessibilityLabel("\(press) \(name)")
        }
    }

    private var selection: Binding<InboxSelection?> {
        // The item opens at once; only the opening's `read_at` waits.
        Binding(get: { vm.selection }, set: { item in
            vm.selection = item
            Task { await vm.select(item) }
        })
    }

    private static func icon(_ section: String) -> String {
        switch section {
        case "Waiting for you": "hand.raised"
        case "Today": "sun.max"
        default: "clock"
        }
    }

    // MARK: - An item

    private func pane(_ shown: InboxListItem, in sections: [InboxSection], now: Date) -> some View {
        InboxReadingPane(
            item: shown,
            navScreens: navScreens,
            targets: vm.targetButtons(now: now),
            now: now,
            isWriting: vm.isWriting(shown.id),
            onCommand: onCardAction,
            onOpenAutomationRun: onOpenAutomationRun,
            onDone: { close(shown.id, in: sections, done) },
            onDismiss: { close(shown.id, in: sections, dismiss) },
            onSnooze: { duration in close(shown.id, in: sections) { id in await snooze(id, duration) } },
            proposalCard: proposalCard,
            saveProposal: saveProposal,
            onRetryBuiltin: onRetryBuiltin,
            workbenches: workbenches,
            artifactPeople: vm.feed.artifactPeople,
            dayCard: { card in
                if let pane = dayPane?(card) {
                    pane
                } else {
                    InboxCardPlaceholder(day: card)
                }
            },
            trackCard: { trackPane($0, in: sections, now: now) },
            ideaCard: { idea in
                if let pane = ideaPane?(idea) {
                    pane
                } else {
                    InboxCardPlaceholder(idea: idea).padding(Spacing.page)
                }
            }
        )
        .messageReply(messageReplyContent, onPress: onMessageReplyPress)
    }

    /// The track card; Done and Stop watching open the next item once it left.
    @ViewBuilder
    private func trackPane(_ card: InboxTrackCard, in sections: [InboxSection], now: Date) -> some View {
        let id = InboxSelection.track(card.track.id)
        if let tracks, let trackControls {
            InboxTrackPane(
                card: card, tracks: tracks, controls: trackControls, isWriting: vm.isWriting(id),
                onDone: { close(id, in: sections, done) },
                onStopWatching: { close(id, in: sections) { _ in await vm.stopWatching(card.track) } },
                // The card stays listed (it moves out of the Stopped fold).
                onRestore: { Task { await vm.restoreTrack(card.track) } },
                onCommand: onCardAction, workbenches: workbenches
            )
        } else {
            InboxCardColumn { InboxCardPlaceholder(track: card, now: now) }
        }
    }

    /// Runs `write` on the shown item; once it has left the list, opens
    /// the next one, as mail does.
    private func close(
        _ id: InboxSelection,
        in sections: [InboxSection],
        _ write: @escaping @MainActor (InboxSelection) async -> Void
    ) {
        let next = InboxSection.selection(after: id, in: sections)
        Task {
            await write(id)
            // The refresh after the write may already have moved the
            // selection to `next`; opening it still writes its read mark.
            guard !isListed(id), vm.selection == nil || vm.selection == id || vm.selection == next else { return }
            await vm.select(next)
        }
    }

    private func isListed(_ id: InboxSelection) -> Bool {
        vm.sections.contains { $0.items.contains { $0.id == id } }
    }

    private func done(_ id: InboxSelection) async {
        switch id {
        case .output(let output): await vm.markOutputDone(output)
        case .reminder(let reminder): await vm.markReminderDone(reminder)
        case .message(let message): await vm.messageDone(message)
        case .track(let track): await vm.markTrackDone(track)
        case .proposal, .day, .idea, .builtinNotice: break
        }
    }

    /// An output's Dismiss, a message's Hide.
    private func dismiss(_ id: InboxSelection) async {
        switch id {
        case .output(let output): await vm.dismissOutput(output)
        case .message(let message): await vm.hideMessage(message)
        case .proposal, .reminder, .day, .track, .idea, .builtinNotice: break
        }
    }

    /// A reminder snoozes an hour; a message for its chosen duration.
    private func snooze(_ id: InboxSelection, _ duration: String) async {
        switch id {
        case .reminder(let reminder):
            // The reminder pane offers only Snooze 1h ("1h").
            let seconds: TimeInterval = duration == "1h" ? 3600 : 0
            guard seconds > 0 else { return }
            let until = ISO8601DateFormatter().string(from: Date().addingTimeInterval(seconds))
            await vm.snoozeReminder(reminder, until: until)
        case .message(let message): await vm.snoozeMessage(message, duration: duration)
        case .proposal, .output, .day, .track, .idea, .builtinNotice: break
        }
    }
}

extension EnvironmentValues {
    /// The screens an Inbox card's `watchtower-nav://` button may open
    /// (`AppState.inboxCardScreenIDs`): the chat's `markdownNavScreens` plus
    /// Settings. `InboxSplitView` and `ActionStripView` read it for their
    /// cards' link buttons; Markdown inside a card keeps `markdownNavScreens`.
    @Entry var inboxCardNavScreens: Set<String> = []
}
