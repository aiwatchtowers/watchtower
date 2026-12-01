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

/// Why the scan did not link, with a new scan when one can help, and Subscribe when Relay would lift the refusal and
/// the code is kept (#2488): the kept code opens again once the account center says this phone pays
/// (`LinkingViewModel.followSubscription`), whether or not the sheet is still open.
struct LinkFailureView: View {
    @Environment(LinkingViewModel.self) private var linking
    @Environment(AppEnvironment.self) private var env
    let failure: LinkFailure

    private var offersSubscribe: Bool {
        linking.offersSubscribe(hasAccountCenter: env.relayAccount != nil)
    }

    var body: some View {
        LinkOutcomeLayout(systemImage: "exclamationmark.triangle", title: failure.title, detail: failure.hint(offersSubscribe: offersSubscribe)) {
            if offersSubscribe {
                Button {
                    linking.subscription.sheetShown = true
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
        // The model owns the sheet: it closes it when the kept code opens again (`subscriptionMoved`).
        .sheet(isPresented: Binding(get: { linking.subscription.sheetShown }, set: { linking.subscription.sheetShown = $0 })) {
            RelaySubscriptionSheet { linking.subscription.sheetShown = false }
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
/// actions at the bottom. Text that does not fit (the largest Dynamic Type
/// sizes on a small iPhone) scrolls instead of being cut.
private struct LinkOutcomeLayout<Actions: View>: View {
    let systemImage: String
    var tone: PhoneTone = .secondary
    let title: String
    var detail: String?
    @ViewBuilder let actions: Actions

    var body: some View {
        ViewThatFits(in: .vertical) {
            content(spaced: true)
            ScrollView {
                content(spaced: false)
            }
        }
    }

    private func content(spaced: Bool) -> some View {
        VStack(spacing: Spacing.page) {
            if spaced { Spacer() }
            Image(systemName: systemImage)
                .font(.system(size: PhoneMetrics.outcomeSymbol))
                .foregroundStyle(tone.color)
            VStack(spacing: Spacing.regular) {
                Text(title)
                    .font(TypeScale.screenTitle)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
                if let detail {
                    Text(detail)
                        .multilineTextAlignment(.center)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            if spaced { Spacer() }
            VStack(spacing: Spacing.medium) {
                actions
            }
        }
        .padding(.horizontal, Spacing.page)
        .padding(.vertical, Spacing.large)
    }
}
