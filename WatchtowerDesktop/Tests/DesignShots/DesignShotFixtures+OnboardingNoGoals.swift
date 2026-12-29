import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore

/// Onboarding with nothing chosen (quiet start, screen 15 of
/// `docs/design/mockups/quiet-start`): the goals of a first run, Connect with
/// no goal, and Connect where the organization forbids every source. The
/// goals come from a fresh `OnboardingGoalsModel`, the cards and the line of
/// Connect from `OnboardingConnectPlan`, as in the app.
@MainActor
enum OnboardingNoGoalsShotFixtures {
    static var shots: [DesignShot] {
        [
            DesignShot(name: "onboarding-no-goals", size: NSSize(width: 860, height: 0)) { AnyView(GoalsScene()) },
            DesignShot(name: "onboarding-no-goals-connect", size: NSSize(width: 860, height: 0)) {
                AnyView(OnboardingConnectScene(goals: []))
            },
            DesignShot(name: "onboarding-no-goals-connect-forbidden", size: NSSize(width: 860, height: 0)) {
                AnyView(OnboardingConnectScene(goals: [], policy: everySourceForbidden))
            }
        ]
    }

    private static var everySourceForbidden: ManagedPolicy {
        var policy = ManagedPolicy()
        policy.managed = true
        policy.allowedSources = []
        return policy
    }

    private struct GoalsScene: View {
        private let model = OnboardingGoalsModel(
            defaults: AppState.isolatedDefaults,
            systemLanguage: "English",
            checkAgents: { OnboardingAgentCheckResult(statuses: [:]) },
            configuredProvider: { nil },
            actions: OnboardingGoalsActions(initWorkspace: {}, setLanguage: { _ in }, applyFeatures: { _ in (nil, false) })
        )

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.large) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                    Text("What do you want Watchtower for?").font(.headline)
                    Text("Pick any").font(.subheadline).foregroundStyle(.secondary)
                }
                OnboardingGoalCards(
                    goals: model.selection.goals, developmentPitch: model.agentChoice.developmentPitch
                ) { _ in }
                OnboardingGoalsFooter(hint: nil, error: nil, canContinue: true, isContinuing: false) {}
                    .padding(.top, Spacing.regular)
            }
            .padding(Spacing.page)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .background(Surface.window)
        }
    }
}
