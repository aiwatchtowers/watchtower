import SwiftUI

/// The linked step's box: what the hub saved for the phone, read from
/// Settings → Mobile after the link, with nothing left to choose.
/// "Loading…" until that read has the phone.
struct MobilePairingResult: View {
    typealias Copy = PairingGrants
    let row: MobileSettingsModel.PhoneRow?

    static func allowedText(_ row: MobileSettingsModel.PhoneRow) -> String {
        PairingGrants(saved: row).allowedText
    }

    var body: some View {
        MobilePairingGrantsBox(title: Copy.allowedTitle) {
            if let row {
                Text(Self.allowedText(row)).fixedSize(horizontal: false, vertical: true)
                if let line = PairingGrants(saved: row).phoneSwitchText { caption(line) }
                if !row.pairingLines.isEmpty {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        MobileIndicatorLines(lines: row.pairingLines)
                    }
                }
            } else {
                HStack(spacing: Spacing.regular) {
                    ProgressView().controlSize(.small)
                    caption(MobileSettingsModel.loadingText)
                }
            }
            caption(Copy.changeAccess)
        }
    }

    private func caption(_ text: String) -> some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }
}
