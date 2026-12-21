import Foundation
import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The recovery phrase Home card through AppState (spec §8.1 "Home card",
/// O7 (b)): onboarding records the key it minted, the card's buttons, and
/// the route to Settings → System → Database with Prepare. A fake sidecar
/// and recovery file read; the memory lives in the isolated suite.
@MainActor
final class AppStateRecoveryCardTests: XCTestCase {
    private static let keyA = "0123456789abcdef0123456789abcdef"
    private static let keyB = "fedcba9876543210fedcba9876543210"

    private var sidecar: DatabaseKeySidecar?
    private var file = RecoveryFileState.absent
    /// The card's memory: its own suite, so a second AppState (a relaunch)
    /// finds what the first one wrote.
    private var suiteName = ""
    private var cardDefaults = UserDefaults.standard

    override func setUp() async throws {
        suiteName = "AppStateRecoveryCardTests-\(UUID().uuidString)"
        cardDefaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
    }

    override func tearDown() async throws {
        cardDefaults.removePersistentDomain(forName: suiteName)
    }

    private static func sidecar(_ keyID: String, _ kind: DatabaseKeySidecar.Kind = .mac) -> DatabaseKeySidecar {
        DatabaseKeySidecar(format: 1, keyID: keyID, kind: kind, createdAt: "2026-12-14T10:00:00Z", restoredAt: nil)
    }

    private func makeAppState() -> AppState {
        let appState = AppState.isolated()
        appState.databaseKeyRecovery.readSidecar = { [weak self] in self?.sidecar }
        appState.databaseKeyRecovery.readFile = { [weak self] in self?.file ?? .absent }
        appState.databaseKeyRecovery.cardStore = RecoveryPhraseCardStore(defaults: cardDefaults)
        return appState
    }

    /// Onboarding ends as `leaveOnboardingStep` ends it.
    private func finishOnboarding(_ appState: AppState) async {
        appState.completeOnboarding()
        await appState.stopSidebarCounts()?.value
    }

    func testOnboardingFinishRecordsEligibleMacKey() async {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA, .dev)
        await finishOnboarding(appState)
        XCTAssertNil(appState.recoveryCardStore.memory.eligibleKeyID, "dev never qualifies")
        XCTAssertNil(appState.databaseKeyRecovery.homeCard)

        sidecar = Self.sidecar(Self.keyA)
        await finishOnboarding(appState)
        XCTAssertEqual(appState.recoveryCardStore.memory,
                       RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: false))
        XCTAssertNotNil(appState.databaseKeyRecovery.homeCard, "shown on a new install")

        // A re-run of onboarding on the same key keeps a dismissed card dismissed.
        appState.dismissRecoveryPhraseCard()
        await finishOnboarding(appState)
        XCTAssertEqual(appState.recoveryCardStore.memory,
                       RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true))
        XCTAssertNil(appState.databaseKeyRecovery.homeCard)
    }

    func testStartFreshThenOnboardingShowsCardForNewKey() async throws {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA)
        await finishOnboarding(appState)
        appState.dismissRecoveryPhraseCard()
        XCTAssertNil(appState.databaseKeyRecovery.homeCard)

        // Start fresh, then the onboarding that follows mints key B.
        appState.databaseKeyFailure = .keyMissing
        let cli = FakeCLIRunner(stdout: Data(#"{"ok":true,"set_aside":["watchtower.db"]}"#.utf8))
        appState.startFreshRunner = { cli }
        await appState.startFreshFromKeyScreen()
        XCTAssertTrue(appState.needsOnboarding)
        appState.refreshRecoveryPhraseCard()
        XCTAssertNil(appState.databaseKeyRecovery.homeCard, "not during onboarding")

        sidecar = Self.sidecar(Self.keyB)
        file = .absent
        await finishOnboarding(appState)
        XCTAssertNotNil(appState.databaseKeyRecovery.homeCard, "a new key shows the card once more")
        XCTAssertEqual(appState.recoveryCardStore.memory,
                       RecoveryPhraseCardMemory(eligibleKeyID: Self.keyB, dismissed: false))
    }

    /// Stage 3 encrypted the install outside onboarding (spec §8.1 Stage 3
    /// note): a re-run of onboarding from Settings finishes on the key it
    /// started with, so the key never becomes eligible and no card shows.
    func testOnboardingRerunOnStage3InstallShowsNoCard() async {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA)
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)
        XCTAssertEqual(appState.onboardingStartKeyID, Self.keyA)

        await finishOnboarding(appState)

        XCTAssertEqual(appState.recoveryCardStore.memory, RecoveryPhraseCardMemory())
        XCTAssertNil(appState.databaseKeyRecovery.homeCard)
        XCTAssertNil(appState.onboardingStartKeyID, "the finish consumes it")
    }

    /// Cancel on a re-run drops the key it started on: a later finish is
    /// not judged against it.
    func testCancelOnboardingRerunClearsStartKey() {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA)
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)
        XCTAssertEqual(appState.onboardingStartKeyID, Self.keyA)

        appState.cancelOnboardingRerun()

        XCTAssertNil(appState.onboardingStartKeyID)
    }

    /// A re-run that finishes on another key than it started on (the key
    /// was replaced during it) records that key: the card shows.
    func testOnboardingRerunFinishingOnANewKeyRecordsIt() async {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA)
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)

        sidecar = Self.sidecar(Self.keyB)
        await finishOnboarding(appState)

        XCTAssertEqual(appState.recoveryCardStore.memory,
                       RecoveryPhraseCardMemory(eligibleKeyID: Self.keyB, dismissed: false))
        XCTAssertNotNil(appState.databaseKeyRecovery.homeCard)
        XCTAssertNil(appState.onboardingStartKeyID)
    }

    func testCreateRoutesToSystemDatabaseWithPrepare() async {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA)
        await finishOnboarding(appState)
        var opens = 0
        appState.openSettingsWindow = { opens += 1 }
        appState.settingsTab = .general

        appState.createRecoveryPhraseFromHome()

        XCTAssertEqual(appState.settingsTab, .system)
        XCTAssertTrue(appState.databaseSettingsPrepareRequested)
        XCTAssertEqual(opens, 1)
        XCTAssertTrue(appState.recoveryCardStore.memory.dismissed)
        XCTAssertNil(appState.databaseKeyRecovery.homeCard, "the card shows once")
    }

    /// Home's defaults hold the memory when no store is passed, and a
    /// finish that records nothing writes nothing.
    func testMemoryLivesInHomeDefaultsAndIsWrittenOnlyOnChange() async throws {
        let appState = AppState.isolated()
        let home = try XCTUnwrap(appState.homeDefaultsOverride)
        appState.databaseKeyRecovery.readSidecar = { [weak self] in self?.sidecar }
        sidecar = nil
        await finishOnboarding(appState)
        XCTAssertNil(home.object(forKey: RecoveryPhraseCardStore.dismissedKey), "plaintext: nothing written")
        XCTAssertNil(home.object(forKey: RecoveryPhraseCardStore.eligibleKeyIDKey))

        sidecar = Self.sidecar(Self.keyA)
        await finishOnboarding(appState)
        XCTAssertEqual(home.string(forKey: RecoveryPhraseCardStore.eligibleKeyIDKey), Self.keyA)
    }

    func testNotNowDismissesForThisKey() async {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA)
        await finishOnboarding(appState)
        appState.dismissRecoveryPhraseCard()
        XCTAssertNil(appState.databaseKeyRecovery.homeCard)

        // A relaunch: a new AppState over the same memory, Home appearing.
        let relaunched = makeAppState()
        relaunched.refreshRecoveryPhraseCard()
        XCTAssertNil(relaunched.databaseKeyRecovery.homeCard, "a relaunch")

        // A re-run of onboarding on the same key.
        await finishOnboarding(relaunched)
        XCTAssertNil(relaunched.databaseKeyRecovery.homeCard, "a re-run on the same key")

        // A recovery file made, then forgotten: still hidden.
        file = .ready(createdAt: "2026-12-15T10:00:00Z")
        relaunched.refreshRecoveryPhraseCard()
        XCTAssertNil(relaunched.databaseKeyRecovery.homeCard)
        file = .absent
        relaunched.refreshRecoveryPhraseCard()
        XCTAssertNil(relaunched.databaseKeyRecovery.homeCard, "a forgotten file does not bring it back")
    }

    /// The card waits for onboarding, and a recovery file hides it.
    func testCardFollowsTheFile() async {
        let appState = makeAppState()
        sidecar = Self.sidecar(Self.keyA)
        await finishOnboarding(appState)
        XCTAssertNotNil(appState.databaseKeyRecovery.homeCard)
        file = .ready(createdAt: "2026-12-15T10:00:00Z")
        appState.refreshRecoveryPhraseCard()
        XCTAssertNil(appState.databaseKeyRecovery.homeCard, "making a phrase hides it")
    }

    /// The real sidecar read, on a temp workspace: a written `dbkey.json`, none,
    /// and garbage.
    func testReadSidecarFromAWorkspaceFolder() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("recovery-card-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let dbPath = dir.appendingPathComponent("watchtower.db").path
        let sidecarURL = dir.appendingPathComponent(DatabaseKeySidecar.fileName)

        XCTAssertNil(AppState.readSidecar(databasePath: dbPath), "no dbkey.json")

        let json = #"{"format":1,"key_id":"\#(Self.keyA)","kind":"mac","created_at":"2026-12-14T10:00:00Z"}"#
        try Data(json.utf8).write(to: sidecarURL)
        let read = try XCTUnwrap(AppState.readSidecar(databasePath: dbPath))
        XCTAssertEqual(read.keyID, Self.keyA)
        XCTAssertEqual(read.kind, .mac)
        XCTAssertNil(read.restoredAt)

        try Data("not json".utf8).write(to: sidecarURL)
        XCTAssertNil(AppState.readSidecar(databasePath: dbPath), "garbage")
    }
}
