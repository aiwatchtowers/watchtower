import ChatUI
import Observation
import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync

/// The two hub records of one workbench's Watchman feed (`orchestrator_feed-<id>`, `orchestrator_chat-<id>`), as
/// they land. A record that does not open or decode keeps the last one read: the other still shows.
@MainActor
@Observable
final class WatchmanFeedSource {
    private(set) var log: OrchestratorRecord?
    private(set) var chat: OrchestratorRecord?
    @ObservationIgnored private var tokens: [AnyObject] = []

    init(store: ReplicaStore, workbenchID: Int64) {
        let reader = OrchestratorSetupReader(store: store)
        tokens = [
            reader.observe(.orchestratorFeed, workbenchID: workbenchID) { [weak self] in self?.log = Self.next($0, self?.log) },
            reader.observe(.orchestratorChat, workbenchID: workbenchID) { [weak self] in self?.chat = Self.next($0, self?.chat) }
        ]
    }

    /// A source over records already in hand (the shots and the tests).
    init(log: OrchestratorRecord?, chat: OrchestratorRecord?) {
        self.log = log
        self.chat = chat
    }

    /// No record clears; a record that does not decode keeps the last one.
    static func next(_ payload: Data?, _ last: OrchestratorRecord?) -> OrchestratorRecord? {
        guard payload != nil else { return nil }
        return OrchestratorRecord.decode(payload) ?? last
    }
}

/// The Watchman segment of the workbench screen (orchestrator spec §5): the setup card, the Now card, the feed of
/// both records by time with today open, and the composer. Gestures that exist only on the Mac say so (D21).
struct WatchmanSegmentView: View {
    @Environment(AppEnvironment.self) private var env
    let replica: WorkbenchReplicaModel
    let workbenchID: Int64
    let workbenchName: String
    let now: Date
    let openSession: (Int64) -> Void
    let openSetup: () -> Void
    @State private var source: WatchmanFeedSource?
    /// A take-back's undo window that closed between the parent's minute ticks.
    @State private var passedDeadline: Date?

    var body: some View {
        let inputs = inputs
        let state = WatchmanSegmentState(inputs)
        WatchmanSegmentContent(
            state: state,
            host: inputs.host,
            settings: env.watchmanSettings.model(workbenchID: workbenchID),
            workbenchID: workbenchID,
            workbenchName: workbenchName,
            actions: actions,
            draft: Binding(
                get: { env.watchmanChat.draft(workbenchID: workbenchID) },
                set: { env.watchmanChat.setDraft($0, workbenchID: workbenchID) })
        )
        .task(id: workbenchID) { source = WatchmanFeedSource(store: env.store, workbenchID: workbenchID) }
        .task(id: state.nextUndoDeadline) {
            guard let deadline = state.nextUndoDeadline else { return }
            try? await Task.sleep(for: .seconds(max(0, deadline.timeIntervalSinceNow)))
            if !Task.isCancelled { passedDeadline = deadline }
        }
    }

    private var inputs: WatchmanSegmentState.Inputs {
        let heartbeat = replica.snapshot.heartbeat
        let deviceID = env.linkedDevice?.deviceID
        let grant = replica.snapshot.grant(for: deviceID)
        let host = TowerHost(heartbeat, device: grant?.deviceID ?? deviceID)
        let hubName = heartbeat?.macName ?? ""
        let client = env.watchmanChat
        return WatchmanSegmentState.Inputs(
            workbenchID: workbenchID, log: source?.log, chat: source?.chat,
            grant: WatchmanSegmentState.grant(grant, problem: replica.snapshot.grantProblem, hubName: hubName),
            policyOff: Self.policyOff(heartbeat), towerChatOff: WatchmanSegmentState.towerChatOff(heartbeat, host: host),
            mac: env.macReachability(now: now), host: host, hubName: hubName,
            now: max(now, passedDeadline ?? now), messages: client.messages(workbenchID: workbenchID), taps: client.taps)
    }

    /// The organization's `workbench_only`: the heartbeat offers no chat, for policy.
    static func policyOff(_ heartbeat: HeartbeatPayload?) -> Bool {
        heartbeat?.chatOffered != true && heartbeat?.capabilities?.chatOffReason == .policy
    }

    private var actions: WatchmanSegmentContent.Actions {
        let client = env.watchmanChat
        let workbenchID = workbenchID
        return .init(
            send: { text in Task { await client.send(text: text, workbenchID: workbenchID) } },
            resend: { id in Task { await client.resend(id) } },
            tap: { params in Task { await client.tap(params, workbenchID: workbenchID) } },
            forget: { client.forget($0) },
            openSession: openSession,
            openSetup: openSetup
        )
    }
}

