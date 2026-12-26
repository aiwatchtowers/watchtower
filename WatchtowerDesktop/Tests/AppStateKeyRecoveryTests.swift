import Foundation
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The key screen's recovery path (spec §5.8, §8): the recovery file picks the
/// variant, Enter recovery phrase opens the sheet whose model lives in
/// AppState, a re-read code re-reads the file, and Continue reopens the
/// database. A fake file read and a fake CLI; nothing spawns a process.
@MainActor
final class AppStateKeyRecoveryTests: XCTestCase {
    private var dbManager: DatabaseManager?
    private var dbPath: String?

    override func setUpWithError() throws {
        try super.setUpWithError()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        await AppState.stopIsolatedSidebarCounts()
        if let dbPath { TestDatabase.cleanup(path: dbPath) }
    }

    private static let ready = RecoveryFileState.ready(createdAt: "2026-12-12T10:00:00Z")
    private static let phrase = "AUHV-H5QP-4E3D-6A3Q-SFMN-KP7N"

    private final class FakeCLI: RecoveryCLI, @unchecked Sendable {
        var answers: [Result<RecoveryUnlockAnswer, RecoveryCLIError>]
        private(set) var phrases: [String] = []

        init(_ answers: [Result<RecoveryUnlockAnswer, RecoveryCLIError>]) { self.answers = answers }

        func create() async throws -> RecoveryCreateAnswer { throw RecoveryCLIError.launch("unused") }
        func forget() async throws -> RecoveryForgetAnswer { throw RecoveryCLIError.launch("unused") }
        func unlock(phrase: String) async throws -> RecoveryUnlockAnswer {
            phrases.append(phrase)
            return try answers.removeFirst().get()
        }
    }

    /// Opens with a lost key, the file reads returning `files` in turn.
    private func keyScreen(
        _ opens: KeyOpenScript, files: [RecoveryFileState], cli: FakeCLI? = nil
    ) async -> (AppState, () -> Int) {
        let open: @Sendable () throws -> DatabaseManager = { try opens.open() }
        let appState = AppState.isolated(openDatabase: open)
        var files = files
        var reads = 0
        appState.databaseKeyRecovery.readFile = {
            reads += 1
            return files.count > 1 ? files.removeFirst() : files[0]
        }
        if let cli { appState.databaseKeyRecovery.cli = { cli } }
        appState.onboarding.goTo(.complete)
        await appState.openDatabaseAndStartDaemon()
        return (appState, { reads })
    }

    private func screen(_ appState: AppState) -> NavigationRoot.Screen {
        NavigationRoot.screen(
            isLoading: appState.isLoading, ambiguousWorkspaces: appState.ambiguousWorkspaces,
            databaseKeyFailure: appState.databaseKeyFailure, needsOnboarding: appState.needsOnboarding
        )
    }

