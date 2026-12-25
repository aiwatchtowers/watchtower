import DesignKit
import SwiftUI
import WatchtowerCore

/// The window that sets up a local model, over the app's `LocalModelSetup`.
/// Closing it stops nothing but a look for Ollama.
struct LocalModelSetupSheet: View {
    private typealias Screen = LocalModelSetupScreen
    private static let width: CGFloat = 470
    /// A program's message can be as long as it likes; the window cannot.
    private static let messageLines = 8

    let setup: LocalModelSetup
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
                header(title, number: screen.number)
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
        Button(LocalOnlyCopy.cancel) { press(action) }
            .keyboardShortcut(.cancelAction)
            .opacity(0)
            .accessibilityHidden(true)
    }

    private func header(_ title: String, number: Int?) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if let number { Text("Step \(number) of 3").font(.caption).foregroundStyle(.secondary) }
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
                .accessibilityLabel("Download")
        case .model(let card): model(card, isBusy: isBusy)
        }
    }

    private func paragraph(_ text: AttributedString) -> some View {
        Text(text)
            .lineLimit(Self.messageLines)
            .fixedSize(horizontal: false, vertical: true)
            .textSelection(.enabled)
    }

    private static func styled(_ text: String, bold: String) -> AttributedString {
        var styled = AttributedString(text)
        if !bold.isEmpty, let range = styled.range(of: bold) { styled[range].inlinePresentationIntent = .stronglyEmphasized }
        return styled
    }

    private func model(_ card: Screen.ModelCard, isBusy: Bool) -> some View {
        Button { setup.choose(card.tag) } label: {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Image(systemName: card.isSelected ? "largecircle.fill.circle" : "circle")
                    .foregroundStyle(card.isSelected ? Color.accentColor : .secondary)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    HStack(spacing: Spacing.compact) {
                        Text(card.name).fontWeight(.semibold)
                        if card.isRecommended { Chip(text: "Recommended", color: Tone.success) }
                        if card.isInstalled { Chip(text: "Installed", color: .secondary) }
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
            .opacity(card.isEnabled ? 1 : 0.5)
        }
        .buttonStyle(.plain)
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
        let plain = Button(button.title) { press(button.action) }.disabled(!button.isEnabled).font(nil)
        if button.isProminent {
            plain.buttonStyle(.kitPrimary).keyboardShortcut(.defaultAction)
        } else {
            plain.buttonStyle(.kitSecondary)
        }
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
