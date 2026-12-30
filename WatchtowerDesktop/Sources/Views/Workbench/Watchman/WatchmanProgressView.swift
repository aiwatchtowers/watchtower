import DesignKit
import SwiftUI
import WatchtowerCore

/// Progress in the Watchman view's main area (spec 2026-12-09-watchman-mode §4, mockup §5): the goal, the counters,
/// one row per plan task — its stage, what it does now, its session — and today's timeline. ‹ Chat goes back.
struct WatchmanProgressView: View {
    let model: WatchmanSessionViewModel
    let actions: WatchmanSessionActions
    /// Since when Watchman has the session; nil once it handed it back.
    let since: Date?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                header
                if let progress = model.progress {
                    if let error = model.progressError {
                        WriteErrorBanner(message: error, onClose: nil,
                                         action: .init(title: WatchmanSessionCopy.retry) { retry() })
                    }
                    Text(WatchmanSessionCopy.counters(progress))
                        .font(.caption.monospacedDigit())
                        .foregroundStyle(.secondary)
                    if let doneWhen = WatchmanSessionCopy.doneWhenLine(met: progress.met, total: progress.total) {
                        Text(doneWhen)
                            .font(.caption.monospacedDigit())
                            .foregroundStyle(.secondary)
                    }
                    table(progress)
                    timeline(progress)
                } else if let error = model.progressError {
                    WriteErrorBanner(message: error, onClose: nil,
                                     action: .init(title: WatchmanSessionCopy.retry) { retry() })
                } else {
                    HStack(spacing: Spacing.regular) {
                        ProgressView().controlSize(.small)
                        Text(WatchmanSessionCopy.progressLoading).font(.callout).foregroundStyle(.secondary)
                    }
                }
            }
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func retry() {
        Task { await model.readProgress() }
    }

    private var header: some View {
        HStack(spacing: Spacing.cozy) {
            Button("‹ \(WatchmanSessionCopy.chat)", action: model.closeProgress)
                .buttonStyle(.link)
            Text(model.panel?.goal ?? "")
                .font(.headline)
                .lineLimit(2)
            Spacer(minLength: Spacing.regular)
            if model.isReached {
                Chip(text: WatchmanSessionCopy.reached, color: Tone.success)
            } else {
                Chip(text: WatchmanSessionCopy.workingFor(since: since, now: model.now), color: Tone.status("purple"))
            }
        }
    }

    private func table(_ progress: WatchmanProgress) -> some View {
        Grid(alignment: .leading, horizontalSpacing: Spacing.medium, verticalSpacing: Spacing.compact) {
            GridRow {
                Text(WatchmanSessionCopy.tasks)
                Text(WatchmanProgress.Stage.allCases.map(WatchmanSessionCopy.stage).joined(separator: " · "))
                Text(WatchmanSessionCopy.nowColumn)
                Text(WatchmanSessionCopy.session)
            }
            .font(.caption.weight(.semibold))
            .foregroundStyle(.secondary)
            if progress.items.isEmpty {
                GridRow {
                    Text(WatchmanSessionCopy.noTasks).foregroundStyle(.secondary).gridCellColumns(4)
                }
            }
            ForEach(Array(progress.items.enumerated()), id: \.element.id) { index, item in
                GridRow {
                    Text("\(index + 1) \(item.title)")
                        .lineLimit(1)
                        .foregroundStyle(item.stage == nil ? .secondary : .primary)
                    WatchmanStageBar(item: item)
                    Text(now(item))
                        .lineLimit(1)
                        .foregroundStyle(item.sessionID > 0 ? .primary : .secondary)
                    session(item)
                }
                .font(.callout)
            }
        }
        .padding(Spacing.regular)
        .card()
    }

    private func now(_ item: WatchmanProgress.Item) -> String {
        if let until = item.snoozedUntil { return WatchmanSessionCopy.snoozed(until: until, calendar: model.calendar) }
        if item.blocked { return WatchmanSessionCopy.blocked }
        guard !item.now.isEmpty else { return "" }
        let line = item.now.split(whereSeparator: \.isNewline).first.map(String.init) ?? item.now
        return item.sinceChange > 0 ? "\(line) · \(WatchmanSessionCopy.duration(item.sinceChange))" : line
    }

    @ViewBuilder private func session(_ item: WatchmanProgress.Item) -> some View {
        if item.sessionID > 0 {
            Button("#\(item.sessionID) ›") { actions.openSession(item.sessionID) }
                .buttonStyle(.link)
        } else {
            Text(item.stage == .merged ? WatchmanSessionCopy.stageName(.merged) : "—").foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private func timeline(_ progress: WatchmanProgress) -> some View {
        WatchmanPanelHeader(title: WatchmanSessionCopy.timeline)
        if progress.timeline.isEmpty {
            WatchmanPanelRow(mark: "○", text: WatchmanSessionCopy.quietDay)
        }
        ForEach(Array(progress.timeline.enumerated()), id: \.offset) { _, event in
            WatchmanPanelRow(mark: Self.mark(event.kind).0, tone: Self.mark(event.kind).1, text: event.text,
                             meta: event.at.map { WatchmanJournalCopy.time($0, calendar: model.calendar) } ?? "",
                             action: open(event.ref))
        }
    }

    /// A timeline row opens what it is about in the side panel.
    private func open(_ ref: WatchmanProgress.Event.Ref?) -> (() -> Void)? {
        let route: WatchmanSessionViewModel.Route? = switch ref {
        case let .criterion(id): .criterion(id)
        case let .item(id): .decision(id)
        case let .target(id): model.task(id) == nil ? nil : .task(id)
        case nil: nil
        }
        guard let route else { return nil }
        return { model.open(route) }
    }

    /// Go's timeline kinds: status, criterion, watchman, merge.
    static func mark(_ kind: String) -> (String, Color) {
        switch kind {
        case "status": ("●", Tone.status("purple"))
        case "criterion": ("◇", Tone.status("teal"))
        case "watchman": ("◆", Tone.status("blue"))
        case "merge": ("⤳", Tone.success)
        default: ("○", .secondary)
        }
    }
}
