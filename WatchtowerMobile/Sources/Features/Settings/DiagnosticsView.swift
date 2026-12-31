import SwiftUI
import WatchtowerSync

/// Settings → Diagnostics (relay client Phase 4 Task 15, mockup S37–S40, S48): the action timings of the last seven
/// days per transport, the tap → shown and return → data read cards (#4099), then the Battery section, moved here
/// unchanged. Texts and tones come from `LatencyDiagnosticsModel`.
struct DiagnosticsView: View {
    @Environment(AppEnvironment.self) private var env
    let settings: SettingsViewModel
    @State private var reader: LatencyDiagnosticsReader?
    /// A reader to show instead of the environment's (the screenshot tour's frames).
    private let readerOverride: LatencyDiagnosticsReader?

    init(settings: SettingsViewModel, reader: LatencyDiagnosticsReader? = nil) {
        self.settings = settings
        readerOverride = reader
    }

    private var current: LatencyDiagnosticsReader? { readerOverride ?? reader }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                if let current {
                    timings(LatencyDiagnosticsModel(state: current.state), reader: current)
                }
                if let battery = settings.battery {
                    BatterySection(report: battery)
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.wide)
        }
        .pushedTitle(SettingsView.diagnosticsTitle)
        .task {
            if readerOverride == nil, reader == nil {
                reader = LatencyDiagnosticsReader { env.latencySources() }
            }
            await readerOverride?.load()
            await reader?.load()
        }
        // The counters change on every fetch; re-read them while the page is on screen.
        .task {
            // A frame with a fixed reader keeps the battery report it was given, or none.
            guard readerOverride == nil else { return }
            while !Task.isCancelled {
                settings.refreshBattery()
                try? await Task.sleep(for: .seconds(30))
            }
        }
    }

    @ViewBuilder private func timings(_ model: LatencyDiagnosticsModel, reader: LatencyDiagnosticsReader) -> some View {
        switch model.state {
        case let .rows(rows, confirm, wake):
            let footer = LatencyDiagnosticsModel.footerPlace(confirm: confirm, wake: wake)
            timingCard(LatencyDiagnosticsModel.header, hasFooter: footer == .answers) {
                ForEach(rows, id: \.title) { timingRow($0.title, count: $0.count, lines: [$0.result, $0.answer]) }
            }
            if !confirm.isEmpty {
                timingCard(LatencyDiagnosticsModel.confirmHeader, hasFooter: footer == .confirm) {
                    ForEach(confirm, id: \.title) { timingRow($0.title, count: $0.count, lines: $0.lines) }
                }
            }
            if !wake.isEmpty {
                timingCard(LatencyDiagnosticsModel.wakeHeader, hasFooter: footer == .wake) {
                    ForEach(wake, id: \.title) { timingRow($0.title, count: $0.count, lines: [$0.line]) }
                }
            }
        case .loading:
            HStack(spacing: Spacing.regular) {
                ProgressView()
                Text(LatencyDiagnosticsModel.loadingText)
            }
            .font(TypeScale.rowTitle)
            .foregroundStyle(PhoneTone.secondary.color)
            .frame(maxWidth: .infinity)
            .padding(.vertical, Spacing.wide)
        case .empty:
            message(LatencyDiagnosticsModel.emptyText, tone: .secondary)
        case .needsMacUpdate:
            message(LatencyDiagnosticsModel.needsMacUpdateText, tone: .secondary)
        case .failed:
            VStack(spacing: Spacing.medium) {
                message(LatencyDiagnosticsModel.failedText, tone: .red)
                Button(LatencyDiagnosticsModel.retryTitle) { Task { await reader.retry() } }
                    .font(TypeScale.rowTitle)
                    .frame(minHeight: PhoneMetrics.minTouch)
                    .foregroundStyle(PhoneTone.accent.color)
            }
        }
    }

    private func timingCard(_ title: String, hasFooter: Bool, @ViewBuilder rows: () -> some View) -> some View {
        SettingsCard(title: title, footer: hasFooter ? LatencyDiagnosticsModel.footer : nil) {
            VStack(alignment: .leading, spacing: Spacing.medium) { rows() }
        }
    }

    private func timingRow(_ title: String, count: String, lines: [String]) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            // The count drops under the title when both do not fit (the largest text sizes).
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
                    Text(title).font(TypeScale.rowTitle)
                    Spacer(minLength: Spacing.medium)
                    countText(count)
                }
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(title).font(TypeScale.rowTitle)
                    countText(count)
                }
            }
            ForEach(lines, id: \.self) { line in
                Text(line).font(TypeScale.meta).foregroundStyle(PhoneTone.secondary.color)
            }
        }
        .padding(.vertical, Spacing.regular)
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    private func countText(_ count: String) -> some View {
        Text(count).font(.subheadline).foregroundStyle(PhoneTone.secondary.color).fixedSize(horizontal: true, vertical: false)
    }

    private func message(_ text: String, tone: PhoneTone) -> some View {
        Text(text)
            .font(TypeScale.rowTitle)
            .multilineTextAlignment(.center)
            .foregroundStyle(tone.color)
            .frame(maxWidth: .infinity)
            .padding(.vertical, Spacing.wide)
    }
}