/// The segment's screen over a state: the app's and the shots'.
struct WatchmanSegmentContent: View {
    struct Actions {
        var send: (String) -> Void
        var resend: (String) -> Void
        var tap: (OrchestratorActParams) -> Void
        var forget: (String) -> Void
        var openSession: (Int64) -> Void
        var openSetup: () -> Void
    }

    @Environment(\.openURL) private var openURL
    let state: WatchmanSegmentState
    let host: TowerHost
    let settings: WatchmanSettingsModel
    let workbenchID: Int64
    let workbenchName: String
    let actions: Actions
    @Binding var draft: String
    @State private var openDays: Set<String> = []
    @State private var askingClear = false
    /// Undo links tapped after their window closed: the line says nothing changed.
    @State private var lateUndos: Set<Int64> = []

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(alignment: .leading, spacing: Spacing.regular) {
                    if let banner = state.banner {
                        Text(banner)
                            .font(TypeScale.meta)
                            .foregroundStyle(.secondary)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(Spacing.compact)
                            .background(Color(.secondarySystemBackground), in: RoundedRectangle(cornerRadius: Radius.row))
                    }
                    WatchmanSetupCardView(model: settings, workbenchName: workbenchName).id(Self.setupCardID)
                    if let now = state.now { nowCard(now) }
                    if state.more {
                        Text(WatchmanTowerText.olderElsewhere(host)).font(TypeScale.meta).foregroundStyle(.secondary)
                    }
                    if state.isEmpty {
                        Text(WatchmanSegmentText.empty).font(.footnote).foregroundStyle(.secondary)
                    }
                    ForEach(state.days) { day in
                        dayView(day, proxy: proxy)
                    }
                }
                .padding(Spacing.large)
            }
            .scrollDismissesKeyboard(.interactively)
            .bottomAnchoredScroll()
        }
        .safeAreaInset(edge: .bottom) { composer }
        .confirmationDialog(WatchmanSegmentText.clearQuestion, isPresented: $askingClear, titleVisibility: .visible) {
            Button(WatchmanSegmentText.clearChat, role: .destructive) {
                actions.tap(.clear(requestID: UUID().uuidString, workbenchID: workbenchID))
            }
        } message: {
            Text(WatchmanSegmentText.clearDetail)
        }
    }

    static let setupCardID = "watchman-setup-card"

    // MARK: - Now

    private func nowCard(_ now: WatchmanSegmentState.NowCard) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack {
                Text(now.header).font(TypeScale.kind).foregroundStyle(.secondary)
                Spacer()
                if state.chatTaps {
                    Button(now.refreshing ? WatchmanSegmentText.refreshing : WatchmanSegmentText.refresh) {
                        actions.tap(.nowRefresh(requestID: UUID().uuidString, workbenchID: workbenchID))
                    }
                    .font(TypeScale.meta)
                    .disabled(now.refreshing)
                }
            }
            Text(now.body).font(.subheadline)
            if let line = now.line {
                Text(line).font(TypeScale.meta).foregroundStyle(PhoneTone.waitingForYou.color)
            }
            if let failure = now.refreshFailure {
                Text(failure).font(TypeScale.meta).foregroundStyle(.red)
            }
        }
        .card(.watchman)
    }

    // MARK: - Days

    @ViewBuilder
    private func dayView(_ day: WatchmanSegmentState.Day, proxy: ScrollViewProxy) -> some View {
        if day.folded && !openDays.contains(day.id) {
            Button {
                openDays.insert(day.id)
            } label: {
                Text("▸ \(day.title) · \(day.summary)").font(TypeScale.meta).foregroundStyle(.secondary)
            }
            .buttonStyle(.plain)
            // A Confirm still owed is never folded away.
            ForEach(day.pinned) { row in
                rowView(row, proxy: proxy)
            }
        } else {
            if day.folded {
                Button {
                    openDays.remove(day.id)
                } label: {
                    Text("▾ \(day.title)").font(TypeScale.meta).foregroundStyle(.secondary)
                }
                .buttonStyle(.plain)
            }
            ForEach(day.rows) { row in
                rowView(row, proxy: proxy)
            }
        }
    }

    @ViewBuilder
    private func rowView(_ row: WatchmanSegmentState.Row, proxy: ScrollViewProxy) -> some View {
        switch row {
        case let .message(message): bubble(message)
        case let .action(action): actionLine(action, proxy: proxy)
        case let .group(group): groupCard(group)
        case let .merge(merge): mergeCard(merge)
        case let .coach(coach): coachCard(coach)
        }
    }

    private func bubble(_ message: WatchmanSegmentState.MessageRow) -> some View {
        VStack(alignment: message.owner ? .trailing : .leading, spacing: Spacing.small) {
            if !message.text.isEmpty {
                Text(message.text)
                    .font(.subheadline)
                    .padding(.horizontal, Spacing.medium)
                    .padding(.vertical, Spacing.compact)
                    .background(
                        message.owner ? Fill.selected : Color(.secondarySystemBackground),
                        in: RoundedRectangle(cornerRadius: Radius.bubble))
                    .textSelection(.enabled)
            }
            if let status = message.status {
                HStack(spacing: Spacing.compact) {
                    Text(status).font(TypeScale.meta).foregroundStyle(message.failed ? Color.red : Color.secondary)
                    if let id = message.resendID {
                        Button(WatchmanSegmentText.resend) { actions.resend(id) }.font(TypeScale.meta)
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: message.owner ? .trailing : .leading)
    }

    private func actionLine(_ action: WatchmanSegmentState.ActionRow, proxy: ScrollViewProxy) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                Text(action.marker).font(.subheadline.weight(.semibold)).foregroundStyle(Self.tone(action.marker))
                Text(action.line).font(.subheadline.weight(.semibold))
                if let session = action.openSession {
                    Button(WatchmanSegmentText.open(session)) { actions.openSession(session) }.font(.subheadline)
                }
                switch action.undo {
                case .available:
                    Button(WatchmanSegmentText.undo) {
                        // The window may have closed since the last redraw: the tower would refuse it.
                        if WatchmanSegmentState.lateUndo(until: action.undoUntil, now: Date()) != nil {
                            lateUndos.insert(action.actionID)
                            return
                        }
                        actions.tap(.undo(requestID: UUID().uuidString, workbenchID: workbenchID, actionID: action.actionID))
                    }
                    .font(.subheadline)
                case .sending:
                    ProgressView().controlSize(.mini)
                case .done:
                    Text(WatchmanSegmentText.undone).font(TypeScale.meta).foregroundStyle(.secondary)
                case .none:
                    EmptyView()
                }
            }
            if let diff = action.diff {
                Text(diff).font(TypeScale.code).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
            }
            if let hash = action.confirm {
                Text(action.change ?? WatchmanSegmentText.unreadableChange)
                    .font(TypeScale.meta)
                    .foregroundStyle(action.change == nil ? PhoneTone.waitingForYou.color : Color.secondary)
                HStack(spacing: Spacing.regular) {
                    Button(WatchmanSegmentText.confirm) {
                        actions.tap(.confirm(requestID: UUID().uuidString, actionID: action.actionID, approve: true, argsSHA256: hash))
                    }
                    .buttonStyle(.borderedProminent)
                    .disabled(action.change == nil)
                    Button(WatchmanSegmentText.cancel) {
                        actions.tap(.confirm(requestID: UUID().uuidString, actionID: action.actionID, approve: false, argsSHA256: hash))
                    }
                    .buttonStyle(.bordered)
                }
                .controlSize(.small)
                .disabled(action.confirmSending)
            }
            if let followUp = action.followUp {
                Button(followUp == .setupCard ? WatchmanSegmentText.chooseWhoMerges : WatchmanSegmentText.openProjectSetup) {
                    if followUp == .setupCard {
                        withAnimation { proxy.scrollTo(Self.setupCardID, anchor: .top) }
                    } else {
                        actions.openSetup()
                    }
                }
                .font(.subheadline)
            }
            if let failure = action.tapFailure ?? (lateUndos.contains(action.actionID) ? WatchmanSegmentText.undoTooLate : nil) {
                Text(failure).font(TypeScale.meta).foregroundStyle(.red)
            }
        }
    }

    private func groupCard(_ group: WatchmanSegmentState.GroupRow) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.compact) {
                Circle()
                    .fill(group.parked ? PhoneTone.waitingForYou.color : PhoneTone.purple.color)
                    .frame(width: IconSize.stateDot, height: IconSize.stateDot)
                    .accessibilityHidden(true)
                Text(group.title).font(TypeScale.rowEmphasis).lineLimit(1)
                Text(group.summary).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(1)
            }
            ForEach(group.items) { item in
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(item.text).font(.footnote)
                    if item.decideElsewhere {
                        Text(WatchmanTowerText.decideElsewhere(host)).font(TypeScale.meta).foregroundStyle(.secondary)
                    }
                }
            }
            if group.parked, group.sessionID > 0 {
                Button(WatchmanSegmentText.openSession) { actions.openSession(group.sessionID) }.font(.subheadline)
            }
        }
        .card(.plain)
    }

    private func mergeCard(_ merge: WatchmanSegmentState.MergeRow) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(merge.line).font(.subheadline)
            if let command = merge.command {
                Text(command).font(TypeScale.code).textSelection(.enabled).watchmanWell()
            }
            if merge.checking {
                Text(WatchmanSegmentText.checking).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            HStack(spacing: Spacing.regular) {
                ForEach(merge.buttons, id: \.self) { button in
                    mergeButton(button, merge: merge)
                }
            }
            .controlSize(.small)
            if let failure = merge.failure {
                Text(failure).font(TypeScale.meta).foregroundStyle(.red)
            }
        }
        .card(.waiting)
    }

    @ViewBuilder
    private func mergeButton(_ button: WatchmanSegmentState.MergeRow.Button, merge: WatchmanSegmentState.MergeRow) -> some View {
        switch button {
        case .openPR:
            Button(WatchmanSegmentText.openPR) { if let url = merge.prURL { openURL(url) } }.buttonStyle(.bordered)
        case .copy:
            Button(WatchmanSegmentText.copy) { UIPasteboard.general.string = merge.command }.buttonStyle(.bordered)
        case .merged, .checkAgain:
            Button(button == .merged ? WatchmanSegmentText.merged : WatchmanSegmentText.checkAgain) {
                actions.tap(.merged(requestID: UUID().uuidString, item: merge.itemID, anyway: false))
            }
            .buttonStyle(.borderedProminent)
        case .settleAnyway:
            Button(WatchmanSegmentText.settleAnyway) {
                actions.tap(.merged(requestID: UUID().uuidString, item: merge.itemID, anyway: true))
            }
            .buttonStyle(.bordered)
        }
    }

    private func coachCard(_ coach: WatchmanSegmentState.CoachRow) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(coach.title).font(TypeScale.rowEmphasis)
            if !coach.why.isEmpty {
                Text(coach.why).font(.footnote).foregroundStyle(.secondary)
            }
            Text(WatchmanTowerText.decideElsewhere(host)).font(TypeScale.meta).foregroundStyle(.secondary)
        }
        .card(.plain)
    }

    // MARK: - Composer

    @ViewBuilder
    private var composer: some View {
        switch state.composer {
        case let .off(line):
            VStack(alignment: .leading, spacing: Spacing.small) {
                if let failure = state.clearFailure {
                    Text(failure).font(TypeScale.meta).foregroundStyle(.red)
                }
                HStack(spacing: Spacing.regular) {
                    // Clear chat is a tap, not a turn: it stays while the tower cannot run one.
                    if state.chatTaps { moreMenu }
                    Text(line)
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .padding(Spacing.large)
            .background(.bar)
        case .open:
            VStack(alignment: .leading, spacing: Spacing.small) {
                if let failure = state.clearFailure {
                    Text(failure).font(TypeScale.meta).foregroundStyle(.red)
                }
                if let line = state.sendLine {
                    Text(line).font(TypeScale.meta).foregroundStyle(.secondary)
                }
                HStack(spacing: Spacing.regular) {
                    // An older tower without the Watchman chat record takes no Clear chat.
                    if state.chatTaps { moreMenu }
                    TextField(WatchmanSegmentText.composerPlaceholder, text: $draft, axis: .vertical)
                        .lineLimit(1...4)
                        .textFieldStyle(.roundedBorder)
                    Button {
                        actions.send(draft)
                        draft = ""
                    } label: {
                        Image(systemName: "arrow.up.circle.fill").font(.title2).accessibilityLabel("Send")
                    }
                    // The draft stays while a turn runs: a send now would be refused `turn_running`.
                    .disabled(draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || state.sendLine != nil)
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.vertical, Spacing.regular)
            .background(.bar)
        }
    }

    private var moreMenu: some View {
        Menu {
            Button(WatchmanSegmentText.clearChat, role: .destructive) { askingClear = true }
                .disabled(state.clearSending)
        } label: {
            Image(systemName: "ellipsis.circle").accessibilityLabel("More")
        }
    }

    private static func tone(_ marker: String) -> Color {
        switch marker {
        case "✓": .green
        case "✗": .red
        case "⊘": PhoneTone.waitingForYou.color
        default: .secondary
        }
    }
}
