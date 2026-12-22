import SwiftUI

/// The Relay card with its actions, the deletion's confirmation (D2) and the Deleted card's StoreKit read (D4, D7):
/// Settings → Towers' and onboarding Welcome's (#3349). The screen it is on owns the subscription push
/// (`showsSubscription`) and says when the owner left it (`RelayAccountDeletion.cardScreenLeft`).
struct RelayAccountCard: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.openURL) private var openURL
    /// Welcome's card: shown only while the phone holds a relay key or a deletion is not idle (`WelcomeView.relayCard`).
    let onboarding: Bool
    /// A card to show in place of the environment's (the screenshot tour's frames); its actions do nothing.
    let override: RelayCardModel?
    /// The deletion's confirmation already open, over these Macs (the screenshot tour's D2).
    let initialDeletion: (unlinked: [String], onICloud: [String])?
    @Binding var showsSubscription: Bool
    /// The deletion's confirmation (D2) is open, with this message.
    @State private var confirmingDeletion: String?
    /// The relay ids the open confirmation lists as unlinked: the only Macs its Delete tells (G1).
    @State private var confirmedUnlinked: [String] = []
    /// StoreKit's Relay subscription, read while the Deleted card shows (D4, D7); `.unknown` until StoreKit answers (or
    /// when its read timed out or was cut short): the card then offers Manage Subscription.
    @State private var subscription = StoreKitSubscription.unknown
    /// The card is on screen: a Deleted state that arrives meanwhile is seen.
    @State private var visible = false

    private var card: RelayCardModel? {
        if let override { return override }
        let hasIdentity = (try? env.relay.hasIdentity()) == true
        let model = MacsView.relayCard(
            availability: env.relay.availability, center: env.relayAccount, deletion: env.relayDeletion,
            hasIdentity: hasIdentity, subscription: subscription
        )
        guard onboarding else { return model }
        return WelcomeView.relayCard(model, deletion: env.relayDeletion?.state ?? .idle, hasIdentity: hasIdentity)
    }

    private var deletionState: RelayAccountDeletion.State { env.relayDeletion?.state ?? .idle }

    private var showsDeleted: Bool {
        if case .deleted = deletionState { return true }
        return false
    }

    var body: some View {
        if let card {
            RelayCardView(card: card, act: act)
                .confirmationDialog(
                    RelayAccountDeletionCopy.title,
                    isPresented: Binding(get: { confirmingDeletion != nil }, set: { if !$0 { confirmingDeletion = nil } }),
                    titleVisibility: .visible, presenting: confirmingDeletion
                ) { _ in
                    Button(RelayAccountDeletionCopy.deleteButton, role: .destructive) {
                        guard override == nil, let deletion = env.relayDeletion else { return }
                        let confirmed = confirmedUnlinked
                        Task { await deletion.start(confirmed: confirmed) }
                    }
                    Button(RelayAccountDeletionCopy.manageSubscription) {
                        guard override == nil else { return }
                        manageSubscription()
                    }
                } message: { message in
                    Text(message)
                }
                .task {
                    guard let initialDeletion else { return }
                    confirmingDeletion = RelayAccountDeletionCopy.message(
                        unlinked: initialDeletion.unlinked, onICloud: initialDeletion.onICloud
                    )
                }
                .task(id: showsDeleted) {
                    guard showsDeleted, let read = env.relayEntitlement else { return }
                    subscription = await read()
                }
                // The Deleted card itself was on screen (E5): only then may leaving the screen end its message.
                .onAppear {
                    visible = true
                    env.relayDeletion?.deletedCardShown()
                }
                .onDisappear { visible = false }
                .onChange(of: deletionState) {
                    if visible { env.relayDeletion?.deletedCardShown() }
                }
        }
    }

    private func act(_ action: RelayCardModel.Action) {
        guard override == nil else { return }
        RelaySubscriptionPress.card(
            action, center: env.relayAccount, deletion: env.relayDeletion, open: { showsSubscription = true },
            confirmDeletion: {
                guard let deletion = env.relayDeletion else { return }
                Task {
                    let macs = await deletion.confirmationMacs()
                    confirmedUnlinked = macs.unlinkedIDs
                    confirmingDeletion = RelayAccountDeletionCopy.message(unlinked: macs.unlinked, onICloud: macs.onICloud)
                }
            },
            manage: manageSubscription
        )
    }

    /// Apple's subscriptions sheet; Apple's page when it cannot show.
    private func manageSubscription() {
        Task {
            guard await !StoreKitRelayStore.showManageSubscriptions() else { return }
            if let url = RelaySubscriptionModel.manageSubscriptionPage { openURL(url) }
        }
    }
}
