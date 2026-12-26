import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// One category of the Notifications screen's **By kind** list: the
/// category's title with its header chips (they switch every row; dashed
/// when the rows differ), then one row per kind with its **Mac** and
/// **iPhone** chips. An always-on kind shows the lock label instead of its
/// Mac chip; a chip is dimmed where the kind has no such delivery, or where
/// the organization keeps it off the iPhone (then the card says so).
struct NotificationsKindCard: View {
    @Bindable var model: NotificationsViewModel
    let categoryID: String
    let title: String
    /// U7: the Workbench line for agents without an idle signal (codex),
    /// shown under "Session stopped or finished"; nil when every agent has one.
    let idleCaption: String?

    static let lockedLabel = "🔒 Always on · Mac"
    /// The kind whose row carries the idle caption.
    static let idleCaptionKind = NotificationKind.agentSessionStopped.rawValue

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                HStack(spacing: Spacing.medium) {
                    Text(title).font(.body.weight(.semibold))
                    Spacer(minLength: Spacing.medium)
                    chips(
                        mac: model.categoryChip(categoryID, .mac),
                        phone: model.categoryChip(categoryID, .phone),
                        subject: title
                    ) { device, on in
                        Task { await model.setCategory(categoryID, device, on) }
                    }
                }
                if let caption = model.categoryCaption(categoryID) {
                    Text(caption).font(.caption).foregroundStyle(.secondary)
                }
            }
            ForEach(model.kinds(in: categoryID), id: \.id) { kind in
                row(kind)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
    }

    private func row(_ kind: NotificationKindState) -> some View {
        HStack(alignment: .center, spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(kind.title)
                if let caption = Self.rowCaption(kind: kind, idleCaption: idleCaption) {
                    Text(caption).font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: Spacing.medium)
            chips(mac: model.kindChip(kind, .mac), phone: model.kindChip(kind, .phone) ?? .disabled,
                  subject: kind.title) { device, on in
                Task { await model.setRoute(kind.id, device, on) }
            }
        }
    }

    /// The Mac chip (or the lock label when `mac` is nil) and the iPhone chip.
    @ViewBuilder
    private func chips(
        mac: ToggleChip.State?,
        phone: ToggleChip.State,
        subject: String,
        press: @escaping (NotificationDevice, Bool) -> Void
    ) -> some View {
        HStack(spacing: Spacing.small) {
            if let mac {
                ToggleChip(title: "Mac", state: mac) {
                    press(.mac, mac.turnsOn)
                }
                .help("\(subject) on this Mac")
            } else {
                Text(Self.lockedLabel)
                    .font(.caption)
                    .lineLimit(1)
                    .fixedSize()
                    .foregroundStyle(.secondary)
                    .help("Always on for the Mac; only Pause all silences it")
            }
            ToggleChip(title: "iPhone", state: phone) {
                press(.phone, phone.turnsOn)
            }
            .help("\(subject) on linked iPhones")
        }
    }

    /// A row's caption: the catalog's, and under "Session stopped or
    /// finished" the idle line (U7, PROJ-11's Codex limits).
    static func rowCaption(kind: NotificationKindState, idleCaption: String?) -> String? {
        let parts = [kind.caption, kind.id == idleCaptionKind ? idleCaption ?? "" : ""].filter { !$0.isEmpty }
        return parts.isEmpty ? nil : parts.joined(separator: "\n")
    }
}
