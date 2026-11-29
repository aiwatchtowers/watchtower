import SwiftUI

/// "Linked to <Mac name>". Continue asks for notification permission, then
/// opens Now.
struct LinkedView: View {
    @Environment(LinkingViewModel.self) private var linking
    let macName: String

    var body: some View {
        LinkOutcomeLayout(systemImage: "checkmark.circle.fill", tone: .green, title: "Linked to \(macName)") {
            Button {
                Task { await linking.finish() }
            } label: {
                Text("Continue")
            }
            .buttonStyle(ProminentActionStyle())
        }
    }
}

/// Why the scan did not link, with a new scan when one can help, and Subscribe when Relay would link this code
/// (#2488): once the purchase is done the sheet closes and the kept code opens again.
struct LinkFailureView: View {
    @Environment(LinkingViewModel.self) private var linking
    @Environment(AppEnvironment.self) private var env
    let failure: LinkFailure
    /// Subscribe shown whatever the build (the screenshot tour's frames, whose environment has no relay).
    private let showsSubscribeAnyway: Bool
    @State private var showsSubscription = false

    init(failure: LinkFailure, showsSubscribeAnyway: Bool = false) {
        self.failure = failure
        self.showsSubscribeAnyway = showsSubscribeAnyway
    }

    private var offersSubscribe: Bool {
        showsSubscribeAnyway
            || failure.offersSubscribe(relay: env.relay.availability, hasAccountCenter: env.relayAccount != nil)
    }

    var body: some View {
        LinkOutcomeLayout(systemImage: "exclamationmark.triangle", title: failure.title, detail: failure.hint(offersSubscribe: offersSubscribe)) {
            if offersSubscribe {
                Button {
                    showsSubscription = true
                } label: {
                    Text(LinkFailure.subscribeTitle)
                }
                .buttonStyle(ProminentActionStyle())
            }
            if let retry = failure.retryTitle {
                Button {
                    Task { await linking.retryFailedCode() }
                } label: {
                    Text(retry)
                }
                .buttonStyle(ProminentActionStyle())
            }
            if failure.offersScan {
                if offersSubscribe {
                    scanAgain.buttonStyle(SecondaryActionStyle())
                } else {
                    scanAgain.buttonStyle(ProminentActionStyle())
                }
            }
            Button {
                linking.dismiss()
            } label: {
                Text("Close")
            }
            .buttonStyle(SecondaryActionStyle())
        }
        .sheet(isPresented: $showsSubscription) {
            NavigationStack {
                RelaySubscriptionView()
                    .toolbar {
                        ToolbarItem(placement: .cancellationAction) {
                            Button(RelayBannerModel.sheetClose) { showsSubscription = false }
                        }
                    }
            }
        }
        // Bought, or a restore that found the subscription: the route now reads paying. Any other state (cancelled,
        // pending, refused, not confirmed) leaves the refusal and its Subscribe.
        .onChange(of: env.relayAccount?.purchase) { _, purchase in
            guard showsSubscription, LinkFailure.retriesAfter(purchase) else { return }
            showsSubscription = false
            Task { await linking.retryFailedCode() }
        }
    }

    private var scanAgain: some View {
        Button {
            linking.startScan()
        } label: {
            Text("Scan again")
        }
    }
}

/// An icon in its tone, a title, an optional detail line under it, and the
/// actions at the bottom.
private struct LinkOutcomeLayout<Actions: View>: View {
    let systemImage: String
    var tone: PhoneTone = .secondary
    let title: String
    var detail: String?
    @ViewBuilder let actions: Actions

    var body: some View {
        VStack(spacing: Spacing.page) {
            Spacer()
            Image(systemName: systemImage)
                .font(.system(size: PhoneMetrics.outcomeSymbol))
                .foregroundStyle(tone.color)
            VStack(spacing: Spacing.regular) {
                Text(title)
                    .font(TypeScale.screenTitle)
                    .multilineTextAlignment(.center)
                if let detail {
                    Text(detail)
                        .multilineTextAlignment(.center)
                        .foregroundStyle(.secondary)
                }
            }
            Spacer()
            VStack(spacing: Spacing.medium) {
                actions
            }
        }
        .padding(.horizontal, Spacing.page)
        .padding(.vertical, Spacing.large)
    }
}
