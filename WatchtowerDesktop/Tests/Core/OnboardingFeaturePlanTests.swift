import Foundation
import XCTest
@testable import WatchtowerCore

/// Onboarding goals → feature set, and the Customize screen's
/// manual-override/reset rule over it.
final class OnboardingFeaturePlanTests: XCTestCase {
    private typealias Plan = OnboardingFeaturePlan

    private let workCommunication: Set<String> = [
        "slack-digests", "tracks", "people-cards",
        "briefing", "day-plan", "ideas", "reaction-commands", "memory"
    ]
    private let alwaysOn: Set<String> = ["knowledge-search", "secretary-inbox"]

    // MARK: - Mapping

    func testWorkCommunication() {
        XCTAssertEqual(Plan.enabledFeatureIDs(for: [.workCommunication]),
                       workCommunication.union(alwaysOn))
    }

    func testWorkCommunicationAlwaysCarriesSlackDigests() {
        // Tracks and People Cards mine the digests and starve without them.
        XCTAssertTrue(Plan.featureIDs(for: .workCommunication).contains("slack-digests"))
    }

    func testTasksAndJira() {
        XCTAssertEqual(Plan.enabledFeatureIDs(for: [.tasksAndJira]),
                       alwaysOn.union(["stream-digests", "next-step"]))
    }

    func testMeetings() {
        XCTAssertEqual(Plan.enabledFeatureIDs(for: [.meetings]), alwaysOn.union(["briefing"]))
    }

    func testOnlyDevelopmentEnablesOnlyTheAlwaysOnSet() {
        XCTAssertEqual(Plan.enabledFeatureIDs(for: [.development]), alwaysOn)
    }

    /// Attention detection is on for every goal combination and is no goal's
    /// feature, so no Customize switch can turn it off (#283).
    func testAttentionDetectionIsAlwaysOn() {
        XCTAssertTrue(Plan.alwaysOnFeatureIDs.contains("secretary-inbox"))
        for goal in OnboardingGoal.allCases {
            XCTAssertFalse(Plan.featureIDs(for: goal).contains("secretary-inbox"), "\(goal)")
        }
        XCTAssertTrue(Plan.enabledFeatureIDs(for: []).contains("secretary-inbox"))
        XCTAssertFalse(Plan.customizableFeatureIDs.contains("secretary-inbox"))
        var selection = OnboardingFeatureSelection(goals: [.workCommunication])
        selection.setFeature("secretary-inbox", enabled: false)
        XCTAssertTrue(selection.isEnabled("secretary-inbox"))
        XCTAssertFalse(selection.isCustomized)
    }

    /// A re-run where the owner turned Attention detection off in Settings
    /// keeps it off ("Off (as in Settings)"): onboarding never flips it back
    /// behind their back.
    func testRerunKeepsAttentionDetectionTurnedOffInSettings() {
        let enabled = Plan.enabledFeatureIDs(for: [.workCommunication]).subtracting(["secretary-inbox"])
        var selection = OnboardingFeatureSelection.current(enabledIDs: enabled, savedGoals: [.workCommunication])
        XCTAssertFalse(selection.isCustomized, "an always-on feature kept off is no manual pick")
        XCTAssertEqual(selection.goals, [.workCommunication])
        XCTAssertFalse(selection.isEnabled("secretary-inbox"))
        XCTAssertEqual(selection.enabledFeatureIDs, enabled)

        selection.goals.insert(.tasksAndJira)
        XCTAssertTrue(selection.isEnabled("next-step"), "the goals still decide")
        XCTAssertFalse(selection.isEnabled("secretary-inbox"))
        selection.resetToGoals()
        XCTAssertFalse(selection.isEnabled("secretary-inbox"), "Reset keeps it off")
    }

    /// Both always-on features off in Settings, on a hand-toggled set: the
    /// re-run is customized for the hand toggle, and both stay off through
    /// Reset.
    func testRerunKeepsEveryAlwaysOnFeatureOffThroughReset() {
        let enabled = Plan.enabledFeatureIDs(for: [.tasksAndJira]).subtracting(alwaysOn).subtracting(["next-step"])
        var selection = OnboardingFeatureSelection.current(enabledIDs: enabled, savedGoals: [.tasksAndJira])
        XCTAssertTrue(selection.isCustomized)
        XCTAssertEqual(selection.enabledFeatureIDs, enabled)
        selection.resetToGoals()
        XCTAssertEqual(selection.enabledFeatureIDs, Plan.enabledFeatureIDs(for: [.tasksAndJira]).subtracting(alwaysOn))
    }

    func testNoGoalsIsTheSameAsOnlyDevelopment() {
        XCTAssertEqual(Plan.enabledFeatureIDs(for: []), Plan.enabledFeatureIDs(for: [.development]))
    }

    func testGoalsUnion() {
        XCTAssertEqual(Plan.enabledFeatureIDs(for: [.workCommunication, .tasksAndJira, .meetings]),
                       workCommunication.union(alwaysOn).union(["stream-digests", "next-step"]))
    }

