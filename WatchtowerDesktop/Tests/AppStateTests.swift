import XCTest
import Observation
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

// MARK: - AppState Tests
//
// AppState.initialize() resolves a real DB path (Constants.configPath /
// Constants.databasePath) and shells out to the real `watchtower` CLI binary
// (runCLIMigrations) — neither is injectable, so it can't be exercised
// hermetically from XCTest. Instead these tests call `wireMeetingRecorderLoaders`
// directly (it is non-`private` specifically so @testable import can reach it),
// handing it a test-only DatabasePool, mirroring what `initialize()` does after
// the real DB opens.

@MainActor
final class AppStateTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() {
        super.setUp()
        do {
            (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
        } catch {
            XCTFail("setUp failed: \(error)")
        }
    }

    override func tearDown() async throws {
        // An onboarding finish builds the sidebar counts (board #526).
        await AppState.stopIsolatedSidebarCounts()
        TestDatabase.cleanup(path: dbPath)
    }

    // MARK: - wireMeetingRecorderLoaders

    /// The registry loader is the single wire the whole voice-naming feature
    /// hangs off — Center tests self-wire it, so only this test notices the
    /// production assignment disappearing. It must deliver usable samples
    /// only, the owner's people from google_accounts (any status, empty
    /// emails dropped), and the event's invited set including the organizer.
    func testRegistryLoaderBuildsSnapshotFromDB() async throws {
        let appState = AppState.isolated()
        appState.wireMeetingRecorderLoaders(dbPool: dbManager.dbPool)
        let ids = try await dbManager.dbPool.write { db -> (owner: Int64, alice: Int64, boss: Int64, stranger: Int64) in
            _ = try TestDatabase.insertGoogleAccount(db, email: "Owner@Example.com", status: "revoked")
            _ = try TestDatabase.insertGoogleAccount(db, email: "", status: "ok") // pre-consent row
            try TestDatabase.insertCalendarEvent(
                db, id: "evt-org",
                organizerEmail: "boss@example.com",
                attendees: #"[{"email":"alice@example.com","display_name":"Alice","response_status":"accepted","slack_user_id":""}]"#)
            // No human guests: an empty list, and a room-resource-only list.
            // The organizer joins only a non-empty human list.
            try TestDatabase.insertCalendarEvent(db, id: "evt-empty", organizerEmail: "boss@example.com", attendees: "[]")
            try TestDatabase.insertCalendarEvent(
                db, id: "evt-room", organizerEmail: "boss@example.com",
                attendees: #"[{"email":"room-6@resource.calendar.google.com","display_name":"Room 6","# // leak-check:allow
                    + #""response_status":"accepted","slack_user_id":""}]"#)
            let owner = try XCTUnwrap(VoicePrintQueries.findOrCreate(db, personKey: "owner@example.com", displayName: "Owner").id)
            let alice = try XCTUnwrap(VoicePrintQueries.findOrCreate(db, personKey: "alice@example.com", displayName: "Alice").id)
            let boss = try XCTUnwrap(VoicePrintQueries.findOrCreate(db, personKey: "boss@example.com", displayName: "Boss").id)
            let stranger = try XCTUnwrap(VoicePrintQueries.findOrCreate(db, personKey: "stranger@example.com", displayName: "Stranger").id)
            for (person, status) in [(alice, VoiceSampleStatus.active), (alice, .retired)] {
                var sample = VoiceSample(personID: person, embedding: VoicePrintEmbedding.encode([1, 0]),
                                         modelVersion: VoiceRegistryPolicy.embeddingModelVersion,
                                         origin: .owner, anchor: true, status: status)
                try VoiceSampleQueries.insert(db, &sample)
            }
            return (owner, alice, boss, stranger)
        }
        let loader = try XCTUnwrap(appState.meetingRecorderCenter.registryLoader)

        let loadedOrg = await loader("evt-org")
        let snapshot = try XCTUnwrap(loadedOrg)
        XCTAssertEqual(snapshot.samples.map(\.status), [.active], "retired samples never reach the matcher")
        XCTAssertEqual(Set(snapshot.people.keys), [ids.owner, ids.alice, ids.boss, ids.stranger])
        XCTAssertEqual(snapshot.ownerPersonIDs, [ids.owner])
        XCTAssertEqual(snapshot.invited, [ids.alice, ids.boss], "the organizer must be invited too")

        let loadedAdHoc = await loader(nil)
        let adHoc = try XCTUnwrap(loadedAdHoc)
        XCTAssertNil(adHoc.invited, "an ad-hoc recording has no invited set")
        let loadedMissing = await loader("evt-none")
        let missing = try XCTUnwrap(loadedMissing, "a swept event row is not a read failure")
        XCTAssertNil(missing.invited, "a swept event row degrades to ad-hoc matching, never a throw")
        for eventID in ["evt-empty", "evt-room"] {
            let loaded = await loader(eventID)
            let noGuests = try XCTUnwrap(loaded)
            XCTAssertNil(noGuests.invited,
                         "\(eventID): zero attendee identities is ad-hoc (nil), never an empty invite list")
        }
    }

    /// The writer persists queue tasks and auto samples against the saved
    /// transcript and reports the queued count.
    func testRegistryWriterPersistsTasksAndSamples() async throws {
        let appState = AppState.isolated()
        appState.wireMeetingRecorderLoaders(dbPool: dbManager.dbPool)
        // The launch catch-up closes a task whose transcript has no such
        // cluster (this one's has none): let it finish before queueing.
        await appState.voiceRegistryCenter.launchCatchUp?.value
        let (transcriptID, personID) = try await dbManager.dbPool.write { db -> (Int64, Int64) in
            try TestDatabase.insertMeetingTranscript(db, title: "Sync")
            let tid = db.lastInsertedRowID
            let pid = try XCTUnwrap(VoicePrintQueries.findOrCreate(db, personKey: "alice@example.com", displayName: "Alice").id)
            return (tid, pid)
        }
        let writer = try XCTUnwrap(appState.meetingRecorderCenter.registryWriter)
        let sample = VoiceSample(personID: personID, embedding: VoicePrintEmbedding.encode([1, 0]),
                                 modelVersion: VoiceRegistryPolicy.embeddingModelVersion, origin: .auto,
                                 anchor: false, status: .active, clusterLabel: "Alice", channel: .remote)
        let queued = await writer(transcriptID, VoiceIdentificationOutcome(
            tasks: [(label: "Speaker 1", reason: .unknown, personID: nil, score: 0.3)], autoSamples: [sample]))

        XCTAssertEqual(queued, 1)
        try await dbManager.dbPool.read { db in
            XCTAssertEqual(try VoiceLabelQueueQueries.pending(db, transcriptID: transcriptID).map(\.clusterLabel), ["Speaker 1"])
            let stored = try XCTUnwrap(VoiceSample.fetchOne(db))
            XCTAssertEqual(stored.transcriptID, transcriptID, "the writer stamps the saved transcript id")
            XCTAssertEqual(stored.origin, .auto)
        }
    }

    /// A failed write (unknown transcript → FK violation; GRDB enables
    /// foreign keys by default) reports 0 queued,
    /// never throws into the save path.
    func testRegistryWriterFailureReportsZero() async throws {
        let appState = AppState.isolated()
        appState.wireMeetingRecorderLoaders(dbPool: dbManager.dbPool)
        let writer = try XCTUnwrap(appState.meetingRecorderCenter.registryWriter)
        let queued = await writer(9_999, VoiceIdentificationOutcome(
            tasks: [(label: "Speaker 1", reason: .unknown, personID: nil, score: nil)], autoSamples: []))
        XCTAssertEqual(queued, 0)
    }

    // MARK: - voice registry (savedTick wiring)

    /// `handleMeetingRecorderSaved` is the exact method AppState's
    /// `savedTick` Observation-tracking calls on every meeting-recorder
    /// save. Spec §4.1: retro's three triggers are an owner confirmation, an
    /// import person activated, and app launch — a save is none of those, so
    /// this must never relabel a cluster even when an active sample would
    /// confidently match it (that's `catchUp`'s job, at launch only).
    func testHandleMeetingRecorderSavedNeverRunsRetro() async throws {
        let appState = AppState.isolated()
        appState.voiceRegistryCenter.attach(dbPool: dbManager.dbPool)

        // `relabelCluster` (which retro relies on) requires a decodable
        // `segments_json` containing an utterance for the cluster's label —
        // the D1 invariant that keeps transcript text in sync with a label.
        let utterances = [TranscriptUtterance(idx: 0, startSec: 0, endSec: 1, speaker: "Speaker 1", text: "hi")]
        let t1 = try await dbManager.dbPool.write { db -> Int64 in
            try TestDatabase.insertMeetingTranscript(
                db, transcriptText: TranscriptSegments.render(utterances),
                segmentsJSON: try XCTUnwrap(TranscriptSegments.encode(utterances)),
                speakersJSON: #"[{"speaker":"Speaker 1","embedding":[1,0]}]"#)
            let t1 = db.lastInsertedRowID
            let alice = try XCTUnwrap(VoicePrintQueries.findOrCreate(db, personKey: "alice@example.com", displayName: "Alice").id)
            var sample = VoiceSample(personID: alice, embedding: VoicePrintEmbedding.encode([1, 0]),
                                     modelVersion: VoiceRegistryPolicy.embeddingModelVersion,
                                     origin: .owner, anchor: true, status: .active)
            try VoiceSampleQueries.insert(db, &sample)
            return t1
        }

        await appState.handleMeetingRecorderSaved()

        let speaker = try await dbManager.dbPool.read { db in
            try MeetingTranscriptQueries.fetch(db, id: t1)?.speakerEmbeddings?.first?.speaker
        }
        XCTAssertEqual(speaker, "Speaker 1", "a save tick must never run the full retro pass")

        // The launch pass (`catchUp`, never wired to `savedTick`) DOES run
        // retro — proving the two are genuinely different, not just an
        // untriggered no-op.
        await appState.voiceRegistryCenter.catchUp()
        let relabeled = try await dbManager.dbPool.read { db in
            try MeetingTranscriptQueries.fetch(db, id: t1)?.speakerEmbeddings?.first?.speaker
        }
        XCTAssertEqual(relabeled, "Alice")
    }

    // MARK: - owner (OWNER-02 empty state)

    /// Day Plan / Briefings gate Generate on `owner`: it starts unknown, and a
    /// refresh resolves it through `OwnerQueries.resolve` (Google-only here —
    /// a no-Slack install must come out known).
    func testOwner02RefreshOwnerResolvesFromDB() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        await appState.refreshOwner()
        XCTAssertEqual(appState.owner, .unknown)

        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "Me@Example.com")
        }
        await appState.refreshOwner()

        XCTAssertTrue(appState.owner.isKnown)
        XCTAssertEqual(appState.owner.id, "google:me@example.com")
        XCTAssertEqual(appState.owner.source, .google)
    }

