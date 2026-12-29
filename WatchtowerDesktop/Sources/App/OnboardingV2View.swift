import SwiftUI
import WatchtowerCore

/// Onboarding v2: Goals → Connect → Background AI, driven by
/// `AppState.onboarding` (`OnboardingStateMachineV2`); leaving the last step
/// the route runs finishes onboarding.
struct OnboardingV2View: View {
    /// Re-runs the app bootstrap once onboarding completes (`NavigationRoot`
    /// passes `AppState.reinitializeAfterOnboarding()`).
    let onRetry: () -> Void

    @Environment(AppState.self) private var appState
    /// Tests pass their own, for a screen of their own.
    @State var width = OnboardingBrowserWidth()
    /// Back from the consent step: Connect, unless this route skips it.
    private var consentBackStep: OnboardingV2Step {
        appState.onboardingRoute.skips(.connect) ? .purpose : .connect
    }

    var body: some View {
        let isConnect = appState.onboarding.currentStep == .connect
        HStack(spacing: 0) {
            ConnectBrowserSlot(isOffered: isConnect) { steps }
            // The connect assistant (agent connect #2133 §7) beside the
            // Connect step. Leaving the step only hides it: its run goes on
            // and shows again on the way back; only Close ends it.
            if isConnect, let session = appState.connectAssistantPanelSession {
                Rectangle().fill(Stroke.hairlineColor).frame(width: Stroke.hairline)
                ConnectAssistantHost(session: session)
            }
        }
        .onboardingWidth(width, browserShown: isConnect && appState.connectBrowserPanel?.isOpen == true)
    }

    private var steps: some View {
        VStack(spacing: 20) {
            BannerImage(maxWidth: 200)
            OnboardingStepIndicator(
                steps: appState.onboardingRoute.indicatorSteps,
                current: appState.onboarding.currentStep
            )

            switch appState.onboarding.currentStep {
            case .purpose:
                // The saved goals plus whether the consent step is due.
                OnboardingGoalsStepView { _ in await leave(.purpose, route: appState.onboardingRoute) }
            case .connect:
                OnboardingConnectStepView(
                    onBack: { back(to: .purpose) },
                    onContinue: { await leave(.connect, route: appState.onboardingRoute) }
                )
            case .aiConsent:
                ScrollView {
                    BackgroundAIConsentStep {
                        back(to: consentBackStep)
                    } onAnswered: {
                        await appState.answerBackgroundAIConsentStep(onRetry: onRetry)
                    }
                }
                .scrollBounceBehavior(.basedOnSize)
            case .complete:
                EmptyView()
            }

            if let error = appState.onboardingStepError {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(.red)
                    .multilineTextAlignment(.center)
            }
        }
        .padding(.horizontal, 48)
        .padding(.vertical, 28)
        .frame(maxWidth: 820)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .overlay(alignment: .topTrailing) {
            // A re-run from Settings can always go back, whatever the step
            // (a broken CLI would otherwise hold it on Goals).
            if appState.isOnboardingRerun {
                Button("Cancel") { appState.cancelOnboardingRerun() }
                    .keyboardShortcut(.cancelAction)
                    .disabled(appState.isFinishingOnboarding || appState.onboardingGoals.isContinuing)
                    .padding(16)
            }
        }
        .background(Color(nsColor: .windowBackgroundColor))
    }

    private func back(to step: OnboardingV2Step) {
        appState.clearOnboardingStepError()
        appState.onboarding.goTo(step)
    }

    private func leave(_ step: OnboardingV2Step, route: OnboardingRoute) async {
        await appState.leaveOnboardingStep(step, route: route, onRetry: onRetry)
    }
}

extension View {
    /// The forward button of an onboarding step: large and filled with the
    /// system accent; `.disabled` dims it.
    func onboardingPrimaryButton() -> some View {
        buttonStyle(.borderedProminent)
            .controlSize(.large)
    }
}

/// Goals · Connect, the steps the route skips left out; every
/// step up to the current one is lit.
struct OnboardingStepIndicator: View {
    let steps: [OnboardingV2Step]
    let current: OnboardingV2Step

    var body: some View {
        let currentIndex = steps.firstIndex(of: current) ?? steps.count
        HStack(spacing: 10) {
            ForEach(Array(steps.enumerated()), id: \.element) { index, step in
                HStack(spacing: 5) {
                    Circle()
                        .fill(index <= currentIndex ? Color.accentColor : Color.secondary.opacity(0.3))
                        .frame(width: 8, height: 8)
                    Text(step.indicatorTitle ?? "")
                        .foregroundStyle(index == currentIndex ? .primary : .secondary)
                }
                if index < steps.count - 1 {
                    Rectangle()
                        .fill(Color.secondary.opacity(0.3))
                        .frame(width: 30, height: 1)
                }
            }
        }
        .font(.caption)
    }
}
