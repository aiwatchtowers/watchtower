import SwiftUI

/// The pairing sheet of Settings → Mobile over `hub pair --json --stream`
/// (go hub plan 3 Task 23, mockups §11–§13): the QR and its countdown,
/// waiting, the four-digit code with Refuse and Link, linked, each refusal.
/// The code step has a switch per grant, which Link saves with the phone,
/// and the linked step shows what was saved (spec 2026-12-24).
/// The presenter starts the pairing (`start()`) and its dismissal stops it;
/// `onDone` dismisses the sheet.
struct MobilePairingSheet: View {
    typealias Copy = MobilePairingModel
    let model: MobilePairingModel
    /// The sheet's width; the design shots narrow it.
    var width: CGFloat = 380
    let onDone: () -> Void

    var body: some View {
        VStack(spacing: Spacing.medium) {
            content
        }
        .frame(minHeight: 280)
        .multilineTextAlignment(.center)
        .padding(Spacing.wide)
        .frame(width: width)
    }

    @ViewBuilder
    private var content: some View {
        switch model.step {
        case .starting:
            header(Copy.title)
            Text(Copy.startingText).foregroundStyle(.secondary)
            ProgressView().controlSize(.small)
            buttons { Button(Copy.cancelTitle, action: onDone).buttonStyle(.kitSecondary) }
        case .qr, .waiting:
            header(Copy.title)
            if let image = model.qrImage {
                Image(decorative: image, scale: 1)
                    .interpolation(.none)
                    .resizable()
                    .frame(width: 220, height: 220)
                    .accessibilityLabel(Copy.qrAccessibilityLabel)
                Text(Copy.scanText).foregroundStyle(.secondary)
            } else {
                ProgressView().controlSize(.small)
            }
            if case .waiting = model.step {
                Text(Copy.waitingText).foregroundStyle(.secondary)
            }
            if model.showsCode, let warning = model.relayOnlyWarning {
                Text(warning)
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if model.showsCode {
                Text(model.countdownText).monospacedDigit().foregroundStyle(.secondary)
            }
            buttons {
                if model.showsCode {
                    Button(Copy.newCodeTitle) { Task { await model.start() } }.buttonStyle(.kitSecondary)
                }
                Button(Copy.doneTitle, action: onDone).buttonStyle(.kitSecondary).keyboardShortcut(.cancelAction)
            }
        case let .sas(code, phone, _, typingRequested, linkedBefore):
            header(Copy.linkQuestion(phone))
            Text(Copy.checkCodeText).foregroundStyle(.secondary)
            if let warning = model.relayMoveWarning {
                // Q6 (#2191): Link moves this Mac from iCloud to Relay.
                Text(warning)
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Text(code)
                .font(.largeTitle.weight(.semibold))
                .monospacedDigit()
                .kerning(Spacing.small)
            if let choice = model.choice, let shown = model.question {
                MobilePairingGrantsChoice(
                    grants: choice, typingRequested: typingRequested, linkedBefore: linkedBefore,
                    isLocked: model.isLocked
                ) { model.setGrant($0, $1, answering: shown) }
            }
            codeButtons
        case let .linked(phone, _):
            header(Copy.linkedTitle(phone), tone: Tone.success)
            Text(Copy.linkedDetail).foregroundStyle(.secondary)
            MobilePairingResult(row: model.linkedPhone)
            buttons { Button(Copy.doneTitle, action: onDone).buttonStyle(.kitPrimary) }
        case .refused(let reason):
            header(Copy.refusalText(reason), tone: Tone.error)
            buttons {
                Button(Copy.refusalAction(reason)) { Task { await model.start() } }.buttonStyle(.kitPrimary)
                Button(Copy.doneTitle, action: onDone).buttonStyle(.kitSecondary)
            }
        case .failed(let message):
            header(Copy.unknownRefusal, tone: Tone.error)
            Text(message).font(.caption).foregroundStyle(.secondary)
            buttons {
                Button(Copy.tryAgainTitle) { Task { await model.start() } }.buttonStyle(.kitPrimary)
                Button(Copy.doneTitle, action: onDone).buttonStyle(.kitSecondary)
            }
        }
    }

    /// Refuse and Link answer the question drawn here, not whatever is on
    /// screen when the click lands (a newer line may have replaced it). After
    /// an answer only Done is left: the hub may stay silent for up to a minute.
    private var codeButtons: some View {
        let shown = model.question
        return buttons {
            if model.isLocked {
                Button(Copy.doneTitle, action: onDone).buttonStyle(.kitSecondary).keyboardShortcut(.cancelAction)
            } else {
                Button(Copy.refuseTitle) { if let shown { model.confirm(false, answering: shown) } }
                    .buttonStyle(.kitSecondary)
            }
            Button(model.sent == .link ? Copy.linkingTitle : Copy.linkTitle) {
                if let shown { model.confirm(true, answering: shown) }
            }
            .buttonStyle(.kitPrimary)
            .disabled(model.isLocked)
        }
    }

    private func header(_ text: String, tone: Color = .primary) -> some View {
        Text(text)
            .font(.title3.weight(.semibold))
            .foregroundStyle(tone)
    }

    private func buttons<Content: View>(@ViewBuilder _ content: () -> Content) -> some View {
        HStack(spacing: Spacing.regular) { content() }
            .padding(.top, Spacing.regular)
    }
}
