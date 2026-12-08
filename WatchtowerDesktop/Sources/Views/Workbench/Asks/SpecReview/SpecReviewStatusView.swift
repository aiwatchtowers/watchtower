import SwiftUI
import WatchtowerCore

/// The reviewer's state where it has no findings to show yet, or where the
/// classic view is open: queued and running (a progress line), failed,
/// skipped, unreadable or unknown (the reason and **Run reviewer**), and,
/// as the classic view's banner, a finished review (**Open the reviewer's
/// findings**). `.page` fills the spec review screen; `.strip` sits above
/// the classic view.
struct SpecReviewStatusView: View {
    enum Style { case page, strip }

    let model: SpecReviewModel
    let style: Style
    var onOpenFindings: (() -> Void)?
    @Environment(\.specReviewThreads) private var threads

    private var finished: SpecReviewResult? { SpecReviewPresentation.reviewedResult(model.row) }

    /// Failed, skipped, unreadable or unknown: the reviewer can be started again.
    private var canRun: Bool { model.row != nil && !model.isReviewerActive && finished == nil }

    private var line: String {
        if let finished { return "The reviewer has finished: \(SpecReviewPresentation.countsLine(finished))" }
        return SpecReviewPresentation.statusLine(model.row) ?? ""
    }

    var body: some View {
        switch style {
        case .page: page
        case .strip: strip
        }
    }

    private var page: some View {
        ScrollView {
            VStack(spacing: Spacing.medium) {
                if model.isReviewerActive { ProgressView().controlSize(.small) }
                Text(line).font(.callout).multilineTextAlignment(.center)
                if model.isReviewerActive {
                    Text("You can read the spec the usual way meanwhile; the findings open here when it is done.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.center)
                }
                if canRun { runButton }
                // The whole document's thread needs no result (spec
                // 2026-12-08 §4): queued, running or failed, it is here;
                // chapters wait for the result.
                if threads != nil {
                    SpecReviewPartDiscussHeader(
                        key: SpecReviewThreadKey.documentKey,
                        title: "Discuss the document",
                        placeholder: "Ask about the document",
                        help: "Ask the assistant about the whole document"
                    ) {
                        SectionHeader(title: "The document", systemImage: "doc.text")
                    }
                    .padding(.top, Spacing.large)
                }
            }
            .frame(maxWidth: PaneWidth.narrowPage)
            .padding(Spacing.page)
            .frame(maxWidth: .infinity)
        }
    }

    private var strip: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            if model.isReviewerActive {
                ProgressView().controlSize(.mini)
            } else {
                Image(systemName: finished != nil ? "sparkle.magnifyingglass" : "exclamationmark.triangle")
                    .foregroundStyle(finished != nil ? Color.accentColor : Tone.warning)
                    .accessibilityHidden(true)
            }
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(line).font(.callout).fixedSize(horizontal: false, vertical: true)
                if let error = model.lastError {
                    Text(error).font(.caption).foregroundStyle(Tone.error).fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: Spacing.regular)
            if canRun { runButton }
            if finished != nil, let onOpenFindings {
                Button("Open the reviewer's findings", action: onOpenFindings)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        }
        .padding(Spacing.cozy)
        .card()
    }

    private var runButton: some View {
        Button("Run reviewer") { Task { await model.runReviewer(force: true) } }
            .buttonStyle(.kitSecondary)
            .controlSize(.small)
    }
}
