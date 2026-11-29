import AppKit
import DesignKit
import SwiftUI
import UniformTypeIdentifiers
import WatchtowerCore

/// Presents Help → Report a Problem…'s one sheet on the main window (#1527).
/// Every main window carries this host (File → New Window opens more); only
/// the model's `presentingWindow` presents the sheet, so one sheet shows and
/// another window closing never takes the draft with it. Every way the sheet
/// goes away — Cancel/Done, Esc, the binding cleared by SwiftUI, the window
/// closing under it — ends in `closeReportProblem`.
struct ReportProblemSheetHost: ViewModifier {
    @Bindable var appState: AppState
    /// This host's window, read once it is in one.
    @State private var window: ObjectIdentifier?

    func body(content: Content) -> some View {
        content
            .background(HostWindowReader { window = $0 })
            .sheet(item: Self.presented(appState: appState, window: window)) { model in
                Self.sheet(for: model, appState: appState)
            }
            .onChange(of: appState.reportProblemModel?.id, initial: true) { appState.claimReportProblem(for: window) }
            .onChange(of: window) { appState.claimReportProblem(for: window) }
    }

    /// The presented sheet with both of its close paths: the Cancel/Done
    /// button (Esc presses it) and `onDisappear` when the window goes away
    /// under it. Internal so the dismissal tests host exactly this view.
    static func sheet(for model: ReportProblemModel, appState: AppState) -> some View {
        ReportProblemSheet(model: model) { appState.closeReportProblem(model) }
            .frame(
                minWidth: ReportProblemSheet.minWidth,
                idealWidth: ReportProblemSheet.width,
                maxWidth: ReportProblemSheet.width
            )
            .onDisappear { appState.closeReportProblem(model) }
    }

    /// `window`'s binding: the sheet only when `window` presents it. A clear
    /// closes only the sheet shown when the binding was made, so a late
    /// dismissal of a closed sheet never takes a reopened one with it.
    /// Internal for the dismissal tests.
    static func presented(appState: AppState, window: ObjectIdentifier?) -> Binding<ReportProblemModel?> {
        let shown = appState.reportProblemModel(presentedIn: window)
        return Binding(
            get: { appState.reportProblemModel(presentedIn: window) },
            set: { next in
                guard next == nil, let shown else { return }
                appState.closeReportProblem(shown)
            }
        )
    }
}

/// Reports the window its view is in (nil once it leaves it).
private struct HostWindowReader: NSViewRepresentable {
    let changed: (ObjectIdentifier?) -> Void

    func makeNSView(context: Context) -> ReaderView {
        let view = ReaderView()
        view.changed = changed
        return view
    }

    func updateNSView(_ nsView: ReaderView, context: Context) { nsView.changed = changed }

    final class ReaderView: NSView {
        var changed: (ObjectIdentifier?) -> Void = { _ in }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            let window = window.map(ObjectIdentifier.init)
            // Never mutate SwiftUI state inside its view update.
            DispatchQueue.main.async { [changed] in changed(window) }
        }
    }
}

/// The Report a Problem sheet: renders `ReportProblemModel`, owns no logic.
/// Every string comes from `ReportProblemCopy` or the model.
struct ReportProblemSheet: View {
    let model: ReportProblemModel
    let close: () -> Void
    /// The window's link gate (`AllowedURLSchemes`), as `Link`s use it.
    @Environment(\.openURL) private var openURL

    private typealias Copy = ReportProblemCopy

