import SwiftUI

/// The three-slots screen (`RelaySlotsModel`): inline on the link screen before the owner confirmed the code, or
/// from a finishing link's **Manage Macs** in Settings → Macs, or from the Relay card's towers row (#3548). Remove asks first (an unlink, or a finishing link's
/// cancel), shows "Removing…" with the other rows disabled, and a failure turns the title and the row's action into
/// "Try Again". After a removal the link goes on by itself.
struct RelaySlotsView: View {
    @Environment(LinkingViewModel.self) private var linking
    @Environment(\.dynamicTypeSize) private var typeSize
    let onClose: () -> Void
    /// After each removal, done or failed.
    private let onRemoved: () async -> Void
    @State private var asking: RelaySlotsModel.Ask?

    /// `asking`: a Remove's confirmation already open (the screenshot tour's frame).
    /// Opened once the screen is on (an alert set before it has a window is not presented).
    private let initialAsk: RelaySlotsModel.Ask?

    init(
        asking: RelaySlotsModel.Ask? = nil, onRemoved: @escaping () async -> Void = {}, onClose: @escaping () -> Void
    ) {
        self.onRemoved = onRemoved
        self.onClose = onClose
        initialAsk = asking
    }

    var body: some View {
        let model = RelaySlotsModel(state: linking.relaySlots, links: linking.links, promoted: linking.promotedLinks)
        NavigationStack {
            List {
                Section {
                    Text(model.title)
                        .font(TypeScale.rowTitle)
                        .macsListRow()
                    if model.isLoading {
                        ProgressView()
                            .frame(maxWidth: .infinity)
                            .macsListRow()
                    }
                    if let retry = model.retryTitle {
                        Button(retry) { Task { await linking.reloadSlots() } }
                            .buttonStyle(BannerButtonStyle())
                            .macsListRow()
                    }
                    ForEach(model.rows) { row in
                        slotRow(row)
                            .macsListRow()
                    }
                    Text(model.footnote)
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .macsListRow()
                }
            }
            .macsList()
            .navigationTitle(model.navigationTitle)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(model.closeTitle, action: onClose)
                        .disabled(linking.relaySlots.removing != nil)
                }
            }
        }
        // As the close button: a swipe would drop the running removal's answer.
        .interactiveDismissDisabled(linking.relaySlots.removing != nil)
        .task {
            if let initialAsk { asking = initialAsk }
        }
        // An alert, not a dialog: both buttons show at every width (iOS hides a dialog's cancel button in a popover).
        .alert(
            asking?.title ?? "", isPresented: Binding(get: { asking != nil }, set: { if !$0 { asking = nil } }),
            presenting: asking
        ) { ask in
            Button(ask.confirm, role: .destructive) {
                remove(ask.mac, confirmed: ask.kind)
            }
            Button(ask.keep, role: .cancel) {}
        } message: { ask in
            if let message = ask.message {
                Text(message)
            }
        }
    }

    private func remove(_ mac: String, confirmed: RelaySlotsModel.Kind) {
        Task {
            await linking.removeFromSlots(mac, confirmed: confirmed)
            await onRemoved()
        }
    }

    /// At the accessibility text sizes the action goes under the name, which then wraps instead of truncating.
    @ViewBuilder private func slotRow(_ row: RelaySlotsModel.Row) -> some View {
        if typeSize.isAccessibilitySize {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                FlatRow(icon: .symbol("laptopcomputer", tone: .secondary), title: row.name, titleLineLimit: 3, insets: EdgeInsets()) {
                    if let sub = row.sub {
                        Text(sub)
                    }
                }
                slotAction(row)
            }
        } else {
            FlatRow(icon: .symbol("laptopcomputer", tone: .secondary), title: row.name, titleLineLimit: 1, insets: EdgeInsets()) {
                if let sub = row.sub {
                    Text(sub)
                }
            } trailing: {
                slotAction(row)
            }
        }
    }

    @ViewBuilder private func slotAction(_ row: RelaySlotsModel.Row) -> some View {
        if row.action == .removing {
            // In the trailing slot (the row's text keeps its line), the spinner centred on the text.
            HStack(alignment: .center, spacing: Spacing.compact) {
                Text(row.action.title)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                ProgressView()
                    .controlSize(.small)
            }
            .fixedSize()
        } else {
            Button(row.action.title) {
                if let ask = RelaySlotsModel.ask(for: row, managing: linking.relaySlots.managing) {
                    asking = ask
                } else {
                    remove(row.id, confirmed: row.kind)
                }
            }
            .buttonStyle(BannerButtonStyle())
            .disabled(row.isDisabled)
        }
    }
}
