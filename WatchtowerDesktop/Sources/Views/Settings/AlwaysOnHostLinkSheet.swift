import SwiftUI
import WatchtowerCore

/// The link sheet (UI spec §2.3): the code the host printed, the four digits
/// to check on both screens, then linked or why not.
struct AlwaysOnHostLinkSheet: View {
    typealias Copy = AlwaysOnHostLinkModel
    @Bindable var model: AlwaysOnHostLinkModel
    let onClose: () -> Void

    var body: some View {
        VStack(spacing: Spacing.medium) {
            content
        }
        .frame(minHeight: 280)
        .multilineTextAlignment(.center)
        .padding(Spacing.wide)
        .frame(width: 380)
    }

    @ViewBuilder private var content: some View {
        switch model.step {
        case .code:
            header(Copy.title)
            Text(Copy.codeText).foregroundStyle(.secondary)
            TextField(Copy.codePlaceholder, text: $model.code)
                .textFieldStyle(.kit)
                .frame(width: 200)
                .onSubmit { Task { await model.submit() } }
            buttons {
                Button(Copy.cancelTitle, action: onClose).buttonStyle(.kitSecondary).keyboardShortcut(.cancelAction)
                Button(Copy.continueTitle) { Task { await model.submit() } }
                    .buttonStyle(.kitPrimary)
                    .disabled(!model.canContinue)
                    .keyboardShortcut(.defaultAction)
            }
        case .connecting:
            header(Copy.title)
            HStack(spacing: Spacing.regular) {
                ProgressView().controlSize(.small)
                Text(Copy.connectingText).foregroundStyle(.secondary)
            }
            buttons { Button(Copy.cancelTitle, action: onClose).buttonStyle(.kitSecondary).keyboardShortcut(.cancelAction) }
        case .sas(let sas):
            header(Copy.sasTitle)
            Text(Copy.sasText).foregroundStyle(.secondary)
            if let warning = model.relayMoveWarning {
                Text(warning).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
            }
            Text(sas).font(.largeTitle.weight(.semibold)).monospacedDigit().kerning(Spacing.small)
            buttons {
                Button(Copy.refuseTitle) { model.confirm(false) }.buttonStyle(.kitSecondary)
                Button(Copy.linkTitle) { model.confirm(true) }.buttonStyle(.kitPrimary).keyboardShortcut(.defaultAction)
            }
        case .linked:
            header(Copy.linkedTitle, tone: Tone.success)
            Text(Copy.linkedText).foregroundStyle(.secondary)
            buttons { Button(Copy.doneTitle, action: onClose).buttonStyle(.kitPrimary).keyboardShortcut(.defaultAction) }
        case let .refused(title, hint):
            header(title, tone: Tone.error)
            if let hint {
                Text(hint).foregroundStyle(.secondary)
            }
            buttons {
                Button(Copy.tryAgainTitle) { model.tryAgain() }.buttonStyle(.kitPrimary).keyboardShortcut(.defaultAction)
                Button(Copy.doneTitle, action: onClose).buttonStyle(.kitSecondary)
            }
        }
    }

    private func header(_ text: String, tone: Color = .primary) -> some View {
        Text(text).font(.title3.weight(.semibold)).foregroundStyle(tone)
    }

    private func buttons<Content: View>(@ViewBuilder _ content: () -> Content) -> some View {
        HStack(spacing: Spacing.regular) { content() }.padding(.top, Spacing.regular)
    }
}
