import SwiftUI
import WatchtowerCore

/// The Analytics pane's tuning panel (spec 2026-11-28 §2.3, mockup
/// `docs/design/mockups/tuning-session/`): a header with the session's
/// agent and status, then by state the session's Workchat, a starting line,
/// the start error with Try Again, "not running" with Resume, or a finished
/// session that only a new one replaces.
struct TuningSessionPanel<Workchat: View>: View {
    let state: TuningPanelState
    /// The session's agent ("Claude Code"); nil while no session is shown.
    let agent: String?
    /// A tuning session is remembered for the workbench: after a failed
    /// start or resume New Tuning Session is offered beside Try Again, which
    /// would retry the same session.
    let hasStoredSession: Bool
    let onOpenTerminal: (Int64) -> Void
    let onNewSession: () -> Void
    /// Resume: Tune once more.
    let onTune: () -> Void
    /// Try Again: the operation that failed, once more.
    let onRetry: () -> Void
    @ViewBuilder let workchat: (Int64) -> Workchat

    var body: some View {
        VStack(spacing: 0) {
            header
            Divider()
            content
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    // MARK: - Header

    private var header: some View {
        HStack(spacing: Spacing.regular) {
            // The status sits under the title: beside it, two buttons leave
            // "not running" no room at the panel's narrowest.
            VStack(alignment: .leading, spacing: 0) {
                Text(TuningChatTexts.title).font(.headline)
                if let status {
                    Text(status)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
            Spacer(minLength: Spacing.regular)
            if let sessionID = resumableSessionID {
                Button(TuningChatTexts.openInTerminal) { onOpenTerminal(sessionID) }
                    .buttonStyle(.kitSecondary)
                    .fixedSize()
            }
            if showsNewSession {
                Button(TuningChatTexts.newSession, action: onNewSession)
                    .buttonStyle(.kitSecondary)
                    .fixedSize()
            }
        }
        .controlSize(.small)
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
    }

    /// The header's status line: Starting… while a start runs, the agent and
    /// its state for a session, none after a failed start.
    private var status: String? {
        switch state {
        case .starting: TuningChatTexts.startingStatus
        case .running: agent.map { TuningChatTexts.status(agent: $0, running: true) }
        case .notRunning: agent.map { TuningChatTexts.status(agent: $0, running: false) }
        case .finished: agent.map { TuningChatTexts.finishedStatus(agent: $0) }
        case .failed: nil
        }
    }

    /// The session Open in Terminal opens: a running or stopped one, never a
    /// finished one (opening it would resume it).
    private var resumableSessionID: Int64? {
        switch state {
        case let .running(id), let .notRunning(id): id
        case .starting, .finished, .failed: nil
        }
    }

    private var showsNewSession: Bool {
        switch state {
        case .running, .notRunning, .finished: true
        case .failed: hasStoredSession
        case .starting: false
        }
    }

    // MARK: - Body

    @ViewBuilder private var content: some View {
        switch state {
        case let .running(id):
            workchat(id)
        case .starting:
            centred {
                ProgressView().controlSize(.small)
                Text(TuningChatTexts.starting)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
            }
        case let .failed(message):
            VStack(spacing: 0) {
                WriteErrorBanner(message: message, onClose: nil)
                centred {
                    Button(TuningChatTexts.tryAgain, action: onRetry)
                        .buttonStyle(.kitPrimary)
                }
            }
        case .notRunning:
            centred {
                notRunningLine
                Button(TuningChatTexts.resume, action: onTune)
                    .buttonStyle(.kitPrimary)
            }
        case .finished:
            centred { notRunningLine }
        }
    }

    private var notRunningLine: some View {
        Text(ReviewAgentChatPanel.notRunningText)
            .font(.callout)
            .foregroundStyle(.secondary)
    }

    private func centred(@ViewBuilder _ body: () -> some View) -> some View {
        VStack(spacing: Spacing.medium, content: body)
            .controlSize(.small)
            .padding(Spacing.medium)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}
