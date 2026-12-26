import SwiftUI

/// The "What this phone may do" box under the code to check: one switch per
/// grant, which Link saves with the phone (spec 2026-12-24). Locked once an
/// answer is out.
struct MobilePairingGrantsChoice: View {
    typealias Copy = PairingGrants
    let grants: PairingGrants
    /// The phone's hello asks to type: marked while typing is off, never turned on for it.
    let typingRequested: Bool
    let linkedBefore: Bool
    let isLocked: Bool
    let onSet: (PairingGrants.Kind, Bool) -> Void

    var body: some View {
        MobilePairingGrantsBox(title: Copy.boxTitle) {
            Text(Copy.boxDetail)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            ForEach(PairingGrants.Kind.allCases, id: \.self) { row($0) }
            Text(Copy.footer(linkedBefore: linkedBefore))
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    /// `SettingRow` gives VoiceOver the title as the switch's label and the caption as its hint.
    private func row(_ grant: PairingGrants.Kind) -> some View {
        let asks = grant == .typing && typingRequested && !grants.typing
        let needsTyping = grant == .startSessions && !grants.typing
        return SettingRow(
            title: grant.title, caption: grants.caption(grant, requested: asks), captionTone: asks ? Color.accentColor : nil
        ) {
            Toggle(isOn: Binding(get: { grants.has(grant) }, set: { onSet(grant, $0) })) { EmptyView() }
                .labelsHidden()
        }
        .fixedSize(horizontal: false, vertical: true)
        .disabled(isLocked || needsTyping)
        .opacity(needsTyping ? 0.5 : 1)
        .padding(.leading, grant == .startSessions ? Spacing.large : 0)
    }
}

/// The sheet's grants box: a small title over its rows, on a card fill, left-aligned.
struct MobilePairingGrantsBox<Content: View>: View {
    let title: String
    @ViewBuilder let content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(title).font(.body.weight(.semibold))
            content
        }
        .multilineTextAlignment(.leading)
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}