    /// Memory is Work communication's: its core pipeline learns from Slack
    /// messages, and onboarding must not leave it off by default (#375).
    func testMemoryRidesWorkCommunication() {
        XCTAssertTrue(Plan.featureIDs(for: .workCommunication).contains("memory"))
        for goal in OnboardingGoal.allCases where goal != .workCommunication {
            XCTAssertFalse(Plan.featureIDs(for: goal).contains("memory"), "\(goal)")
        }
        XCTAssertFalse(Plan.alwaysOnFeatureIDs.contains("memory"))
    }

    /// A re-run where the owner turned Memory off in Settings keeps it off:
    /// no goal combination reproduces that set, so it is a manual pick, and
    /// Continue writes nothing the owner did not change.
    func testRerunKeepsMemoryTurnedOffInSettings() {
        let enabled = Plan.enabledFeatureIDs(for: [.workCommunication]).subtracting(["memory"])
        let selection = OnboardingFeatureSelection.current(enabledIDs: enabled, savedGoals: [.workCommunication])
        XCTAssertEqual(selection.goals, [.workCommunication])
        XCTAssertTrue(selection.isCustomized)
        XCTAssertFalse(selection.isEnabled("memory"))
        XCTAssertEqual(selection.enabledFeatureIDs, enabled)
    }

    /// Memory ships off but is no trial: the Customize screen shows it
    /// without the "Experimental" tag; other default-off features keep it
    /// (#378).
    func testMemoryIsNeverTaggedExperimental() {
        let features = [
            (id: "memory", state: "disabled"), (id: "next-step", state: "disabled"),
            (id: "ideas", state: "disabled"), (id: "slack-digests", state: "enabled")
        ]
        XCTAssertEqual(Plan.experimentalFeatureIDs(features), ["next-step", "ideas"])
        XCTAssertEqual(Plan.experimentalFeatureIDs([(id: "memory", state: "disabled")]), [])
        XCTAssertEqual(Plan.experimentalFeatureIDs([]), [])
        XCTAssertTrue(Plan.establishedDefaultOffFeatureIDs.isSubset(of: Plan.customizableFeatureIDs),
                      "an exempted id the Customize screen never shows")
    }

    func testManagedSetExcludesCoreAndConfluence() {
        // Core entries have no switch (the CLI rejects enable/disable on
        // them); Confluence in search is a Settings affordance, left as is.
        for id in ["targets", "chat", "knowledge-connectors"] {
            XCTAssertFalse(Plan.managedFeatureIDs.contains(id), id)
        }
    }

    func testCustomizableSetIsManagedMinusAlwaysOn() {
        XCTAssertEqual(Plan.customizableFeatureIDs, Plan.managedFeatureIDs.subtracting(alwaysOn))
        XCTAssertTrue(Plan.customizableFeatureIDs.contains("memory"))
    }

    // MARK: - Registry drift