    /// Connecting an account re-resolves the owner through the accounts VM's
    /// reload hook, with no screen having to ask.
    func testOwner02AccountReloadRefreshesOwner() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.slackAccountsViewModel)
        await vm.refreshAsync()
        XCTAssertEqual(appState.owner, .unknown)

        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertSlackAccount(db, teamID: "T1", currentUserID: "1:U1")
        }
        await vm.refreshAsync()

        XCTAssertEqual(appState.owner.id, "1:U1")
        XCTAssertEqual(appState.owner.source, .slack)
    }

    /// Connecting a source in Settings shows its tabs at once: the account
    /// VMs' reload hook re-reads the connected sources.
    func testCalendarAndJiraReloadsRefreshConnectedSources() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initCalendarAccounts(dbPool: dbManager.dbPool)
        appState.initJiraAccounts(dbPool: dbManager.dbPool)
        let calendar = try XCTUnwrap(appState.calendarAccountsViewModel)
        let jira = try XCTUnwrap(appState.jiraAccountsViewModel)

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertCalendarAccount(db) }
        await calendar.refreshAsync()
        XCTAssertEqual(appState.featureVisibility.connectedSources, ConnectedSources(calendar: true))

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db, cloudID: "c1") }
        await jira.refreshAsync()
        XCTAssertEqual(appState.featureVisibility.connectedSources, ConnectedSources(calendar: true, jira: true))
    }

    func testRemovedSlackAccountNoLongerCounts() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let slack = try XCTUnwrap(appState.slackAccountsViewModel)
        let id = try await dbManager.dbPool.write { db in try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await slack.refreshAsync()
        XCTAssertTrue(appState.featureVisibility.connectedSources.slack)

        try await dbManager.dbPool.write { db in
            try db.execute(sql: "UPDATE slack_accounts SET status = 'removed' WHERE id = ?", arguments: [id])
        }
        await slack.refreshAsync()
        XCTAssertFalse(appState.featureVisibility.connectedSources.slack)
    }

    /// An existing DB with no accounts; onboarding connects Slack (through
    /// the CLI, no VM reload); completion re-reads the sources, so Inbox
    /// shows right away.
    func testCompleteOnboardingRefreshesConnectedSources() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        let appState = AppState(onboardingDefaults: defaults, featureManager: Self.noFeatures())
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = dbManager
        await appState.refreshConnectedSources()
        XCTAssertFalse(SidebarDestination.catchUp.isVisible(
            disabledFeatures: [], connected: appState.featureVisibility.connectedSources,
            modules: .none
        ))

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        appState.completeOnboarding()
        await appState.connectedSourcesRefresh?.value

        XCTAssertTrue(SidebarDestination.catchUp.isVisible(
            disabledFeatures: [], connected: appState.featureVisibility.connectedSources,
            modules: .none
        ))
        await appState.stopSidebarCounts()?.value
    }

    func testAccountReloadRefreshesConnectedSources() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        appState.initEmailAccounts(dbPool: dbManager.dbPool)
        let slack = try XCTUnwrap(appState.slackAccountsViewModel)
        let mail = try XCTUnwrap(appState.emailAccountsViewModel)
        await slack.refreshAsync()
        XCTAssertEqual(appState.featureVisibility.connectedSources, .none)

        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertSlackAccount(db, teamID: "T1", currentUserID: "1:U1")
        }
        await slack.refreshAsync()
        XCTAssertEqual(appState.featureVisibility.connectedSources, ConnectedSources(slack: true))

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertEmailAccount(db) }
        await mail.refreshAsync()
        XCTAssertEqual(appState.featureVisibility.connectedSources, ConnectedSources(slack: true, mail: true))
    }

    /// The Google accounts VM's reload hook re-resolves the owner too.
    func testOwner02GoogleAccountReloadRefreshesOwner() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initGoogleAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.googleAccountsViewModel)
        await vm.refreshAsync()
        XCTAssertEqual(appState.owner, .unknown)

        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "me@x.com")
        }
        await vm.refreshAsync()

        XCTAssertEqual(appState.owner.id, "google:me@x.com")
        XCTAssertEqual(appState.owner.source, .google)
    }

    /// The Meetings tab signs in through the app's one flow, which tells the app
    /// when it ends.
    func testTheAppsGoogleFlowTellsOfItsEnd() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initGoogleAccounts(dbPool: dbManager.dbPool)
        addTeardownBlock { @MainActor in GoogleConnectFlow.shared.onSignInEnded = nil }
        await appState.googleAccountsViewModel?.refreshTask?.value
        XCTAssertFalse(appState.featureVisibility.connectedSources.calendar)

        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "me@x.com", calendarEnabled: true)
        }
        await GoogleConnectFlow.shared.onSignInEnded?()
        XCTAssertTrue(appState.featureVisibility.connectedSources.calendar)
        XCTAssertEqual(appState.owner.id, "google:me@x.com")
        XCTAssertEqual(appState.googleAccountsViewModel?.accounts.count, 1)
    }

    /// The sources could not be read when a calendar came: the next look at the
    /// unchanged calendar accounts reads them.
    func testAFailedSourcesReadIsMadeAgainWithTheNextAccountsRead() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initCalendarAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.calendarAccountsViewModel)
        // The app's own first read: a second one beside it could be dropped as
        // the older, and return before the sources are read.
        await vm.refreshTask?.value
        XCTAssertFalse(appState.featureVisibility.connectedSources.calendar)

        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertCalendarAccount(db)
            try db.execute(sql: "ALTER TABLE linear_accounts RENAME TO moved")
        }
        await vm.refreshAsync()
        XCTAssertEqual(vm.accounts.count, 1)
        XCTAssertFalse(appState.featureVisibility.connectedSources.calendar)

        try await dbManager.dbPool.write { try $0.execute(sql: "ALTER TABLE moved RENAME TO linear_accounts") }
        await vm.refreshAsync()
        XCTAssertTrue(appState.featureVisibility.connectedSources.calendar)
    }

    /// The Jira accounts VM's reload hook re-resolves the owner too.
    func testOwner02JiraAccountReloadRefreshesOwner() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initJiraAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.jiraAccountsViewModel)
        await vm.refreshAsync()
        XCTAssertEqual(appState.owner, .unknown)

        try await dbManager.dbPool.write { db in
            let id = try TestDatabase.insertJiraAccount(db, cloudID: "c1")
            try db.execute(
                sql: "UPDATE jira_accounts SET owner_account_id = 'acc-9' WHERE id = ?",
                arguments: [id]
            )
        }
        await vm.refreshAsync()

        XCTAssertEqual(appState.owner.id, "jira:acc-9")
        XCTAssertEqual(appState.owner.source, .jira)
    }

    /// The email (IMAP/Outlook) accounts VM's reload hook re-resolves the
    /// owner too: an email-only install gets its owner the moment the
    /// mailbox is added (OWNER-01 email rung, ask #307).
    func testOwner02EmailAccountReloadRefreshesOwner() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initEmailAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.emailAccountsViewModel)
        await vm.refreshAsync()
        XCTAssertEqual(appState.owner, .unknown)

        try await dbManager.dbPool.write { db in
            try TestDatabase.insertEmailAccount(db, emailAddress: "Me@Example.com")
        }
        await vm.refreshAsync()

        XCTAssertEqual(appState.owner.id, "email:me@example.com")
        XCTAssertEqual(appState.owner.source, .email)
    }

    // MARK: - Onboarding launch state

    /// A Feature Manager listing nothing: a test AppState never runs the
    /// real `features list`.
    private static func noFeatures() -> FeatureManagerService {
        FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
    }

    private func onboardingSuite() throws -> (UserDefaults, String) {
        let name = "AppStateTests.onboarding.\(UUID().uuidString)"
        return (try XCTUnwrap(UserDefaults(suiteName: name)), name)
    }

    /// Launch with this suite and DB: the state `initialize()` derives after
    /// the DB opened (or, with `db: nil`, failed to). `backgroundRuns` is the
    /// background AI answer in a private config.yaml (nil = not answered), so
    /// the route never depends on this Mac's own config.
    private func launch(
        _ defaults: UserDefaults, db: DatabaseManager?, backgroundRuns: String? = "allowed"
    ) async -> AppState {
        let appState = AppState(onboardingDefaults: defaults, featureManager: Self.noFeatures())
        appState.sharedConfig = consentConfig(backgroundRuns)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = db
        await appState.refreshConnectedSources()
        await appState.reconcileOnboarding(dbPool: db?.dbPool)
        return appState
    }

    private func consentConfig(_ backgroundRuns: String?) -> ConfigService {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-launch-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        if let backgroundRuns {
            try? "ai: {background_runs: \(backgroundRuns)}\n".write(toFile: path, atomically: true, encoding: .utf8)
        }
        return ConfigService(configPath: path)
    }

    private func screen(_ appState: AppState) -> NavigationRoot.Screen {
        NavigationRoot.screen(
            isLoading: false, ambiguousWorkspaces: [], databaseKeyFailure: nil, needsOnboarding: appState.needsOnboarding
        )
    }

    /// GUARD: no UserDefaults at all (a new Mac, a wiped defaults domain) on
    /// an install whose DB says onboarding is done opens the main window —
    /// never onboarding again.
    func testNoLocalKeysAndOnboardingDoneInDBOpensMainWindow() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "me@example.com")
            try TestDatabase.insertProfile(db, slackUserID: "google:me@example.com", onboardingDone: true)
        }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertEqual(screen(appState), .main)
        XCTAssertEqual(defaults.string(forKey: OnboardingStateMachineV2.stepKey), "complete")
    }

    /// Learn's "finished before this launch" follows the profile a launch
    /// restores onboarding from, not only the local step read at init.
    func testLearnOnboardingFinishedRestoredFromProfile() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "me@example.com")
            try TestDatabase.insertProfile(db, slackUserID: "google:me@example.com", onboardingDone: true)
        }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertTrue(appState.learnOnboardingFinishedAtLaunch)
    }

    func testLearnOnboardingNotFinishedOnAFreshInstall() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertFalse(appState.learnOnboardingFinishedAtLaunch)
    }

    func testFreshInstallOpensGoals() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertEqual(screen(appState), .onboarding)
    }

    /// Quiet start C40: an install that finished onboarding before goals were
    /// saved keeps reading as all four, whether its local step says so or
    /// only its database. Nothing is written.
    func testFinishedInstallWithoutSavedGoalsReadsAsBefore() async throws {
        for stepSaysFinished in [true, false] {
            let (defaults, suiteName) = try onboardingSuite()
            defer { defaults.removePersistentDomain(forName: suiteName) }
            if stepSaysFinished {
                defaults.set(OnboardingV2Step.complete.rawValue, forKey: OnboardingStateMachineV2.stepKey)
            } else {
                try await dbManager.dbPool.write { db in
                    _ = try TestDatabase.insertGoogleAccount(db, email: "me@example.com")
                    try TestDatabase.insertProfile(db, slackUserID: "google:me@example.com", onboardingDone: true)
                }
            }

            let appState = await launch(defaults, db: dbManager)

            XCTAssertEqual(appState.onboardingGoals.savedGoals, Set(OnboardingGoal.allCases))
            XCTAssertNil(defaults.object(forKey: OnboardingGoalsModel.goalsKey))
            XCTAssertNil(defaults.object(forKey: OnboardingGoalsModel.draftKey))
        }
    }

    /// A first run is not a finished install: its goals start empty.
    func testFreshInstallHasNoGoals() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(appState.onboardingGoals.savedGoals, [])
        XCTAssertEqual(appState.onboardingGoals.selection.goals, [])
    }

    func testFreshInstallWithoutADatabaseOpensGoals() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let appState = await launch(defaults, db: nil)

        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertEqual(screen(appState), .onboarding)
    }

    /// The legacy `onboarding_current_step` mapping holds through AppState:
    /// 7 (complete) → main window even with no profile row; a mid-way step
    /// starts over at Goals.
    func testLegacyCompleteStepOpensMainWindow() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(7, forKey: OnboardingStateMachineV2.legacyStepKey)

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(screen(appState), .main)
        XCTAssertNil(defaults.object(forKey: OnboardingStateMachineV2.legacyStepKey))
    }

    func testLegacyMidwayStepStartsOverAtGoals() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(3, forKey: OnboardingStateMachineV2.legacyStepKey)

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertEqual(screen(appState), .onboarding)
    }

    /// A relaunch on Connect after the saved goals became Development only:
    /// nothing is left after the skipped step, so launch goes back to Goals
    /// rather than to `.complete` — Goals' Continue runs the completion
    /// sequence that writes `onboarding_done`.
    func testLaunchNeverSettlesPastTheCompletionSequence() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(OnboardingV2Step.connect.rawValue, forKey: OnboardingStateMachineV2.stepKey)
        defaults.set(["development"], forKey: OnboardingGoalsModel.goalsKey)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertEqual(screen(appState), .onboarding)
    }

    /// About you was removed (#758): an install parked on it on upgrade
    /// resumes at Connect, and Connect's Continue finishes onboarding.
    func testLaunchOnTheRemovedAboutYouStepResumesAtConnectAndFinishes() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set("aboutYou", forKey: OnboardingStateMachineV2.stepKey)
        defaults.set(["workCommunication"], forKey: OnboardingGoalsModel.goalsKey)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }

        let appState = await launch(defaults, db: dbManager)
        XCTAssertEqual(appState.onboarding.currentStep, .connect)
        XCTAssertEqual(screen(appState), .onboarding)

        appState.daemonControlOverride = FakeDaemon()
        await appState.leaveOnboardingStep(.connect, route: appState.onboardingRoute) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertFalse(appState.needsOnboarding)
        XCTAssertNil(appState.onboardingStepError)
        let done = try await dbManager.dbPool.read { db in
            try Bool.fetchOne(db, sql: "SELECT onboarding_done FROM user_profile LIMIT 1")
        }
        XCTAssertEqual(done, true)
    }

    /// Parked on the removed About you with the background AI answer still
    /// due (#1886): Connect's Continue goes to the consent step, not done.
    func testLaunchOnTheRemovedAboutYouStepUnansweredGoesThroughConsent() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set("aboutYou", forKey: OnboardingStateMachineV2.stepKey)
        defaults.set(["workCommunication"], forKey: OnboardingGoalsModel.goalsKey)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }

        let appState = await launch(defaults, db: dbManager, backgroundRuns: nil)
        XCTAssertEqual(appState.onboarding.currentStep, .connect)
        XCTAssertTrue(appState.onboardingRoute.consentPrompt)

        await appState.leaveOnboardingStep(.connect, route: appState.onboardingRoute) {}
        XCTAssertEqual(appState.onboarding.currentStep, .aiConsent)
        XCTAssertTrue(appState.needsOnboarding)
    }

    /// Relaunched on Connect with Development-only goals and the answer due:
    /// the consent step is still ahead (its answer runs the completion
    /// sequence), so launch settles there instead of back at Goals.
    func testLaunchOnSkippedConnectUnansweredSettlesOnConsent() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(OnboardingV2Step.connect.rawValue, forKey: OnboardingStateMachineV2.stepKey)
        defaults.set(["development"], forKey: OnboardingGoalsModel.goalsKey)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }

        let appState = await launch(defaults, db: dbManager, backgroundRuns: nil)

        XCTAssertEqual(appState.onboarding.currentStep, .aiConsent)
        XCTAssertEqual(screen(appState), .onboarding)
    }

    /// Parked on the removed About you with Development-only goals: Connect
    /// does not apply to them, so the install resumes at Goals, still
    /// onboarding.
    func testLaunchOnTheRemovedAboutYouStepWithDevelopmentOnlyGoalsResumesAtGoals() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set("aboutYou", forKey: OnboardingStateMachineV2.stepKey)
        defaults.set(["development"], forKey: OnboardingGoalsModel.goalsKey)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertTrue(appState.needsOnboarding)
        XCTAssertEqual(screen(appState), .onboarding)
    }

    /// Run setup again: back to Goals; finish brings the daemon up again.
    func testStartOnboardingResetsToGoals() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(7, forKey: OnboardingStateMachineV2.legacyStepKey)
        let appState = await launch(defaults, db: dbManager)

        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)

        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertTrue(appState.needsOnboarding)
    }

    func testLegacyCompleteStepWithoutADatabaseOpensMainWindow() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(7, forKey: OnboardingStateMachineV2.legacyStepKey)

        let appState = await launch(defaults, db: nil)

        XCTAssertEqual(screen(appState), .main)
    }

    /// An unreadable profile opens the main window for this launch but is
    /// not taken as "done": the next launch checks again.
    func testUnreadableProfileSkipsOnboardingForThisLaunchOnly() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        try await dbManager.dbPool.write { db in try db.execute(sql: "DROP TABLE slack_accounts") }

        let appState = await launch(defaults, db: dbManager)

        XCTAssertEqual(screen(appState), .main)
        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertEqual(defaults.string(forKey: OnboardingStateMachineV2.stepKey), "purpose")
        // The launch goes on as a finished install, so it reads as one (C40).
        XCTAssertEqual(appState.onboardingGoals.savedGoals, Set(OnboardingGoal.allCases))
        XCTAssertNil(defaults.object(forKey: OnboardingGoalsModel.goalsKey))
    }

    func testStartOnboardingResetsTheGoalsStep() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        let appState = await launch(defaults, db: dbManager)
        appState.onboardingGoals.isCustomizingFeatures = true

        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)

        XCTAssertFalse(appState.onboardingGoals.isCustomizingFeatures)
        XCTAssertEqual(appState.onboardingGoals.agentChoice, OnboardingAgentChoice())
        XCTAssertNil(appState.onboardingStepError)
    }

    // MARK: - Onboarding Connect wiring

    /// Records each people-load launch; finishes at once.
    @MainActor
    @Observable
    final class RosterLaunches {
        var accounts: [Int] = []
    }

    /// Waits until `condition` holds, re-checked once per main-actor turn and
    /// bounded by a count of turns (`settles`): a condition over a fake's
    /// plain state is re-checked too, and one that never holds fails here
    /// instead of hanging the run.
    private func waitUntil(
        _ condition: @escaping @MainActor () -> Bool,
        file: StaticString = #filePath,
        line: UInt = #line
    ) async {
        let held = await settles(condition)
        XCTAssertTrue(held, "the condition never held", file: file, line: line)
    }

    private func onboardingAppState(_ launches: RosterLaunches) -> AppState {
        let run: PeopleRosterLoad.Run = { accountID, _ in
            await MainActor.run { launches.accounts.append(accountID) }
            return (0, "")
        }
        let appState = AppState.isolated(peopleRosterRun: run)
        appState.databaseManager = dbManager
        appState.needsOnboarding = true
        return appState
    }

    /// The connect lands after its sheet was closed (mid-sign-in): the
    /// account list refresh it ends with starts the load, exactly once.
    func testNewSlackAccountStartsThePeopleLoadOnce() async throws {
        let launches = RosterLaunches()
        let appState = onboardingAppState(launches)
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.slackAccountsViewModel)
        await vm.refreshAsync()

        let id = try await dbManager.dbPool.write { db in try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await vm.refreshAsync()
        await waitUntil { launches.accounts.count == 1 }
        await vm.refreshAsync()
        await appState.peopleRoster.waitForCompletion()

        XCTAssertEqual(launches.accounts, [Int(id)])
    }

    /// A relaunch mid-onboarding with Slack connected: the first account
    /// refresh resumes the load by itself (no view `.task` needed), and
    /// later refreshes — closing the Google or Jira sheet — start no other.
    func testFirstRefreshResumesTheLoadForAConnectedAccountOnce() async throws {
        let launches = RosterLaunches()
        let appState = onboardingAppState(launches)
        let id = try await dbManager.dbPool.write { db in try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.slackAccountsViewModel)
        await waitUntil { launches.accounts.count == 1 }
        await appState.peopleRoster.waitForCompletion()
        await vm.refreshAsync()
        await vm.refreshAsync()
        // A load these refreshes started would run here, to its end.
        await appState.peopleRoster.waitForCompletion()

        XCTAssertEqual(launches.accounts, [Int(id)])
    }

    /// A relaunch on Connect: the connected account's load runs
    /// once.
    func testResumePeopleRosterStartsOnceForAConnectedAccount() async throws {
        let launches = RosterLaunches()
        let appState = onboardingAppState(launches)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        await appState.slackAccountsViewModel?.refreshAsync()

        appState.resumePeopleRosterIfNeeded()
        await appState.peopleRoster.waitForCompletion()
        appState.resumePeopleRosterIfNeeded()

        XCTAssertEqual(launches.accounts.count, 1)
    }

    /// A purged Slack account counts as removed (ask #491): no load starts.
    func testResumePeopleRosterSkipsAPurgedAccount() async throws {
        let launches = RosterLaunches()
        let appState = onboardingAppState(launches)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1", status: "purged") }
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        await appState.slackAccountsViewModel?.refreshAsync()

        appState.resumePeopleRosterIfNeeded()
        await appState.peopleRoster.waitForCompletion()

        XCTAssertEqual(launches.accounts, [])
    }

    // MARK: - Onboarding database and finish

    /// Counts opens; returns the test database.
    private final class OpenCounter: @unchecked Sendable {
        private let lock = NSLock()
        private var value = 0
        var count: Int { lock.withLock { value } }
        func bump() { lock.withLock { value += 1 } }
    }

    func testOpenDatabaseForOnboardingIsANoOpWhenOpen() async throws {
        let opens = OpenCounter()
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { opens.bump(); return manager }
        let appState = AppState.isolated(openDatabase: open)
        appState.databaseManager = dbManager

        let failure = await appState.openDatabaseForOnboarding()

        XCTAssertNil(failure)
        XCTAssertEqual(opens.count, 0)
    }

    func testConcurrentOpensShareOneOpen() async throws {
        let opens = OpenCounter()
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { opens.bump(); return manager }
        let appState = AppState.isolated(openDatabase: open)

        async let first = appState.openDatabaseForOnboarding()
        async let second = appState.openDatabaseForOnboarding()
        let results = await [first, second]

        XCTAssertEqual(results, [nil, nil])
        XCTAssertEqual(opens.count, 1)
        XCTAssertNotNil(appState.slackAccountsViewModel, "the Connect sheets' view models are built")
        XCTAssertNil(appState.calendarViewModel, "the rest waits for completion")
    }

    func testFailedOpenIsReported() async {
        let appState = AppState.isolated()
        let failure = await appState.openDatabaseForOnboarding()
        XCTAssertNotNil(failure)
        XCTAssertNil(appState.databaseManager)
    }

    /// Fresh install: Goals opened the DB for Connect, which starts the
    /// daemon without sync (mobile Inbox spec §3); leaving the last step runs
    /// the whole completion sequence — onboarding_done written first, then
    /// the daemon restarted with sync exactly once — and wires the rest of
    /// the app once.
    func testFinishAfterTheOnboardingOpenStartsTheDaemonOnce() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        var appWirings = 0
        var retries = 0
        appState.wireAppDatabaseOverride = { _ in appWirings += 1 }
        appState.needsOnboarding = true

        // Goals → Connect: the open starts the daemon without sync.
        let route = OnboardingRoute(goals: [.tasksAndJira])
        await appState.leaveOnboardingStep(.purpose, route: route) {}
        await appState.daemonStartChain?.value
        XCTAssertEqual(appState.onboarding.currentStep, .connect)
        XCTAssertEqual(daemon.startNoSync, [true], "the open starts the daemon without sync")
        XCTAssertEqual(daemon.restarts, 0, "no step before finish restarts it")

        await appState.leaveOnboardingStep(.connect, route: route) { retries += 1 }
        // A stray second click after finish starts nothing more.
        await appState.leaveOnboardingStep(.connect, route: route) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.starts, 1)
        XCTAssertEqual(daemon.restartNoSync, [false], "the finish restarts it once, with sync")
        XCTAssertEqual(appWirings, 1)
        XCTAssertEqual(retries, 1)
        XCTAssertFalse(appState.needsOnboarding)
        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertNil(appState.onboardingStepError)
        let done = try await dbManager.dbPool.read { db in
            try Bool.fetchOne(db, sql: "SELECT onboarding_done FROM user_profile LIMIT 1")
        }
        XCTAssertEqual(done, true)
    }

    /// "Run setup again" with a live daemon: finish restarts it once so the
    /// new feature set reaches it. Goals is the last step for Development
    /// only, and leaving it writes `onboarding_done`.
    func testFinishRestartsARunningDaemonOnce() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        daemon.running = true
        appState.daemonControlOverride = daemon
        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)

        await appState.leaveOnboardingStep(.purpose, route: OnboardingRoute(goals: [.development])) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertEqual(daemon.starts, 0)
        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        let done = try await dbManager.dbPool.read { db in
            try Bool.fetchOne(db, sql: "SELECT onboarding_done FROM user_profile LIMIT 1")
        }
        XCTAssertEqual(done, true)
    }

    /// The DB flag lands before the daemon starts: a failed write starts
    /// nothing and leaves onboarding where it is.
    func testFailedDoneWriteStartsNoDaemon() async throws {
        let manager = try XCTUnwrap(dbManager)
        try await manager.dbPool.write { db in try db.execute(sql: "DROP TABLE user_profile") }
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)

        await appState.leaveOnboardingStep(.purpose, route: OnboardingRoute(goals: [.development])) {}

        XCTAssertEqual(daemon.starts + daemon.restarts, 0)
        XCTAssertTrue(appState.needsOnboarding)
        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertNotNil(appState.onboardingStepError)
    }

    // MARK: - Finish writes the flag alone

    /// Leaving the last step writes `onboarding_done` and nothing else: the
    /// profile's role and people are left as they were.
    func testFinishWritesOnlyTheFlag() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertSlackAccount(db, teamID: "T1", currentUserID: "1:U_ME")
            try TestDatabase.insertProfile(
                db, slackUserID: "1:U_ME", role: "old role", reports: #"["1:U_OLD"]"#, manager: "1:U_BOSS"
            )
        }
        appState.needsOnboarding = true
        appState.onboarding.goTo(.connect)
        await appState.leaveOnboardingStep(.connect, route: OnboardingRoute(goals: [.workCommunication])) {}
        XCTAssertEqual(appState.onboarding.currentStep, .complete)

        let written = try await dbManager.dbPool.read { db in try ProfileQueries.fetchCurrentProfile(db) }
        let profile = try XCTUnwrap(written)
        XCTAssertTrue(profile.onboardingDone)
        XCTAssertEqual(profile.role, "old role")
        XCTAssertEqual(profile.manager, "1:U_BOSS")
        XCTAssertEqual(profile.reports, #"["1:U_OLD"]"#)
    }

    // MARK: - Slack connected after onboarding

    /// A finished install (no onboarding pending) with its Slack accounts
    /// VM; returns the state and the launches the people load made.
    private func finishedInstall() async throws -> (AppState, RosterLaunches, SlackAccountsViewModel) {
        let launches = RosterLaunches()
        let appState = onboardingAppState(launches)
        appState.needsOnboarding = false
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.slackAccountsViewModel)
        await vm.refreshAsync()
        return (appState, launches, vm)
    }

    /// The people load is onboarding's: a first or a second workspace
    /// connected from Settings later starts none.
    func testSlackConnectAfterOnboardingStartsNoPeopleLoad() async throws {
        let (appState, launches, vm) = try await finishedInstall()

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await vm.refreshAsync()
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T2") }
        await vm.refreshAsync()

        XCTAssertEqual(launches.accounts, [])
        XCTAssertEqual(appState.peopleRoster.state, .idle)
    }

    // MARK: - Finish in the background, Reset LLM data

    /// A restart may wait a minute for the old daemon to die: finish
    /// reaches .complete without waiting for it.
    func testFinishDoesNotWaitForTheRestart() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.holdRestart = true
        appState.daemonControlOverride = daemon
        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)

        await appState.leaveOnboardingStep(.purpose, route: OnboardingRoute(goals: [.development])) {}

        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertFalse(appState.needsOnboarding)
        await waitUntil { daemon.isRestartParked }
        XCTAssertEqual(daemon.restarts, 1, "the restart is still running")
        daemon.releaseRestart()
        await appState.daemonStartChain?.value
        XCTAssertNil(appState.daemonStartFailure)
    }

    /// A daemon that does not start still finishes onboarding, and says so.
    func testFinishWhenTheDaemonFailsToStart() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        daemon.startSucceeds = false
        appState.daemonControlOverride = daemon
        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)

        await appState.leaveOnboardingStep(.purpose, route: OnboardingRoute(goals: [.development])) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.starts, 1)
        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertNotNil(appState.daemonStartFailure, "the landing says the sync did not start")
        appState.dismissDaemonBanner()
        XCTAssertNil(appState.daemonStartFailure)
    }

    private func workspaceWithStamps() throws -> String {
        let dir = (NSTemporaryDirectory() as NSString).appendingPathComponent("ws-\(UUID().uuidString)")
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        for name in DaemonStampFiles.names + ["last_sync.json"] {
            FileManager.default.createFile(atPath: (dir as NSString).appendingPathComponent(name), contents: Data("x".utf8))
        }
        return dir
    }

    /// Reset LLM data: the daemon stops, the tables and its stamps go, then
    /// one restart rebuilds everything.
    func testResetLLMDataClearsStampsAndRestartsTheDaemon() async throws {
        let dir = try workspaceWithStamps()
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        appState.daemonControlOverride = daemon
        let wipe = FakeCLIRunner()
        appState.findWipeLLMRunner = { wipe }

        try await appState.resetLLMData(workspaceDir: dir)
        XCTAssertEqual(wipe.invocations, [["db", "wipe-llm"]], "the wipe is Go's verb")

        XCTAssertEqual(daemon.stops, 1)
        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertEqual(daemon.starts, 0)
        let left = try FileManager.default.contentsOfDirectory(atPath: dir)
        XCTAssertEqual(left, ["last_sync.json"], "only the stamps go; the sync record stays")
    }

    /// Reset LLM data is one start-queue item: a banner Start pressed while
    /// it restarts waits for it, and finds the daemon it left running.
    func testResetLLMDataBlocksABannerStart() async throws {
        let dir = try workspaceWithStamps()
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.holdRestart = true
        appState.daemonControlOverride = daemon

        let reset = Task { try await appState.resetLLMData(workspaceDir: dir) }
        await untilObserved { daemon.isRestartParked }
        appState.startDaemonFromBanner()
        // The main executor is FIFO: a job enqueued now runs behind the banner
        // item's first turn, which — were it not queued behind the reset —
        // would find the daemon stopped (the reset's stop) and start it.
        await Task { @MainActor in }.value
        XCTAssertEqual(daemon.starts, 0, "the Start waits for the reset")
        XCTAssertFalse(daemon.running, "the reset's restart is still parked")
        daemon.releaseRestart()
        try await reset.value
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts, 0, "the reset's restart left a daemon running")
        XCTAssertNil(appState.daemonStartFailure)
    }

    func testResetLLMDataSurfacesAFailedRestart() async throws {
        let dir = try workspaceWithStamps()
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.restartError = DaemonRestartError.cliNotFound
        appState.daemonControlOverride = daemon

        do {
            try await appState.resetLLMData(workspaceDir: dir)
            XCTFail("a failed restart must reach the Settings error line")
        } catch {}

        XCTAssertEqual(daemon.stops, 0, "nothing to stop")
    }

    // MARK: - Run setup again

    func testRerunStartsAtGoalsSeededFromWhatIsInEffect() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(7, forKey: OnboardingStateMachineV2.legacyStepKey)
        let appState = await launch(defaults, db: dbManager)
        let enabled = OnboardingFeaturePlan.enabledFeatureIDs(for: [.tasksAndJira])

        appState.startOnboarding(enabledFeatureIDs: enabled, configuredLanguage: "Polish")

        XCTAssertEqual(appState.onboarding.currentStep, .purpose)
        XCTAssertTrue(appState.isOnboardingRerun)
        XCTAssertEqual(screen(appState), .onboarding)
        XCTAssertEqual(appState.onboardingGoals.selection.enabledFeatureIDs, enabled)
        XCTAssertFalse(appState.onboardingGoals.selection.isCustomized)
        XCTAssertEqual(appState.onboardingGoals.language, "Polish")
    }

    /// No digest.language: English (what the pipelines use), not the Mac's.
    func testRerunWithoutAConfiguredLanguagePrefillsEnglish() {
        let appState = AppState.isolated()
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)
        XCTAssertEqual(appState.onboardingGoals.language, "English")
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: "  ")
        XCTAssertEqual(appState.onboardingGoals.language, "English")
    }

    /// Cancel goes back to the main window and writes nothing.
    func testCancelRerunReturnsToTheMainWindowWritingNothing() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        defaults.set(7, forKey: OnboardingStateMachineV2.legacyStepKey)
        try await dbManager.dbPool.write { db in
            try TestDatabase.insertProfile(db, slackUserID: "1:U_ME", role: "kept", onboardingDone: true)
        }
        let appState = await launch(defaults, db: dbManager)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)
        appState.onboarding.goTo(.connect)

        appState.cancelOnboardingRerun()

        XCTAssertEqual(screen(appState), .main)
        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertFalse(appState.isOnboardingRerun)
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts + daemon.restarts + daemon.stops, 0, "nothing changed: no restart")
        let role = try await dbManager.dbPool.read { db in try String.fetchOne(db, sql: "SELECT role FROM user_profile") }
        XCTAssertEqual(role, "kept", "the profile is untouched")
    }

    /// A first-run onboarding has no Cancel.
    func testFirstRunCannotBeCancelled() async throws {
        let (defaults, suiteName) = try onboardingSuite()
        defer { defaults.removePersistentDomain(forName: suiteName) }
        let appState = await launch(defaults, db: dbManager)
        XCTAssertFalse(appState.isOnboardingRerun)
        appState.cancelOnboardingRerun()
        XCTAssertEqual(screen(appState), .onboarding)
    }

    // MARK: - Verify follow-ups 2

    /// The daemon outlives the stop: nothing is wiped and the failure
    /// reaches Settings; a restart is still attempted so the reset never
    /// leaves the app without a daemon.
    func testResetLLMDataWipesNothingWhenTheDaemonDoesNotStop() async throws {
        let dir = try workspaceWithStamps()
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.stopTimesOut = true
        appState.daemonControlOverride = daemon
        let wipe = FakeCLIRunner()
        appState.findWipeLLMRunner = { wipe }

        do {
            try await appState.resetLLMData(workspaceDir: dir)
            XCTFail("a daemon that does not stop must stop the reset")
        } catch {
            XCTAssertEqual(error as? DaemonRestartError, .stopTimedOut(pid: 4242), "the first error is reported")
        }

        XCTAssertEqual(wipe.invocations, [], "the wipe never ran")
        XCTAssertEqual(daemon.stops, 1)
        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertEqual(Set(try FileManager.default.contentsOfDirectory(atPath: dir)),
                       Set(DaemonStampFiles.names + ["last_sync.json"]), "no stamp removed")
    }

    /// `db wipe-llm` exits non-zero (its transaction rolled back): the stamps
    /// stay, the failure reaches Settings, and the daemon still restarts.
    func testResetLLMDataReportsAFailedWipeAndStillRestarts() async throws {
        let dir = try workspaceWithStamps()
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        appState.daemonControlOverride = daemon
        let wipe = FakeCLIRunner()
        wipe.shouldThrow = CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: wiping LLM data: database is locked")
        appState.findWipeLLMRunner = { wipe }

        do {
            try await appState.resetLLMData(workspaceDir: dir)
            XCTFail("a failed wipe must reach the Settings error line")
        } catch {
            guard case .nonZeroExit(1, _)? = error as? CLIRunnerError else { return XCTFail("\(error)") }
        }

        XCTAssertEqual(wipe.invocations, [["db", "wipe-llm"]])
        XCTAssertEqual(daemon.restarts, 1, "the reset never leaves the app without a daemon")
        XCTAssertEqual(Set(try FileManager.default.contentsOfDirectory(atPath: dir)),
                       Set(DaemonStampFiles.names + ["last_sync.json"]), "no stamp removed after a failed wipe")
    }

    /// No CLI installed: nothing is wiped, `binaryNotFound` reaches Settings,
    /// and the daemon still restarts.
    func testResetLLMDataWithoutTheCLIWipesNothingAndStillRestarts() async throws {
        let dir = try workspaceWithStamps()
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        appState.daemonControlOverride = daemon
        appState.findWipeLLMRunner = { nil }

        do {
            try await appState.resetLLMData(workspaceDir: dir)
            XCTFail("a missing CLI must reach the Settings error line")
        } catch {
            guard case .binaryNotFound? = error as? CLIRunnerError else { return XCTFail("\(error)") }
        }

        XCTAssertEqual(daemon.stops, 1)
        XCTAssertEqual(daemon.restarts, 1, "the reset never leaves the app without a daemon")
        XCTAssertEqual(Set(try FileManager.default.contentsOfDirectory(atPath: dir)),
                       Set(DaemonStampFiles.names + ["last_sync.json"]), "no stamp removed")
    }

    /// Two finishes in a row (a quick re-run): the second bring-up waits
    /// for the first, so the restarts never overlap.
    func testFinishBringUpsAreChained() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.holdRestart = true
        appState.daemonControlOverride = daemon
        let route = OnboardingRoute(goals: [.development])

        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)
        await appState.leaveOnboardingStep(.purpose, route: route) {}
        await waitUntil { daemon.isRestartParked }

        // A re-run that connects an account (so it restarts too).
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.slackAccountsViewModel)
        await vm.refreshAsync()
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await vm.refreshAsync()
        await appState.leaveOnboardingStep(.purpose, route: route) {}
        XCTAssertEqual(daemon.restarts, 1, "the second restart waits for the first")

        daemon.releaseRestart()
        await waitUntil { daemon.restarts == 2 && daemon.isRestartParked }
        daemon.releaseRestart()
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.restarts, 2)
        XCTAssertEqual(daemon.mostRestartsAtOnce, 1, "never two restarts at once")
    }

    // MARK: - #296 review

    /// An account connected during a re-run (its sheet defers the restart):
    /// Cancel still restarts the daemon, once.
    func testCancelAfterAChangeRestartsTheDaemonOnce() async throws {
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.slackAccountsViewModel)
        await vm.refreshAsync()
        let daemon = FakeDaemon()
        daemon.running = true
        appState.daemonControlOverride = daemon
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await vm.refreshAsync()
        appState.cancelOnboardingRerun()
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertEqual(daemon.starts, 0)
    }

    /// A re-run finished without a change: no restart, and the owner stays
    /// where they were.
    func testUnchangedRerunFinishKeepsTheDaemonAndTheTab() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        appState.daemonControlOverride = daemon
        appState.selectedDestination = .targets
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)

        await appState.leaveOnboardingStep(.purpose, route: OnboardingRoute(goals: [.development])) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertEqual(daemon.restarts + daemon.starts, 0)
        XCTAssertEqual(appState.selectedDestination, .targets)
    }

    /// ...but a daemon that is not running gets started.
    func testUnchangedRerunFinishStartsAStoppedDaemon() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: nil)

        await appState.leaveOnboardingStep(.purpose, route: OnboardingRoute(goals: [.development])) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.starts, 1)
        XCTAssertEqual(daemon.restarts, 0)
    }

    func testRerunFeaturesReadFailureIsShownAndStartsNothing() async {
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "list failed"))
        let appState = AppState.isolated(featuresRunner: runner)

        await appState.rerunOnboarding()

        XCTAssertNotNil(appState.rerunError)
        XCTAssertFalse(appState.needsOnboarding)
        XCTAssertFalse(appState.isOnboardingRerun)
        XCTAssertFalse(appState.isPreparingRerun)
    }

    func testRerunConfigReadFailureIsShownAndStartsNothing() async throws {
        let path = (NSTemporaryDirectory() as NSString).appendingPathComponent("bad-\(UUID().uuidString).yaml")
        try "digest: [unclosed".write(toFile: path, atomically: true, encoding: .utf8)
        defer { try? FileManager.default.removeItem(atPath: path) }
        let appState = AppState.isolated()

        await appState.rerunOnboarding { ConfigService(configPath: path) }

        XCTAssertEqual(appState.rerunError?.hasPrefix("Could not read the config"), true)
        XCTAssertFalse(appState.isOnboardingRerun)
    }

    func testRerunReadsTheConfigLanguage() async throws {
        let path = (NSTemporaryDirectory() as NSString).appendingPathComponent("ok-\(UUID().uuidString).yaml")
        try "digest:\n  language: Polish\n".write(toFile: path, atomically: true, encoding: .utf8)
        defer { try? FileManager.default.removeItem(atPath: path) }
        let appState = AppState.isolated()

        await appState.rerunOnboarding { ConfigService(configPath: path) }

        XCTAssertNil(appState.rerunError)
        XCTAssertTrue(appState.isOnboardingRerun)
        XCTAssertEqual(appState.onboardingGoals.language, "Polish")
    }

    /// No second re-run while one is on screen.
    func testRerunIsIgnoredDuringOnboarding() async {
        let appState = AppState.isolated()
        appState.needsOnboarding = true
        await appState.rerunOnboarding()
        XCTAssertFalse(appState.isOnboardingRerun)
    }

    // MARK: - Features for a source connected from Settings

    private static func featureJSON(_ id: String, state: String) -> String {
        """
        {"id":"\(id)","title":"\(id) title","description":"d","tagline":"t","benefits":[],"icon":"i",\
        "state":"\(state)","core":false,"parent":"","config_key":"\(id).enabled","cost":"light",\
        "feeds_into":[],"sub_toggles":[]}
        """
    }

    private func featuresRunner(disabled: [String], enabled: [String] = []) -> FakeCLIRunner {
        let rows = disabled.map { Self.featureJSON($0, state: "disabled") } + enabled.map { Self.featureJSON($0, state: "enabled") }
        return FakeCLIRunner(stdout: Data("{\"features\":[\(rows.joined(separator: ","))]}".utf8))
    }

    /// Jira connected from Settings: its task features, off now, are
    /// offered; Turn on enables them through the CLI and restarts once.
    func testNewJiraOffersItsFeaturesAndTurnOnEnablesThem() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step", "memory"], enabled: ["tracks"])
        let appState = AppState.isolated(featuresRunner: runner)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.databaseManager = dbManager
        await appState.refreshConnectedSources()

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value

        XCTAssertEqual(Set(appState.featureSuggestion.map(\.id)), ["stream-digests", "next-step"])
        XCTAssertTrue(appState.showsFeatureSuggestion)
        XCTAssertFalse(runner.calls.contains { $0.first == "features" && $0.dropFirst().first == "enable" },
                       "nothing is enabled before Turn on")

        appState.featureManager.setPending("tracks", enabled: false)
        await appState.acceptFeatureSuggestion()

        XCTAssertEqual(appState.featureManager.pending, ["tracks": false], "Settings → Features' staged change is left alone")
        XCTAssertFalse(runner.calls.contains(["features", "disable", "tracks"]))
        XCTAssertTrue(runner.calls.contains(["features", "enable", "next-step"]))
        XCTAssertTrue(runner.calls.contains(["features", "enable", "stream-digests"]))
        XCTAssertFalse(runner.calls.contains(["features", "enable", "memory"]))
        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertTrue(appState.featureSuggestion.isEmpty)
    }

    /// The offer sits over the main window (#899: connects happen in the
    /// Connections tab): presented once a suggestion waits and no Add
    /// account sheet is up. ViewInspector cannot open a native sheet, so the
    /// wiring is checked in the sources: the main window applies the
    /// presenter, the Settings window no longer shows the offer.
    func testMainWindowPresentsTheFeatureOffer() async throws {
        let (dbManager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let appState = AppState.isolated(featuresRunner: LiveFeaturesRunner(disabled: ["stream-digests"]))
        appState.daemonControlOverride = FakeDaemon()
        appState.databaseManager = dbManager
        await appState.refreshConnectedSources()
        let presenter = FeatureSuggestionPresenter(appState: appState)
        XCTAssertFalse(presenter.isPresented, "nothing to offer yet")

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value
        XCTAssertTrue(presenter.isPresented)
        appState.isAddingAccount = true
        XCTAssertFalse(presenter.isPresented, "never over an Add account sheet")

        let sources = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources")
        let navigation = try String(contentsOf: sources.appendingPathComponent("App/Navigation.swift"), encoding: .utf8)
        let settings = try String(contentsOf: sources.appendingPathComponent("Views/Settings/SettingsView.swift"), encoding: .utf8)
        XCTAssertTrue(navigation.contains(".modifier(FeatureSuggestionPresenter(appState: appState))"))
        XCTAssertFalse(settings.contains("FeatureSuggestion"))
    }

    func testNotNowEnablesNothing() async throws {
        let runner = featuresRunner(disabled: ["stream-digests", "next-step"])
        let appState = AppState.isolated(featuresRunner: runner)
        appState.databaseManager = dbManager
        await appState.refreshConnectedSources()
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value

        appState.declineFeatureSuggestion()

        XCTAssertFalse(appState.showsFeatureSuggestion)
        XCTAssertFalse(runner.invocations.contains { $0.dropFirst().first == "enable" })
    }

    /// The first read is a baseline, onboarding's own connects offer
    /// nothing, and the offer never shows over an Add account sheet.
    func testNoOfferOnLaunchOrDuringOnboardingOrOverAnAddSheet() async throws {
        let runner = featuresRunner(disabled: ["stream-digests", "next-step", "tracks"])
        let appState = AppState.isolated(featuresRunner: runner)
        appState.databaseManager = dbManager
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }
        await appState.refreshConnectedSources()
        XCTAssertNil(appState.featureSuggestionCheck, "the first read is a baseline")

        appState.needsOnboarding = true
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await appState.refreshConnectedSources()
        XCTAssertNil(appState.featureSuggestionCheck, "onboarding's Connect step picks its own features")

        appState.needsOnboarding = false
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertGoogleAccount(db, email: "me@example.com", gmailEnabled: true) }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value
        XCTAssertFalse(appState.featureSuggestion.isEmpty)
        XCTAssertTrue(appState.showsFeatureSuggestion)
        appState.isAddingAccount = true
        XCTAssertFalse(appState.showsFeatureSuggestion, "and never over an Add account sheet")
    }

    // MARK: - #285 review

    /// A features CLI whose list follows its own `features enable` calls.
    private final class LiveFeaturesRunner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var states: [String: String]
        private(set) var calls: [[String]] = []

        init(disabled: [String], enabled: [String] = []) {
            states = Dictionary(uniqueKeysWithValues: disabled.map { ($0, "disabled") } + enabled.map { ($0, "enabled") })
        }

        func run(args: [String]) async throws -> Data {
            lock.withLock {
                calls.append(args)
                if args.count == 3, args[0] == "features", args[1] == "enable" { states[args[2]] = "enabled" }
                let rows = states.keys.sorted().map { id in
                    """
                    {"id":"\(id)","title":"\(id)","description":"d","tagline":"t","benefits":[],"icon":"i",\
                    "state":"\(states[id] ?? "disabled")","core":false,"parent":"","config_key":"\(id).enabled",\
                    "cost":"light","feeds_into":[],"sub_toggles":[]}
                    """
                }
                return Data("{\"features\":[\(rows.joined(separator: ","))]}".utf8)
            }
        }
    }

    private func appStateOffering(_ runner: LiveFeaturesRunner) async throws -> AppState {
        let appState = AppState.isolated(featuresRunner: runner)
        appState.databaseManager = dbManager
        await appState.refreshConnectedSources()
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value
        return appState
    }

    /// The offer waits while the welcome tour covers the main window and
    /// comes up once it closes.
    func testFeatureSuggestionWaitsWhileTourShown() async throws {
        let appState = AppState.isolated(featuresRunner: LiveFeaturesRunner(disabled: ["stream-digests", "next-step"]))
        appState.databaseManager = dbManager
        await appState.refreshConnectedSources()
        appState.openWelcomeTour()
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value
        XCTAssertFalse(appState.featureSuggestion.isEmpty, "the offer is waiting")
        XCTAssertFalse(appState.showsFeatureSuggestion, "never over the tour")
        appState.closeWelcomeTour(dontShowAgain: false)
        XCTAssertTrue(appState.showsFeatureSuggestion)
    }

    /// The offer is up: the tour neither covers it nor pulls it away —
    /// not from Help, not on its own.
    func testTourWaitsWhileTheFeatureSuggestionIsUp() async throws {
        let appState = try await appStateOffering(LiveFeaturesRunner(disabled: ["stream-digests", "next-step"]))
        XCTAssertTrue(appState.showsFeatureSuggestion)
        XCTAssertFalse(appState.canOpenWelcomeTour)
        XCTAssertTrue(appState.welcomeTourAutoShowInputs.featureSuggestionDue)
        appState.openWelcomeTour()
        XCTAssertFalse(appState.isWelcomeTourShown)
        appState.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(appState.isWelcomeTourShown)
        XCTAssertTrue(appState.showsFeatureSuggestion, "the offer closes only through its own buttons")
    }

    /// The restart fails after the enables: the offer stays with the error;
    /// a retry finds everything on, only restarts, and closes the offer.
    func testRetryAfterAFailedRestartOnlyRestarts() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step"])
        let appState = try await appStateOffering(runner)
        let daemon = FakeDaemon()
        daemon.restartError = DaemonRestartError.startFailed(status: 1, stderr: "boom")
        appState.daemonControlOverride = daemon
        XCTAssertEqual(appState.featureSuggestion.count, 2)

        await appState.acceptFeatureSuggestion()
        XCTAssertNotNil(appState.featureSuggestionError)
        XCTAssertEqual(appState.featureSuggestion.count, 2, "the offer stays for a retry")
        XCTAssertEqual(daemon.restarts, 1)

        daemon.restartError = nil
        await appState.acceptFeatureSuggestion()

        XCTAssertEqual(daemon.restarts, 2)
        XCTAssertNil(appState.featureSuggestionError)
        XCTAssertNil(appState.featureManager.loadError, "no stale error left behind")
        XCTAssertTrue(appState.featureSuggestion.isEmpty)
        XCTAssertEqual(runner.calls.filter { $0.dropFirst().first == "enable" }.count, 2, "each feature enabled once")
    }

    /// A Slack connect from Settings: the offer waits for the Add sheet to
    /// go, then shows alone.
    func testFeatureOfferWaitsForTheAddSheet() async throws {
        let runner = LiveFeaturesRunner(disabled: ["tracks", "people-cards"])
        let appState = AppState.isolated(featuresRunner: runner)
        appState.databaseManager = dbManager
        appState.initSlackAccounts(dbPool: dbManager.dbPool)
        let vm = try XCTUnwrap(appState.slackAccountsViewModel)
        await vm.refreshAsync()
        await appState.refreshConnectedSources()
        appState.isAddingAccount = true

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await vm.refreshAsync()
        await appState.featureSuggestionCheck?.value
        XCTAssertFalse(appState.featureSuggestion.isEmpty)
        XCTAssertFalse(appState.showsFeatureSuggestion, "nothing over the Add sheet")

        appState.isAddingAccount = false
        XCTAssertTrue(appState.showsFeatureSuggestion)
    }

    /// A second source while the first offer is up adds to it.
    func testOffersMergeByID() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step", "tracks"])
        let appState = try await appStateOffering(runner)
        XCTAssertEqual(Set(appState.featureSuggestion.map(\.id)), ["stream-digests", "next-step"])

        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value

        XCTAssertEqual(Set(appState.featureSuggestion.map(\.id)), ["stream-digests", "next-step", "tracks"])
    }

    /// A sources read that began during onboarding and lands after its
    /// completion offers nothing: onboarding picked those features itself.
    func testReadStartedDuringOnboardingOffersNothing() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step"])
        let appState = AppState.isolated(featuresRunner: runner)
        appState.databaseManager = dbManager
        await appState.refreshConnectedSources()
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }

        appState.needsOnboarding = true
        // Hold the read back so onboarding ends while it is in flight.
        let pool = try XCTUnwrap(dbManager?.dbPool)
        let release = DispatchSemaphore(value: 0)
        let (held, hold) = AsyncStream<Void>.makeStream()
        let barrier = Task.detached {
            try pool.barrierWriteWithoutTransaction { _ in
                hold.yield()
                release.wait()
            }
        }
        var holds = held.makeAsyncIterator()
        _ = await holds.next() // the barrier holds the database
        // The refresh runs to its read (its first suspension) before the
        // test goes on: the read is in flight while onboarding ends.
        var refresh: Task<Void, Never>?
        await withCheckedContinuation { (started: CheckedContinuation<Void, Never>) in
            refresh = Task { @MainActor in
                started.resume()
                await appState.refreshConnectedSources()
            }
        }
        appState.needsOnboarding = false
        release.signal()
        _ = try await barrier.value
        await refresh?.value
        await appState.featureSuggestionCheck?.value

        XCTAssertTrue(appState.featureVisibility.connectedSources.jira, "the read did land")
        XCTAssertTrue(appState.featureSuggestion.isEmpty)
    }

    /// An offer that arrives while Turn on runs is kept and shown after it.
    func testOfferDuringAnApplyIsMergedAfterIt() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step", "tracks"])
        let appState = try await appStateOffering(runner)
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.holdRestart = true
        appState.daemonControlOverride = daemon

        let accept = Task { await appState.acceptFeatureSuggestion() }
        await waitUntil { daemon.isRestartParked }
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, teamID: "T1") }
        await appState.refreshConnectedSources()
        await appState.featureSuggestionCheck?.value
        XCTAssertEqual(Set(appState.featureSuggestion.map(\.id)), ["stream-digests", "next-step"], "left alone during the apply")

        daemon.releaseRestart()
        await accept.value

        XCTAssertEqual(appState.featureSuggestion.map(\.id), ["tracks"], "applied ids cleared, the late one kept")
    }

    // MARK: - Fresh install (final review A)

    /// Counts opens; fails until `ready`.
    private final class FlakyOpen: @unchecked Sendable {
        private let lock = NSLock()
        private var isReady = false
        private var opens = 0
        let manager: DatabaseManager
        init(_ manager: DatabaseManager) { self.manager = manager }
        func makeReady() { lock.withLock { isReady = true } }
        var count: Int { lock.withLock { opens } }
        func open() throws -> DatabaseManager {
            try lock.withLock {
                opens += 1
                guard isReady else { throw CocoaError(.fileNoSuchFile) }
                return manager
            }
        }
    }

    /// Records the Goals step's CLI actions.
    @MainActor
    private final class GoalsSpy {
        var calls: [String] = []
        var onInit: () -> Void = {}
    }

    private func goalsModel(_ spy: GoalsSpy, defaults: UserDefaults) -> OnboardingGoalsModel {
        OnboardingGoalsModel(
            defaults: defaults,
            systemLanguage: "English",
            checkAgents: {
                OnboardingAgentCheckResult(
                    statuses: [.claude: .ready, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
                )
            },
            configuredProvider: { "claude" },
            actions: OnboardingGoalsActions(
                initWorkspace: {
                    spy.calls.append("workspace init")
                    spy.onInit()
                },
                setLanguage: { spy.calls.append("language \($0)") },
                applyFeatures: { _ in
                    spy.calls.append("features")
                    return (nil, false)
                }
            )
        )
    }

    /// The real launch path of a fresh install: the database cannot open
    /// (no workspace), so nothing is connected — not the sidebar's fail-open
    /// `.all`. Goals' Continue then initializes the workspace, the route
    /// goes to Connect, and the onboarding open succeeds.
    func testFreshInstallInitializesTheWorkspaceAndOpensConnect() async throws {
        let opener = FlakyOpen(try XCTUnwrap(dbManager))
        let spy = GoalsSpy()
        spy.onInit = { opener.makeReady() }
        let open: @Sendable () throws -> DatabaseManager = { try opener.open() }
        let appState = AppState.isolated(openDatabase: open) { self.goalsModel(spy, defaults: $0) }
        XCTAssertTrue(appState.featureVisibility.connectedSources.slack, "the fail-open default before launch")

        await appState.handleLaunchDatabaseFailure(CocoaError(.fileNoSuchFile))
        XCTAssertTrue(appState.needsOnboarding)
        XCTAssertFalse(appState.onboardingHasSlackAccount)
        XCTAssertEqual(appState.featureVisibility.connectedSources, .none)

        let model = appState.onboardingGoals
        await model.prepareGoalsStep(configuredLanguage: nil)
        let submitted = await model.submit(hasSlackAccount: appState.onboardingHasSlackAccount)
        let route = try XCTUnwrap(submitted)
        XCTAssertEqual(spy.calls.filter { $0 == "workspace init" }.count, 1)
        XCTAssertEqual(route.step(after: .purpose), .connect)

        await appState.leaveOnboardingStep(.purpose, route: route) {}

        XCTAssertEqual(appState.onboarding.currentStep, .connect)
        XCTAssertNotNil(appState.databaseManager)
        XCTAssertNotNil(appState.slackAccountsViewModel, "the Connect sheets have their view models")
        XCTAssertNil(appState.onboardingStepError)
    }

    /// Development only on a fresh install: no Connect, no About you; finish
    /// opens the database itself, writes onboarding_done and starts the
    /// daemon.
    func testFreshDevelopmentOnlyInstallFinishes() async throws {
        let opener = FlakyOpen(try XCTUnwrap(dbManager))
        let spy = GoalsSpy()
        spy.onInit = { opener.makeReady() }
        let open: @Sendable () throws -> DatabaseManager = { try opener.open() }
        let appState = AppState.isolated(openDatabase: open) { self.goalsModel(spy, defaults: $0) }
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        await appState.handleLaunchDatabaseFailure(CocoaError(.fileNoSuchFile))

        let model = appState.onboardingGoals
        model.selection.goals = [.development]
        await model.prepareGoalsStep(configuredLanguage: nil)
        let submitted = await model.submit(hasSlackAccount: appState.onboardingHasSlackAccount)
        let route = try XCTUnwrap(submitted)
        XCTAssertEqual(route.step(after: .purpose), .complete)
        await appState.leaveOnboardingStep(.purpose, route: route) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(spy.calls.first, "workspace init")
        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertEqual(daemon.starts, 1)
        let done = try await dbManager.dbPool.read { db in
            try Bool.fetchOne(db, sql: "SELECT onboarding_done FROM user_profile LIMIT 1")
        }
        XCTAssertEqual(done, true)
    }

    /// Settings → Features applying its own batch: Turn on does nothing,
    /// says so, and keeps the offer.
    func testTurnOnWhileSettingsAppliesKeepsTheOffer() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step"])
        let appState = try await appStateOffering(runner)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.featureManager.isApplying = true

        await appState.acceptFeatureSuggestion()

        XCTAssertEqual(appState.featureSuggestionError, AppState.featureChangesBusy)
        XCTAssertEqual(appState.featureSuggestion.count, 2)
        XCTAssertEqual(daemon.restarts, 0)
        XCTAssertFalse(runner.calls.contains { $0.dropFirst().first == "enable" })

        appState.featureManager.isApplying = false
        await appState.acceptFeatureSuggestion()
        XCTAssertTrue(appState.featureSuggestion.isEmpty)
        XCTAssertNil(appState.featureSuggestionError)
    }

    /// The wipe fails after the stop: the daemon is still restarted and the
    /// wipe's error, the first one, is what Settings shows — even when the
    /// restart fails too.
    func testResetLLMDataRestartsAfterAFailedWipe() async throws {
        let dir = try workspaceWithStamps()
        defer {
            try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: dir)
            try? FileManager.default.removeItem(atPath: dir)
        }
        try FileManager.default.setAttributes([.posixPermissions: 0o555], ofItemAtPath: dir)
        let appState = AppState.isolated()
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        daemon.restartError = DaemonRestartError.cliNotFound
        appState.daemonControlOverride = daemon

        do {
            try await appState.resetLLMData(workspaceDir: dir)
            XCTFail("a failed wipe must reach Settings")
        } catch {
            XCTAssertNotEqual(error as? DaemonRestartError, .cliNotFound, "the wipe's error, not the restart's")
        }

        XCTAssertEqual(daemon.restarts, 1)
    }

    // MARK: - Final review D

    /// A Goals model whose Continue reports a feature change (`features`)
    /// or writes a language, with a ready CLI.
    private func changingGoals(_ spy: GoalsSpy, featuresChanged: Bool, defaults: UserDefaults) -> OnboardingGoalsModel {
        OnboardingGoalsModel(
            defaults: defaults,
            systemLanguage: "English",
            checkAgents: {
                OnboardingAgentCheckResult(
                    statuses: [.claude: .ready, .codex: .notInstalled, .opencode: .notInstalled, .agy: .notInstalled, .copilot: .notInstalled]
                )
            },
            configuredProvider: { "claude" },
            actions: OnboardingGoalsActions(
                initWorkspace: { spy.calls.append("workspace init") },
                setLanguage: { spy.calls.append("language \($0)") },
                applyFeatures: { _ in
                    spy.calls.append("features")
                    return (nil, featuresChanged)
                }
            )
        )
    }

    private func rerunAppState(_ spy: GoalsSpy, featuresChanged: Bool) throws -> (AppState, FakeDaemon) {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open) {
            self.changingGoals(spy, featuresChanged: featuresChanged, defaults: $0)
        }
        appState.databaseManager = dbManager
        let daemon = FakeDaemon()
        daemon.running = true
        appState.daemonControlOverride = daemon
        appState.startOnboarding(enabledFeatureIDs: [], configuredLanguage: "English")
        return (appState, daemon)
    }

    /// A re-run whose only change is a feature: finish restarts once.
    func testRerunWithAFeatureChangeRestartsOnceOnFinish() async throws {
        let (appState, daemon) = try rerunAppState(GoalsSpy(), featuresChanged: true)
        let model = appState.onboardingGoals
        model.selection.goals = [.development]
        await model.prepareGoalsStep(configuredLanguage: nil)
        let submitted = await model.submit(hasSlackAccount: false)
        let route = try XCTUnwrap(submitted)

        await appState.leaveOnboardingStep(.purpose, route: route) {}
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertEqual(daemon.starts, 0)
    }

    /// A re-run whose only change is the language: Cancel restarts once.
    func testRerunWithALanguageChangeRestartsOnceOnCancel() async throws {
        let spy = GoalsSpy()
        let (appState, daemon) = try rerunAppState(spy, featuresChanged: false)
        let model = appState.onboardingGoals
        await model.prepareGoalsStep(configuredLanguage: nil)
        model.language = "Polish"
        _ = await model.submit(hasSlackAccount: true)
        XCTAssertTrue(spy.calls.contains("language Polish"))

        appState.cancelOnboardingRerun()
        await appState.daemonStartChain?.value

        XCTAssertEqual(daemon.restarts, 1)
        XCTAssertEqual(daemon.starts, 0)
    }

    /// The real onRetry (reinitializeAfterOnboarding) after a finish that
    /// opened the database starts no second daemon.
    func testFinishWithTheRealRetryStartsOneDaemon() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)

        await appState.leaveOnboardingStep(
            .purpose, route: OnboardingRoute(goals: [.development]),
            onRetry: appState.reinitializeAfterOnboarding
        )
        await appState.daemonStartChain?.value
        // Had the retry re-run the launch, its daemon (re)start would count too.
        await appState.launchTask?.value
        await appState.ensureDaemonTask?.value

        XCTAssertNil(appState.launchTask, "the open database means no second launch")
        XCTAssertEqual(daemon.starts, 1)
        XCTAssertEqual(daemon.restarts, 0)
        XCTAssertEqual(daemon.stops, 0)
    }

    /// Jira connected in onboarding's own Connect step: finishing raises no
    /// related-features offer (onboarding picked those features).
    func testFinishingAFirstRunThatConnectedJiraOffersNothing() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step"])
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open, featuresRunner: runner)
        appState.needsOnboarding = true
        appState.onboarding.goTo(.connect)
        _ = await appState.openDatabaseForOnboarding()
        try await dbManager.dbPool.write { db in
            _ = try TestDatabase.insertJiraAccount(db)
            _ = try TestDatabase.insertGoogleAccount(db, email: "me@example.com", gmailEnabled: true)
        }
        // No refresh before finish: its own reads must not count as new.

        await appState.leaveOnboardingStep(.connect, route: OnboardingRoute(goals: [.tasksAndJira])) {}
        await appState.daemonStartChain?.value
        await appState.connectedSourcesRefresh?.value
        await appState.featureSuggestionCheck?.value

        XCTAssertEqual(appState.onboarding.currentStep, .complete)
        XCTAssertTrue(appState.featureSuggestion.isEmpty)
    }

    // MARK: - Final verify follow-ups

    /// A feature that is on, but off in a change staged in Settings →
    /// Features: Turn on says so, and keeps only that one offered.
    func testTurnOnNamesAChangeStagedInSettings() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step"])
        let appState = try await appStateOffering(runner)
        appState.daemonControlOverride = FakeDaemon()
        _ = try await runner.run(args: ["features", "enable", "next-step"])
        await appState.featureManager.load()
        appState.featureManager.setPending("next-step", enabled: false)

        await appState.acceptFeatureSuggestion()

        XCTAssertEqual(appState.featureSuggestionError, AppState.featureStagedInSettings)
        XCTAssertEqual(appState.featureSuggestion.map(\.id), ["next-step"], "the one that came on is done")
        XCTAssertEqual(appState.featureManager.pending["next-step"], false, "the staged change is left alone")
    }

    /// The "did not start" banner goes once the status poll sees a daemon.
    func testDaemonStartFailureClearsWhenTheDaemonRuns() async throws {
        let manager = try XCTUnwrap(dbManager)
        let open: @Sendable () throws -> DatabaseManager = { manager }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        daemon.startSucceeds = false
        appState.daemonControlOverride = daemon
        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)
        await appState.leaveOnboardingStep(.purpose, route: OnboardingRoute(goals: [.development])) {}
        await appState.daemonStartChain?.value
        XCTAssertNotNil(appState.daemonStartFailure)

        appState.daemonManager.isRunning = true

        XCTAssertNil(appState.daemonStartFailure)
    }

    func testDaemonStartFailureTextEndsItsSentences() {
        // The banner carries its own Retry: no pointer to Settings.
        XCTAssertEqual(AppState.daemonStartFailureText("exit 1"), "The background sync did not start: exit 1.")
        XCTAssertEqual(AppState.daemonStartFailureText(nil), "The background sync did not start.")
    }

    /// Finishing restarts the related-features baseline by itself: even
    /// with sources read during onboarding left stale, the completion read
    /// is only a baseline.
    func testCompletionResetsTheFeatureOfferBaseline() async throws {
        let runner = LiveFeaturesRunner(disabled: ["stream-digests", "next-step"])
        let appState = AppState.isolated(featuresRunner: runner)
        appState.databaseManager = dbManager
        appState.needsOnboarding = true
        await appState.refreshConnectedSources()
        try await dbManager.dbPool.write { db in _ = try TestDatabase.insertJiraAccount(db) }

        appState.completeOnboarding()
        await appState.connectedSourcesRefresh?.value
        await appState.featureSuggestionCheck?.value

        XCTAssertTrue(appState.featureVisibility.connectedSources.jira)
        XCTAssertTrue(appState.featureSuggestion.isEmpty)
        await appState.stopSidebarCounts()?.value
    }
}

extension AppStateTests {
    /// A tray-only launch has no window: the launch itself reads the provider
    /// catalog (`loadModelCatalogAtLaunch`, called by `initialize()`), so the
    /// capability rows and AGENT-04's tool access never wait for a window.
    func testLaunchReadsTheModelCatalogWithoutAWindow() async throws {
        let appState = AppState.isolated()
        let read = expectation(description: "the launch read the catalog")
        appState.modelCatalogLaunchOverride = { read.fulfill() }
        appState.loadModelCatalogAtLaunch()
        await fulfillment(of: [read])
        XCTAssertTrue(appState.aiModelCatalog === AIModelCatalog.shared, "one catalog for every surface")
    }

}
