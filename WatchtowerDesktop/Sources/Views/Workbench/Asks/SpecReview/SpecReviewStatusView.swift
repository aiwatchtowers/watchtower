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
    /// The strip's document thread as tall as it draws, up to the cap.
    @State private var threadHeight: CGFloat = 0
    /// The strip's document thread scrolls past this height.
    static let stripThreadMaxHeight: CGFloat = 320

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
                SpecReviewStrandedComments(model: model)
                if offersDocumentThread {
                    documentThread.padding(.top, Spacing.large)
                }
            }
            .frame(maxWidth: PaneWidth.narrowPage)
            .padding(Spacing.page)
            .frame(maxWidth: .infinity)
        }
    }

    /// The whole document's thread needs no result (spec 2026-12-08 §4):
    /// queued, running or failed, it is here; chapters wait for the
    /// result, and a finished review has it on its Summary.
    private var offersDocumentThread: Bool { threads != nil && finished == nil }

    private var documentThread: some View {
        SpecReviewPartDiscussHeader(
            key: SpecReviewThreadKey.documentKey,
            title: "Discuss the document",
            placeholder: "Ask about the document",
            help: "Ask the assistant about the whole document"
        ) {
            SectionHeader(title: "The document", systemImage: "doc.text")
        }
    }

    private var strip: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            stripLine
            SpecReviewStrandedComments(model: model)
            if offersDocumentThread {
                // The classic view is under it: a long thread scrolls in
                // at most `stripThreadMaxHeight` instead of taking the drawer.
                ScrollView {
                    documentThread.onGeometryChange(for: CGFloat.self) { $0.size.height } action: { threadHeight = $0 }
                }
                .frame(height: min(max(threadHeight, 1), Self.stripThreadMaxHeight))
            }
        }
        .padding(Spacing.cozy)
        .card()
    }

    private var stripLine: some View {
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
    }

    private var runButton: some View {
        Button("Run reviewer") { Task { await model.runReviewer(force: true) } }
            .buttonStyle(.kitSecondary)
            .controlSize(.small)
    }
}

/// The drawer's strip above the classic view (`DrawerMode.classic(strip)`)
/// with the screen's threads: a failed review, or one still running while
/// the owner reads, offers the whole document's thread there.
struct SpecReviewDrawerStrip: View {
    let model: SpecReviewModel
    let strip: SpecReviewPresentation.Strip
    let onOpenFindings: () -> Void

    var body: some View {
        SpecReviewStatusView(model: model, style: .strip, onOpenFindings: strip == .banner ? onOpenFindings : nil)
            .environment(\.specReviewThreads, model.threads)
    }
}
