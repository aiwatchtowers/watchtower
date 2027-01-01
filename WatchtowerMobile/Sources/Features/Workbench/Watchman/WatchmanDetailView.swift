import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// The Watchman drill-ins (mockups 2–4) and the session's journal. Each reads the live record, so a task or criterion
/// gone meanwhile (taken back, replaced on the tower) says so instead of showing stale rows.
struct WatchmanDetailView: View {
    let model: WatchmanSessionViewModel
    let feedback: WatchmanFeedbackModel
    let route: WatchmanRoute
    /// Opens the Watchman chat, or goes back to it from a drill-in over it; nil while the session shows none.
    let inChat: (() -> Void)?
    let open: (WatchmanRoute) -> Void

    var body: some View {
        switch route {
        // Not a drill-in: the session's screen draws the chat itself.
        case .chat: EmptyView()
        case .progress:
            if let record = model.record, let progress = record.progress {
                WatchmanProgressView(record: record, progress: progress, open: open)
            } else {
                gone(WatchmanPhoneText.progress)
            }
        case .journal:
            if let record = model.record, record.progress != nil {
                WatchmanJournalView(events: record.journal, decisions: Self.decisionIDs(record), open: open)
            } else {
                gone(WatchmanPhoneText.journal)
            }
        case let .item(targetID):
            if let item = model.item(targetID) {
                WatchmanTaskView(item: item, criteria: model.record?.goal?.criteria ?? [], open: open)
            } else {
                gone("Task #\(targetID)")
            }
        case let .criterion(id):
            if let found = model.criterion(id) {
                WatchmanCriterionView(number: found.number, criterion: found.criterion)
            } else {
                gone(WatchmanPhoneText.doneWhen)
            }
        case let .decision(itemID):
            if let decision = model.record?.goal?.decisions.first(where: { $0.itemID == itemID }) {
                WatchmanDecisionView(decision: decision, feedback: feedback, inChat: inChat)
            } else {
                gone(WatchmanPhoneText.decision)
            }
        }
    }

    /// The decisions an event's `item:N` opens: those the record lists.
    static func decisionIDs(_ record: WatchmanSession) -> Set<Int64> {
        Set(record.goal?.decisions.map(\.itemID) ?? [])
    }

    private func gone(_ title: String) -> some View {
        ContentUnavailableView(WatchmanPhoneText.gone, systemImage: "eye.slash", description: Text(WatchmanPhoneText.goneDetail))
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
    }
}

/// Mockup 2 and the watchman-manager mockup: the goal and its tasks, the groups that are elsewhere, the tasks, the
/// criteria and today's timeline. A row opens its detail, except one of a group elsewhere.
struct WatchmanProgressView: View {
    @Environment(AppEnvironment.self) private var env

    let record: WatchmanSession
    let progress: WatchmanProgress
    let open: (WatchmanRoute) -> Void

    /// The rows at `now`, on `WatchmanClock`.
    static func rows(_ record: WatchmanSession, progress: WatchmanProgress, env: AppEnvironment, now: Date) -> WatchmanProgressRows {
        WatchmanProgressRows(
            record, progress: progress, now: now, asOf: env.macReachability(now: now).asOf,
            publishedAt: env.workbenchReplica.snapshot.watchmanPublishedAt[record.sessionID])
    }

    var body: some View {
        TimelineView(.periodic(from: .now, by: 60)) { context in
            let rows = Self.rows(record, progress: progress, env: env, now: context.date)
            List {
                if record.goal != nil || rows.top != nil {
                    Section {
                        VStack(alignment: .leading, spacing: Spacing.compact) {
                            if let goal = record.goal { Text(goal.text).font(TypeScale.rowEmphasis) }
                            switch rows.top {
                            case let .plain(text): Text(text).font(TypeScale.meta).foregroundStyle(.secondary)
                            case let .held(text):
                                Text(text).font(TypeScale.meta).fontWeight(.semibold)
                                WatchmanTasksSegments(bar: WatchmanTasksBarModel(progress))
                            case nil: EmptyView()
                            }
                        }
                    }
                }
                section(WatchmanGoalProgress.elsewhereTitle, rows.elsewhere)
                section(WatchmanPhoneText.tasks, rows.tasks)
                section(rows.doneWhen, rows.criteria)
                Section(WatchmanPhoneText.today) {
                    WatchmanEventRows(events: progress.timeline, decisions: WatchmanDetailView.decisionIDs(record), open: open)
                }
            }
            .listStyle(.insetGrouped)
        }
        .navigationTitle(WatchmanPhoneText.progress)
        .navigationBarTitleDisplayMode(.inline)
    }

