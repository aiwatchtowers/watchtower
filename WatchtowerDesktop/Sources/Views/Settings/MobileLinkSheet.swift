import SwiftUI

/// The pairing sheet of Settings → Mobile over `hub pair --json --stream`
/// (go hub plan 3 Task 23, mockups §11–§13): the QR and its countdown,
/// waiting, the four-digit code with Refuse and Link, linked, each refusal.
/// The code step lists what the phone gets after Link, and the linked step
/// its grants as live controls over `settings` (spec 2026-12-12 §1–§2).
/// The presenter starts the pairing (`start()`) and its dismissal stops it;
/// `onDone` dismisses the sheet.
struct MobilePairingSheet: View {
    typealias Copy = MobilePairingModel
    let model: MobilePairingModel
    /// Settings → Mobile under the sheet: the linked phone's grants write through it.
    let settings: MobileSettingsModel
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
        .modifier(MobileGrantDialogs(model: settings))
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
        case let .sas(code, phone, _, _, _):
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
            if let preview = model.grantsPreview {
                MobilePairingGrantsPreview(preview: preview)
            }
            // The buttons answer the question drawn here, not whatever is on
            // screen when the click lands (a newer line may have replaced it).
            let shown = model.question
            buttons {
                Button(Copy.refuseTitle) { if let shown { model.confirm(false, answering: shown) } }
                    .buttonStyle(.kitSecondary)
                Button(Copy.linkTitle) { if let shown { model.confirm(true, answering: shown) } }
                    .buttonStyle(.kitPrimary)
            }
        case let .linked(phone, _):
            header(Copy.linkedTitle(phone), tone: Tone.success)
            Text(Copy.linkedDetail).foregroundStyle(.secondary)
            linkedGrants(phone)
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

    /// The linked phone's grants, then its lines (mockup frame 2), read from
    /// Settings; "Loading…" until its row is there. A write's failure shows
    /// here as it does under the Settings row.
    private func linkedGrants(_ phone: String) -> some View {
        MobilePairingGrantsBox(title: Copy.grantsTitle(phone)) {
            if let row = model.linkedPhone {
                MobilePhoneGrantsView(model: settings, row: row)
                if !row.pairingLines.isEmpty {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        MobileIndicatorLines(lines: row.pairingLines)
                    }
                }
            } else {
                HStack(spacing: Spacing.regular) {
                    ProgressView().controlSize(.small)
                    Text(MobileSettingsModel.loadingText).font(.caption).foregroundStyle(.secondary)
                }
            }
            // Shown with or without the row: a write may fail as the row goes away.
            if let notice = settings.notice {
                Text(notice)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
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