    /// (id, core) for every entry of the Go registry, read straight from
    /// `internal/features/registry.go` (the `ArtifactContractFixtureTests`
    /// precedent): each `ID:` field opens an entry, and `Core: true` before
    /// the next one marks it core. Sub-toggles carry `Key:`, not `ID:`.
    private static func registryEntries() throws -> [(id: String, core: Bool)] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/features/registry.go")
        let source = try String(contentsOf: url, encoding: .utf8) as NSString
        let idPattern = try NSRegularExpression(pattern: #"\bID:\s+"([^"]+)""#)
        let matches = idPattern.matches(in: source as String, range: NSRange(location: 0, length: source.length))
        return matches.enumerated().map { index, match in
            let end = index + 1 < matches.count ? matches[index + 1].range.location : source.length
            let entry = source.substring(with: NSRange(location: match.range.location, length: end - match.range.location))
            return (source.substring(with: match.range(at: 1)), entry.range(of: #"Core:\s+true"#, options: .regularExpression) != nil)
        }
    }

    func testEveryToggleableRegistryFeatureIsClassified() throws {
        let entries = try Self.registryEntries()
        XCTAssertGreaterThan(entries.count, 10, "registry parse found too few entries")
        let toggleable = Set(entries.filter { !$0.core }.map(\.id))
        let classified = Plan.managedFeatureIDs.union(Plan.unmanagedFeatureIDs)
        XCTAssertEqual(toggleable.subtracting(classified), [],
                       "a registry feature onboarding neither manages nor lists in unmanagedFeatureIDs")
        XCTAssertEqual(classified.subtracting(toggleable), [],
                       "a plan id that is not a toggleable registry feature (renamed, removed, or core)")
        XCTAssertTrue(Plan.managedFeatureIDs.isDisjoint(with: Plan.unmanagedFeatureIDs))
    }

    // MARK: - Selection: goals decide until a manual flip

    func testFreshSelectionFollowsGoals() {
        var selection = OnboardingFeatureSelection(goals: [.meetings])
        XCTAssertFalse(selection.isCustomized)
        selection.goals.insert(.tasksAndJira)
        XCTAssertEqual(selection.enabledFeatureIDs, Plan.enabledFeatureIDs(for: [.meetings, .tasksAndJira]))
    }

    func testManualOverrideWinsOverLaterGoalChanges() {
        var selection = OnboardingFeatureSelection(goals: [.workCommunication])
        selection.setFeature("tracks", enabled: false)
        selection.setFeature("memory", enabled: false)
        let picked = workCommunication.subtracting(["tracks", "memory"]).union(alwaysOn)
        XCTAssertTrue(selection.isCustomized)
        XCTAssertEqual(selection.enabledFeatureIDs, picked)

        selection.goals = [.tasksAndJira]
        XCTAssertEqual(selection.enabledFeatureIDs, picked, "goals no longer move features once customized")
        selection.goals = []
        XCTAssertEqual(selection.enabledFeatureIDs, picked)
    }

    func testFlipBackToTheMappedValueStaysCustomized() {
        var selection = OnboardingFeatureSelection(goals: [.meetings])
        selection.setFeature("briefing", enabled: false)
        selection.setFeature("briefing", enabled: true)
        XCTAssertTrue(selection.isCustomized)
        selection.goals.insert(.tasksAndJira)
        XCTAssertFalse(selection.isEnabled("next-step"))
    }

    func testResetReturnsToTheMapping() {
        var selection = OnboardingFeatureSelection(goals: [.workCommunication])
        selection.setFeature("ideas", enabled: false)
        selection.goals = [.tasksAndJira]
        selection.resetToGoals()
        XCTAssertFalse(selection.isCustomized)
        XCTAssertEqual(selection.enabledFeatureIDs, Plan.enabledFeatureIDs(for: [.tasksAndJira]))
        selection.goals.insert(.meetings)
        XCTAssertTrue(selection.isEnabled("briefing"), "goals decide again after a reset")
    }

    func testResetOnAnUncustomizedSelectionIsANoOp() {
        var selection = OnboardingFeatureSelection(goals: [.meetings])
        selection.resetToGoals()
        XCTAssertEqual(selection, OnboardingFeatureSelection(goals: [.meetings]))
    }

    /// #575: Tracks or People Cards on with Slack Digests off is flagged
    /// (the Customize row offers Turn on Slack Digests); nothing else is.
    func testTracksAndPeopleWithoutDigestsWaitOnSlackDigests() {
        var selection = OnboardingFeatureSelection(goals: [.development])
        selection.setFeature("tracks", enabled: true)
        selection.setFeature("people-cards", enabled: true)
        selection.setFeature("ideas", enabled: true)
        XCTAssertTrue(selection.waitsOnSlackDigests("tracks"))
        XCTAssertTrue(selection.waitsOnSlackDigests("people-cards"))
        XCTAssertFalse(selection.waitsOnSlackDigests("ideas"))
        XCTAssertFalse(selection.waitsOnSlackDigests("memory"), "off features wait on nothing")

        selection.setFeature("slack-digests", enabled: true)
        XCTAssertFalse(selection.waitsOnSlackDigests("tracks"))
        XCTAssertFalse(selection.waitsOnSlackDigests("people-cards"))
        XCTAssertFalse(OnboardingFeatureSelection(goals: [.workCommunication]).waitsOnSlackDigests("tracks"))
    }

    // MARK: - The kept form (quiet start C41)

    func testKeptSelectionRoundTrips() throws {
        var customized = OnboardingFeatureSelection(goals: [.workCommunication, .development])
        customized.setFeature("ideas", enabled: false)
        for selection in [OnboardingFeatureSelection(), OnboardingFeatureSelection(goals: [.meetings]), customized] {
            XCTAssertEqual(OnboardingFeatureSelection(kept: selection.kept), selection)
        }
    }

    /// A goal or a feature this version does not know is left out; what is
    /// always on is on whatever the kept value says.
    func testKeptSelectionLeavesOutWhatIsUnknown() throws {
        let selection = try XCTUnwrap(OnboardingFeatureSelection(
            kept: ["goals": ["meetings", "teleportation"], "enabled": ["ideas", "gone-feature", "knowledge-connectors"]]))
        XCTAssertEqual(selection.goals, [.meetings])
        XCTAssertEqual(selection.enabledFeatureIDs, alwaysOn.union(["ideas"]))
    }

    func testUnmanagedOrAlwaysOnIDsAreIgnored() {
        var selection = OnboardingFeatureSelection(goals: [.development])
        selection.setFeature("knowledge-connectors", enabled: true)
        selection.setFeature("knowledge-search", enabled: false)
        selection.setFeature("targets", enabled: false)
        XCTAssertFalse(selection.isCustomized)
        XCTAssertEqual(selection.enabledFeatureIDs, alwaysOn)
    }
}