    @ViewBuilder
    private func section(_ title: String, _ rows: [WatchmanProgressRow]) -> some View {
        if !rows.isEmpty {
            Section(title) {
                ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                    if let route = row.route {
                        Button { open(route) } label: { WatchmanProgressRowView(row: row) }.buttonStyle(.plain)
                    } else {
                        WatchmanProgressRowView(row: row)
                    }
                }
            }
        }
    }
}

private struct WatchmanProgressRowView: View {
    let row: WatchmanProgressRow

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Image(systemName: row.symbol).foregroundStyle(row.tone.color).frame(width: PhoneMetrics.iconColumn)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                    Text(row.title).font(TypeScale.rowTitle).foregroundStyle(.primary).lineLimit(2)
                    Spacer(minLength: Spacing.regular)
                    if let meta = row.meta {
                        Text(meta).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(1).layoutPriority(1)
                    }
                    if row.route != nil {
                        Image(systemName: "chevron.right").font(TypeScale.meta).foregroundStyle(.tertiary)
                    }
                }
                if let note = row.note {
                    Text(note).font(TypeScale.meta).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .frame(minHeight: PhoneMetrics.minTouch)
        .contentShape(Rectangle())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(row.spoken)
    }
}

/// A day's events, newest first; an event naming a task or a criterion opens it.
struct WatchmanEventRows: View {
    let events: [WatchmanProgress.Event]
    /// The Watchman items whose decision the record lists: their `item:N` opens it.
    var decisions: Set<Int64> = []
    let open: (WatchmanRoute) -> Void

    var body: some View {
        if events.isEmpty {
            Text(WatchmanPhoneText.noEvents).font(TypeScale.meta).foregroundStyle(.secondary)
        }
        ForEach(Array(events.sorted { $0.at > $1.at }.enumerated()), id: \.offset) { _, event in
            let route = Self.route(event.ref, decisions: decisions)
            Button { if let route { open(route) } } label: {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                    Text(event.text).font(TypeScale.rowTitle).foregroundStyle(.primary)
                    Spacer(minLength: Spacing.regular)
                    Text(event.at.formatted(date: .omitted, time: .shortened)).font(TypeScale.time).foregroundStyle(.secondary)
                    if route != nil {
                        Image(systemName: "chevron.right").font(TypeScale.meta).foregroundStyle(.tertiary)
                    }
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(route == nil)
        }
    }

    /// `criterion:N` opens the criterion and `target:N` the task's detail (its items are keyed by target id);
    /// `item:N` (a Watchman item) opens its decision when the record lists it, else nothing, as anything newer.
    static func route(_ ref: String, decisions: Set<Int64> = []) -> WatchmanRoute? {
        let parts = ref.split(separator: ":", maxSplits: 1)
        guard parts.count == 2, let id = Int64(parts[1]) else { return nil }
        switch parts[0] {
        case "criterion": return .criterion(id)
        case "target": return .item(id)
        case "item": return decisions.contains(id) ? .decision(id) : nil
        default: return nil
        }
    }
}

/// "Journal for this session": what Watchman itself did today. Nil events (the tower did not send them) say so; the
/// goal's shared timeline is never shown in their place.
struct WatchmanJournalView: View {
    let events: [WatchmanProgress.Event]?
    var decisions: Set<Int64> = []
    let open: (WatchmanRoute) -> Void

    static func unavailableLine(_ events: [WatchmanProgress.Event]?) -> String? {
        events == nil ? WatchmanPhoneText.journalUnavailable : nil
    }

    var body: some View {
        List {
            if let events {
                WatchmanEventRows(events: events, decisions: decisions, open: open)
            } else if let line = Self.unavailableLine(events) {
                Text(line).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        }
        .navigationTitle(WatchmanPhoneText.journal)
        .navigationBarTitleDisplayMode(.inline)
    }
}

/// Mockup 3: a task's stage, what its agent does now, its review rounds, the criteria it serves and its changes.
struct WatchmanTaskView: View {
    let item: WatchmanProgress.Item
    /// The goal's criteria: Serves names them by the ids the item carries.
    let criteria: [WatchmanSession.Criterion]
    let open: (WatchmanRoute) -> Void

    /// The criteria the task serves, in the goal's order; an id the goal no longer has is left out.
    static func serves(_ item: WatchmanProgress.Item, criteria: [WatchmanSession.Criterion]) -> [WatchmanSession.Criterion] {
        criteria.filter { item.serves.contains($0.id) }
    }