    /// The mockups' width (`docs/design/mockups/report-a-problem/`).
    static let width: CGFloat = 600
    /// The narrowest the sheet goes; the buttons stack below the mockups' width.
    static let minWidth: CGFloat = 360
    /// "What happened?" field: about four lines of body text, as in the mockups.
    static let fieldHeight: CGFloat = 72
    /// The diagnostics block's tallest height (about 15 lines) before it scrolls.
    static let diagnosticsMaxHeight: CGFloat = 220

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.large) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(Copy.title).font(.title3.weight(.semibold))
                Text(model.isCorp ? Copy.corpIntro : Copy.intro)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            field
            diagnostics
            notice
            if !model.isCorp {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    Text(Copy.publicNote).font(.caption).foregroundStyle(.secondary)
                    Button(Copy.discussionsLink) { openURL(ReleaseLinks.discussions) }
                    .buttonStyle(.kitQuiet)
                }
            }
            buttons
        }
        .controlSize(.small)
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .detailBackground()
        // No start here: `AppState.reportProblem()` starts the one run, and a
        // failed run collects again only on Retry.
    }

    // MARK: - What happened?

    private var field: some View {
        @Bindable var model = model
        return VStack(alignment: .leading, spacing: Spacing.small) {
            Text(Copy.fieldLabel).font(.headline)
            ZStack(alignment: .topLeading) {
                TextEditor(text: $model.text)
                    .font(.body)
                    .accessibilityLabel(Copy.fieldLabel)
                    .scrollContentBackground(.hidden)
                    .frame(height: Self.fieldHeight)
                if model.text.isEmpty {
                    Text(model.isCorp ? Copy.corpFieldPlaceholder : Copy.fieldPlaceholder)
                        .foregroundStyle(.tertiary)
                        .padding(.leading, Spacing.small)
                        .allowsHitTesting(false)
                }
            }
            .padding(Spacing.regular)
            .card()
            if model.showsFieldRequired {
                Text(Copy.fieldRequired).font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    // MARK: - Diagnostics block

    private var diagnostics: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(Copy.blockTitle).font(.headline)
            Text(Copy.blockCaption).font(.caption).foregroundStyle(.secondary)
            Group {
                switch model.phase {
                case .collecting:
                    HStack(spacing: Spacing.regular) {
                        ProgressView().controlSize(.small)
                        Text(Copy.loading).font(.caption).foregroundStyle(.secondary)
                    }
                case .failed(let reason):
                    VStack(alignment: .leading, spacing: Spacing.regular) {
                        HStack(alignment: .top, spacing: Spacing.regular) {
                            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Tone.warning)
                            Text(Copy.failed(reason)).font(.caption).fixedSize(horizontal: false, vertical: true)
                        }
                        Text(model.diagnosticsText).font(.caption.monospaced()).textSelection(.enabled)
                        Button(Copy.retry) { model.retry() }.buttonStyle(.kitSecondary)
                    }
                case .ready:
                    // Up to 20 recent errors make the block tall: it scrolls
                    // past `diagnosticsMaxHeight` so the buttons stay on screen,
                    // and hugs a shorter block.
                    ScrollView {
                        Text(model.diagnosticsText)
                            .font(.caption.monospaced())
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .frame(maxHeight: Self.diagnosticsMaxHeight)
                    .fixedSize(horizontal: false, vertical: true)
                }
            }
            .padding(Spacing.medium)
            .frame(maxWidth: .infinity, alignment: .leading)
            .card()
        }
    }

    // MARK: - Notice

    @ViewBuilder private var notice: some View {
        if let text = model.noticeText {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                HStack(alignment: .top, spacing: Spacing.regular) {
                    Image(systemName: noticeIcon).foregroundStyle(noticeIsGood ? Tone.success : Tone.warning)
                    Text(text).font(.caption).fixedSize(horizontal: false, vertical: true)
                }
                if model.offersCopyReport || model.offersCopyLink {
                    HStack(spacing: Spacing.regular) {
                        if model.offersCopyReport {
                            Button(Copy.copyReport) { model.copyReport() }
                                .buttonStyle(.kitSecondary)
                                .disabled(!model.canCopyReport)
                        }
                        if model.offersCopyLink {
                            Button(Copy.copyLink) { model.copyLink() }
                                .buttonStyle(.kitSecondary)
                                .disabled(!model.canCopyLink)
                        }
                    }
                }
            }
        }
    }

    private var noticeIsGood: Bool {
        switch model.notice {
        case .opened, .copied: true
        case .none, .tooLong, .browserFailed, .saveFailed: false
        }
    }

    private var noticeIcon: String {
        switch model.notice {
        case .opened, .copied: "checkmark.circle.fill"
        case .tooLong: "doc.on.clipboard"
        case .none, .browserFailed, .saveFailed: "exclamationmark.triangle.fill"
        }
    }

    // MARK: - Buttons

    private var buttons: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Spacing.regular) {
                Spacer(minLength: 0)
                buttonSet
            }
            VStack(alignment: .trailing, spacing: Spacing.regular) {
                buttonSet
            }
            .frame(maxWidth: .infinity, alignment: .trailing)
        }
    }

    @ViewBuilder private var buttonSet: some View {
        Button(model.afterOpen ? Copy.done : Copy.cancel, action: close)
            .buttonStyle(.kitQuiet)
            .keyboardShortcut(.cancelAction)
        if model.isCorp {
            Button(Copy.saveDiagnostics, action: save)
                .buttonStyle(.kitPrimary)
                .disabled(!model.canSave)
        } else {
            Button(Copy.saveDiagnostics, action: save)
                .buttonStyle(.kitSecondary)
                .disabled(!model.canSave)
            Button(Copy.openIssue) { model.openIssue() }
                .buttonStyle(.kitPrimary)
                .disabled(!model.canOpen)
        }
    }

    /// Save Diagnostics…: the system save panel, then one atomic write.
    private func save() {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = ReportProblemModel.saveFileName(on: Date())
        panel.allowedContentTypes = [.plainText]
        panel.canCreateDirectories = true
        guard panel.runModal() == .OK, let url = panel.url else { return }
        model.save(to: url)
    }
}
