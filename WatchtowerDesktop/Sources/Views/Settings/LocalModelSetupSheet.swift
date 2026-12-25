import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// The window that sets up a local model, over the app's `LocalModelSetup`.
/// Closing it stops nothing but a look for Ollama.
struct LocalModelSetupSheet: View {
    private typealias Screen = LocalModelSetupScreen
    private static let width: CGFloat = 470
    /// Of a long message at most; the rest scrolls. A line cut in half at the
    /// bottom shows that there is more.
    private static let messageHeight: CGFloat = 124

    let setup: LocalModelSetup
    /// What a press came from.
    var event: @MainActor () -> NSEvent? = { NSApplication.shared.currentEvent }
    /// The last screen before the window closes, shown while it goes away.
    @State private var last: LocalModelSetupScreen?

    private var screen: Screen {
        let now = Screen(setup)
        return setup.isOpen ? now : last ?? now
    }

    var body: some View {
        let screen = screen
        VStack(alignment: .leading, spacing: Spacing.cozy) {
            if let title = screen.title {
                header(title, step: screen.step)
                ForEach(Array(screen.lines.enumerated()), id: \.offset) { line($0.element, isBusy: screen.isBusy) }
                foot(screen)
            } else {
                ProgressView()
                    .controlSize(.small)
                    .accessibilityLabel(LocalOnlyCopy.checking)
                    .frame(maxWidth: .infinity)
                    .padding(Spacing.page)
            }
        }
        .controlSize(.small)
        .font(.body)
        .padding(Spacing.large)
        .frame(width: Self.width)
        .background { escape(screen.escape) }
        .onChange(of: screen, initial: true) { _, shown in
            if setup.isOpen { last = shown }
        }
    }

    /// Escape also where no button says Cancel, or none is there yet.
    private func escape(_ action: Screen.Action) -> some View {
        Button("") { press(action) }
            .keyboardShortcut(.cancelAction)
            .hidden()
    }

    private func header(_ title: String, step: String?) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if let step { Text(step).font(.caption).foregroundStyle(.secondary) }
            Text(title)
                .font(.headline)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityAddTraits(.isHeader)
        }
    }

    @ViewBuilder
    private func line(_ line: Screen.Line, isBusy: Bool) -> some View {
        switch line {
        case let .text(text, bold): paragraph(Self.styled(text, bold: bold))
        case .note(let text): paragraph(AttributedString(text)).font(.caption).foregroundStyle(.secondary).monospacedDigit()
        case .warning(let text): paragraph(AttributedString(text)).foregroundStyle(Tone.warning)
        case .success(let text): paragraph(AttributedString(text)).foregroundStyle(Tone.success)
        case let .waiting(text, small):
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                ProgressView().controlSize(.mini).accessibilityHidden(true)
                paragraph(AttributedString(text)).font(small ? .caption : .body).foregroundStyle(small ? .secondary : .primary)
            }
        case .bar(let percent):
            ProgressView(value: percent.map(Double.init), total: 100)
                .progressViewStyle(.linear)
                .accessibilityLabel(Screen.download)
        case .model(let card): model(card, isBusy: isBusy)
        }
    }

    /// A program's message can be as long as it likes; the window cannot.
    @ViewBuilder
    private func paragraph(_ text: AttributedString) -> some View {
        let whole = Text(text).fixedSize(horizontal: false, vertical: true).textSelection(.enabled)
        if Self.isLong(String(text.characters)) {
            ScrollView { whole.frame(maxWidth: .infinity, alignment: .leading) }
                .frame(maxHeight: Self.messageHeight)
                .fixedSize(horizontal: false, vertical: true)
        } else {
            whole
        }
    }

    /// More than fits in `messageHeight`, roughly.
    private static func isLong(_ text: String) -> Bool {
        text.count > 480 || text.count(where: \.isNewline) > 7
    }

    private static func styled(_ text: String, bold: String) -> AttributedString {
        var styled = AttributedString(text)
        if !bold.isEmpty, let range = styled.range(of: bold) { styled[range].inlinePresentationIntent = .stronglyEmphasized }
        return styled
    }

    private func model(_ card: Screen.ModelCard, isBusy: Bool) -> some View {
        Button { click { setup.choose(card.tag) } } label: {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Image(systemName: card.isSelected ? "largecircle.fill.circle" : "circle")
                    .foregroundStyle(card.isSelected ? Color.accentColor : .secondary)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    HStack(spacing: Spacing.compact) {
                        Text(card.name).fontWeight(.semibold).foregroundStyle(card.isEnabled ? .primary : .secondary)
                        if card.isRecommended { Chip(text: Screen.recommended, color: Tone.success) }
                        if card.isInstalled { Chip(text: Screen.installed, color: .secondary) }
                    }
                    ForEach(card.details, id: \.self) { detail in
                        Text(detail).font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 0)
            }
            .padding(Spacing.cozy)
            .card(selected: card.isSelected, fill: card.isSelected ? Fill.selected : Fill.card)
            .contentShape(Rectangle())
        }
        .buttonStyle(ModelCardStyle())
        .disabled(!card.isEnabled || isBusy)
        .accessibilityAddTraits(card.isSelected ? .isSelected : [])
    }

    private func foot(_ screen: Screen) -> some View {
        HStack(spacing: Spacing.regular) {
            if let leading = screen.leading { button(leading) }
            Spacer(minLength: Spacing.regular)
            if screen.isBusy { ProgressView().controlSize(.small).accessibilityLabel(LocalOnlyCopy.checking) }
            ForEach(screen.buttons, id: \.title) { button($0) }
        }
        .padding(.top, Spacing.compact)
    }

    @ViewBuilder
    private func button(_ button: Screen.Button) -> some View {
        let plain = Button(button.title) { click { press(button.action) } }.disabled(!button.isEnabled).font(nil)
        if button.isProminent {
            plain.buttonStyle(.kitPrimary).keyboardShortcut(.defaultAction)
        } else {
            plain.buttonStyle(.kitSecondary)
        }
    }

    /// Not for the second click of a double click: another button may be under
    /// the pointer by then, such as Cancel where Try Again was.
    private func click(_ action: () -> Void) {
        guard !DictationMicView.isSecondOfDoubleClick(event()) else { return }
        action()
    }

    private func press(_ action: Screen.Action) {
        switch action {
        case .close: setup.sheetClosed()
        case .cancel: setup.cancel()
        case .openSite: setup.openOllamaSite()
        case .openOllama: setup.openOllama()
        case .useThisMac: setup.useThisMac()
        case .retry: setup.retry()
        case .download: setup.startDownload()
        case .chooseAnotherModel: setup.chooseAnotherModel()
        case .cancelDownload: setup.cancelDownload()
        }
    }
}

/// `.plain` fades a disabled label, and with it the reason the model can't be
/// chosen.
private struct ModelCardStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label.opacity(configuration.isPressed ? 0.7 : 1)
    }
}
