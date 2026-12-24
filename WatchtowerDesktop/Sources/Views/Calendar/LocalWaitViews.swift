import SwiftUI
import WatchtowerCore

/// Why a recording has no recap or chapters while meetings stay on this Mac,
/// with the button that tries now (docs/design/mockups/local-only-raw-data).
struct LocalWaitCard: View {
    let title: String
    /// `RecordingLocalState.recapLine` or `chaptersLine`.
    let line: String
    let isWaiting: Bool
    /// Why the button's last run brought nothing.
    let error: String?
    let buttonTitle: String
    let isRunning: Bool
    let action: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(title)
                .font(.headline)
            HStack(spacing: Spacing.regular) {
                Text(line)
                    .font(.callout)
                    .foregroundStyle(isWaiting ? AnyShapeStyle(.secondary) : AnyShapeStyle(Tone.warning))
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
                Button(action: action) {
                    if isRunning {
                        Label(buttonTitle, systemImage: "hourglass")
                    } else {
                        Text(buttonTitle)
                    }
                }
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
                .disabled(isRunning)
            }
            GenerationErrorLine(error: error)
        }
        .padding(Spacing.medium)
        .card()
    }
}

/// Why a pressed recap or chapters run failed; nothing without an error.
struct GenerationErrorLine: View {
    let error: String?

    var body: some View {
        if let error {
            Label(error, systemImage: "exclamationmark.triangle.fill")
                .font(.caption)
                .foregroundStyle(Tone.error)
        }
    }
}

extension View {
    /// Reads the recordings' rows again every `pause` while one of `shown`
    /// waits, and calls `onChange` once they differ: the daemon makes the
    /// result in another process, which the app hears nothing of. Reads
    /// nothing while nothing waits.
    func followsLocalWaits(
        _ shown: [Int64: RecordingLocalState],
        in db: DatabaseManager?,
        pause: @escaping @MainActor () async -> Void = { try? await Task.sleep(for: .seconds(15)) },
        onChange: @escaping @MainActor () -> Void
    ) -> some View {
        let waiting = shown.filter { $0.value.isWaiting }
        return task(id: waiting) {
            guard !waiting.isEmpty, let db else { return }
            let ids = Array(waiting.keys)
            while true {
                await pause()
                guard !Task.isCancelled else { return }
                do {
                    let now = try await db.dbPool.read { try RecordingLocalStateQueries.fetch($0, transcriptIDs: ids) }
                    guard !Task.isCancelled else { return }
                    if now != waiting { onChange() }
                } catch {
                    NSLog("followsLocalWaits: reading the waiting recaps failed: %@", String(describing: error))
                }
            }
        }
    }
}