    func testTheScreenReadsTheFileAndOffersThePhrase() async {
        let (appState, reads) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready]
        )
        XCTAssertEqual(reads(), 1)
        XCTAssertEqual(appState.databaseKeyScreenModel?.defaultAction, .enterRecoveryPhrase)

        // Check Again reads it again: a file removed meanwhile changes the variant.
        appState.databaseKeyRecovery.readFile = { .absent }
        await appState.retryDatabaseKeyOpen()
        XCTAssertEqual(appState.databaseKeyScreenModel?.defaultAction, .chooseRecoveryFile)
        XCTAssertFalse(appState.databaseKeyScreenModel?.actions.contains(.enterRecoveryPhrase) ?? true)
    }

    /// Choose recovery file…: the picked file goes to the workspace and its
    /// phrase is asked for right away.
    func testAChosenFileOpensThePhraseSheet() async {
        let (appState, _) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [.absent, Self.ready], cli: FakeCLI([])
        )
        let picked = URL(fileURLWithPath: "/tmp/dbkey 2.recovery")
        var installed: [URL] = []
        appState.databaseKeyRecovery.pickFile = { picked }
        appState.databaseKeyRecovery.installFile = { installed.append($0) }
        appState.chooseRecoveryFile()
        XCTAssertEqual(installed, [picked])
        XCTAssertNotNil(appState.databaseKeyRecovery.unlock)
        XCTAssertNil(appState.databaseKeyRecovery.chooseFileError)
    }

    /// A refused file keeps the screen and says why; Cancel changes nothing.
    func testARefusedOrCancelledFileKeepsTheScreen() async {
        let (appState, reads) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [.absent]
        )
        appState.databaseKeyRecovery.pickFile = { URL(fileURLWithPath: "/tmp/other") }
        appState.databaseKeyRecovery.installFile = { _ in throw DatabaseRecoveryFile.TransferError.otherDatabase }
        appState.chooseRecoveryFile()
        XCTAssertEqual(appState.databaseKeyRecovery.chooseFileError, DatabaseKeyCopy.chosenFileOtherDatabase)
        XCTAssertNil(appState.databaseKeyRecovery.unlock)

        appState.databaseKeyRecovery.pickFile = { nil }
        appState.databaseKeyRecovery.installFile = { _ in XCTFail("cancelled") }
        appState.chooseRecoveryFile()
        XCTAssertEqual(reads(), 1, "the file is read again only after an install")
    }

    /// The sheet opens only for a missing key with a ready file.
    func testTheSheetNeedsAMissingKeyAndAReadyFile() async {
        let (wrong, _) = await keyScreen(KeyOpenScript([.failure(DatabaseKeyFailure.wrongKey)]), files: [Self.ready])
        wrong.openRecoveryUnlock()
        XCTAssertNil(wrong.databaseKeyRecovery.unlock, "a wrong key is not helped by the phrase")

        let (corrupt, _) = await keyScreen(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [.corrupt])
        corrupt.openRecoveryUnlock()
        XCTAssertNil(corrupt.databaseKeyRecovery.unlock)

        let (ready, _) = await keyScreen(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready])
        ready.openRecoveryUnlock()
        XCTAssertNotNil(ready.databaseKeyRecovery.unlock)
    }

    /// Unlock → Done → Continue: the reopen runs the launch's open, whose
    /// success clears the failure and leaves the key screen.
    func testContinueReopensTheDatabase() async throws {
        let manager = try XCTUnwrap(dbManager)
        let opens = KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing), .success(manager)])
        let cli = FakeCLI([.success(RecoveryUnlockAnswer(ok: true, alreadyUnlocked: false))])
        let (appState, _) = await keyScreen(opens, files: [Self.ready], cli: cli)
        var discards = 0
        appState.databaseKeyRecovery.discardReplacedFiles = { discards += 1 }
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)

        model.edit(Self.phrase)
        await model.unlock()
        XCTAssertEqual(model.phase, .done)
        XCTAssertEqual(cli.phrases, ["AUHVH5QP4E3D6A3QSFMNKP7N"])
        XCTAssertEqual(appState.databaseKeyFailure, .keyMissing, "Done waits for Continue")

        model.continueAfterUnlock()
        XCTAssertNil(appState.databaseKeyRecovery.unlock, "the sheet closes")
        await appState.databaseKeyRecovery.reopen?.value
        XCTAssertEqual(discards, 1, "an unlock ends the replaced files")
        XCTAssertEqual(opens.count, 2)
        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertNotNil(appState.databaseManager)
        XCTAssertEqual(screen(appState), .main)
        await appState.daemonStartChain?.value
    }

    /// The model lives in AppState: an unlock started survives the view
    /// going away (the sheet's view is rebuilt from the same model).
    func testTheUnlockSurvivesTheView() async throws {
        let cli = FakeCLI([.failure(.answer(RecoveryErrorAnswer(error: .wrongPhrase, message: "Check it.")))])
        let (appState, _) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready], cli: cli
        )
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)
        model.edit(Self.phrase)
        await model.unlock()
        XCTAssertTrue(appState.databaseKeyRecovery.unlock === model)
        XCTAssertEqual(appState.databaseKeyRecovery.unlock?.errorLine, "Check it.")
        XCTAssertEqual(appState.databaseKeyRecovery.unlock?.text, Self.phrase)
    }

    /// other_key closes the sheet and the screen re-reads its variant.
    func testRereadCodeRereadsTheFile() async throws {
        let cli = FakeCLI([.failure(.answer(RecoveryErrorAnswer(error: .otherKey, message: "Another database.")))])
        let (appState, reads) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready, .otherKey], cli: cli
        )
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)
        model.edit(Self.phrase)
        await model.unlock()

        XCTAssertNil(appState.databaseKeyRecovery.unlock)
        XCTAssertEqual(reads(), 2)
        XCTAssertEqual(appState.databaseKeyRecovery.file, .otherKey)
        XCTAssertEqual(appState.databaseKeyScreenModel?.body, DatabaseKeyCopy.recoveryFileOtherDatabaseBody)
        XCTAssertEqual(appState.databaseKeyFailure, .keyMissing)
    }

    /// I1: Go answers `other_key` also when the key id matches but the key
    /// opens nothing (or there is no sidecar), so the header still reads
    /// ready. The CLI's verdict wins: the screen shows the other-database
    /// variant, never the same Enter recovery phrase again with no word of
    /// why, and the phrase is cleared.
    func testOtherKeyOverAFileThatStillReadsReadyShowsTheVerdict() async throws {
        let cli = FakeCLI([.failure(.answer(RecoveryErrorAnswer(
            error: .otherKey, message: "The recovery file belongs to a different Watchtower database."
        )))])
        let (appState, reads) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready], cli: cli
        )
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)
        model.edit(Self.phrase)
        await model.unlock()

        XCTAssertEqual(reads(), 2, "the file was read again")
        XCTAssertNil(appState.databaseKeyRecovery.unlock)
        XCTAssertEqual(model.text, "", "the phrase is cleared")
        XCTAssertEqual(appState.databaseKeyRecovery.file, .otherKey)
        let screen = try XCTUnwrap(appState.databaseKeyScreenModel)
        XCTAssertEqual(screen.body, DatabaseKeyCopy.recoveryFileOtherDatabaseBody)
        XCTAssertFalse(screen.actions.contains(.enterRecoveryPhrase), "no loop back into the sheet")
        XCTAssertEqual(screen.defaultAction, .chooseRecoveryFile)
        appState.openRecoveryUnlock()
        XCTAssertNil(appState.databaseKeyRecovery.unlock, "Enter recovery phrase is off")
    }

    /// `wrong_key` from the unlock (the key changed after the screen
    /// opened): the sheet closes and the screen shows the wrong-key variant,
    /// with no way back into the sheet.
    func testWrongKeyAnswerShowsTheWrongKeyVariant() async throws {
        let cli = FakeCLI([.failure(.answer(RecoveryErrorAnswer(error: .wrongKey, message: "No phrase helps.")))])
        let (appState, _) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready], cli: cli
        )
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)
        model.edit(Self.phrase)
        await model.unlock()

        XCTAssertNil(appState.databaseKeyRecovery.unlock)
        XCTAssertEqual(model.text, "", "the phrase is cleared")
        XCTAssertEqual(appState.databaseKeyFailure, .wrongKey)
        let screen = try XCTUnwrap(appState.databaseKeyScreenModel)
        XCTAssertEqual(screen.body, DatabaseKeyCopy.wrongKeyBody)
        XCTAssertEqual(screen.actions, [.startFresh, .reportProblem, .quit])
        appState.openRecoveryUnlock()
        XCTAssertNil(appState.databaseKeyRecovery.unlock, "Enter recovery phrase is off")
    }

    /// A re-read that finds the file changed (removed meanwhile) shows what
    /// is there now, not the CLI's verdict.
    func testRereadThatFindsAChangedFileShowsIt() async throws {
        let cli = FakeCLI([.failure(.answer(RecoveryErrorAnswer(error: .otherKey, message: "Another database.")))])
        let (appState, _) = await keyScreen(
            KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready, .absent], cli: cli
        )
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)
        model.edit(Self.phrase)
        await model.unlock()
        XCTAssertEqual(appState.databaseKeyRecovery.file, .absent)
    }

    func testDismissalClearsThePhrase() async throws {
        let (appState, _) = await keyScreen(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready])
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)
        model.edit(Self.phrase)
        appState.dismissRecoveryUnlock()
        XCTAssertNil(appState.databaseKeyRecovery.unlock)
        XCTAssertEqual(model.text, "")
    }

    /// No CLI found: the sheet still opens and Unlock says why.
    func testNoCLIStaysInTheSheetWithASentence() async throws {
        let (appState, _) = await keyScreen(KeyOpenScript([.failure(DatabaseKeyFailure.keyMissing)]), files: [Self.ready])
        appState.openRecoveryUnlock()
        let model = try XCTUnwrap(appState.databaseKeyRecovery.unlock)
        model.edit(Self.phrase)
        await model.unlock()
        XCTAssertEqual(model.phase, .entry)
        XCTAssertEqual(model.errorLine, "Watchtower couldn't unlock: the watchtower command was not found.")
    }
}