    var body: some View {
        List {
            Section {
                VStack(alignment: .leading, spacing: Spacing.compact) {
                    Text(item.title).font(TypeScale.screenTitle)
                    Text(stageLine).font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
            Section(WatchmanPhoneText.now) {
                if item.now.isEmpty {
                    Text(WatchmanPhoneText.nothingNow).font(TypeScale.rowTitle).foregroundStyle(.secondary)
                } else {
                    Text(item.now).font(TypeScale.rowTitle)
                }
            }
            if !item.rounds.isEmpty {
                Section(WatchmanPhoneText.rounds) {
                    ForEach(Array(item.rounds.enumerated().reversed()), id: \.offset) { index, round in
                        HStack {
                            Image(systemName: round.end == nil ? "circle.fill" : round.sentBack ? "xmark.circle.fill" : "checkmark.circle.fill")
                                .foregroundStyle((round.end == nil ? PhoneTone.blue : round.sentBack ? .red : .green).color)
                            Text(WatchmanPhoneText.round(index + 1, round)).font(TypeScale.rowTitle)
                            Spacer()
                            Text(round.start.formatted(date: .omitted, time: .shortened)).font(TypeScale.time).foregroundStyle(.secondary)
                        }
                    }
                }
            }
            let served = Self.serves(item, criteria: criteria)
            if !served.isEmpty {
                Section(WatchmanPhoneText.serves) {
                    ForEach(served) { criterion in
                        Button { open(.criterion(criterion.id)) } label: {
                            HStack(spacing: Spacing.regular) {
                                Image(systemName: WatchmanMark.symbol(criterion.verdict))
                                    .foregroundStyle(WatchmanMark.tone(criterion.verdict).color)
                                Text(criterion.text).font(TypeScale.rowTitle).foregroundStyle(.primary).lineLimit(2)
                                Spacer(minLength: Spacing.regular)
                                Image(systemName: "chevron.right").font(TypeScale.meta).foregroundStyle(.tertiary)
                            }
                            .frame(minHeight: PhoneMetrics.minTouch)
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
            if !item.changes.isEmpty {
                Section(WatchmanPhoneText.changes) {
                    Text(WatchmanPhoneText.changes(item.changes)).font(TypeScale.rowTitle)
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle(WatchmanPhoneText.taskTitle(item))
        .navigationBarTitleDisplayMode(.inline)
    }

    private var stageLine: String {
        guard let changedAt = item.changedAt else { return WatchmanPhoneText.stage(item) }
        return "\(WatchmanPhoneText.stage(item)) · \(changedAt.formatted(.relative(presentation: .named)))"
    }
}

/// Mockup 4: a criterion's verdict, why, and its evidence.
struct WatchmanCriterionView: View {
    let number: Int
    let criterion: WatchmanSession.Criterion

    var body: some View {
        List {
            Section {
                VStack(alignment: .leading, spacing: Spacing.compact) {
                    Text(criterion.text).font(TypeScale.screenTitle)
                    HStack(spacing: Spacing.small) {
                        Image(systemName: WatchmanMark.symbol(criterion.verdict))
                        Text(WatchmanPhoneText.verdict(criterion.verdict))
                    }
                    .font(TypeScale.kind)
                        .foregroundStyle(WatchmanMark.tone(criterion.verdict).color)
                }
            }
            if !criterion.why.isEmpty {
                Section(WatchmanPhoneText.why) { Text(criterion.why).font(TypeScale.rowTitle) }
            }
            if !criterion.evidence.isEmpty {
                Section(WatchmanPhoneText.evidence) {
                    ForEach(Array(criterion.evidence.enumerated()), id: \.offset) { _, evidence in
                        VStack(alignment: .leading, spacing: Spacing.tight) {
                            Text(evidence.label.isEmpty ? evidence.ref : evidence.label).font(TypeScale.rowTitle)
                            Text(evidence.kind).font(TypeScale.meta).foregroundStyle(.secondary)
                        }
                    }
                }
            }
            if !criterion.history.isEmpty {
                Section(WatchmanPhoneText.history) {
                    ForEach(Array(criterion.history.enumerated()), id: \.offset) { _, event in
                        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                            Image(systemName: WatchmanMark.symbol(event.verdict)).foregroundStyle(WatchmanMark.tone(event.verdict).color)
                            Text(WatchmanPhoneText.history(event)).font(TypeScale.rowTitle)
                            Spacer(minLength: Spacing.regular)
                            Text(event.at.formatted(date: .omitted, time: .shortened)).font(TypeScale.time).foregroundStyle(.secondary)
                        }
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle(WatchmanPhoneText.criterionTitle(number))
        .navigationBarTitleDisplayMode(.inline)
    }
}
