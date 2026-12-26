/// The key screen's and the Start fresh confirm's text, copied from spec
/// §8.1 (canonical: where another source differs, §8.1 wins), the Enter
/// recovery phrase sheet's, Settings → System → Database's, its Forget
/// confirm's, the Prepare to move sheet's and the Home card's.
package enum DatabaseKeyCopy {
    // MARK: - Key screen titles

    /// `.keyMissing`, `.wrongKey`, `.damaged`.
    package static let keyLostTitle = "Watchtower can't unlock its database on this Mac."
    /// `.notThisBuild`: the spec §5.4 sentence, in place of the title (Go's
    /// `dbkey.ErrNoEntitlement`).
    package static let notThisBuildTitle = "This database is locked to the signed Watchtower app on this Mac. "
        + "Use the installed app, or point this build at its own workspace."
    /// `.locked`.
    package static let lockedTitle = "Watchtower's database key is not available yet."
    /// `.keychain`, `.sidecarCorrupt`.
    package static let unreadableTitle = "Watchtower couldn't read its database key."
    /// `.keyFileExposed`: the CLI's whole sentence (Go's
    /// `dbkey.ErrKeyFileExposed`).
    package static let keyFileExposedTitle = "Watchtower won't use its key file (dbkey.dev), because other users of "
        + "this computer can read or replace it. Run chmod 600 on the file in the workspace folder, then try again. "
        + "If that does not help, the disk keeps no file permissions: move the workspace folder to one that does."

    /// `.keychain`'s secondary text.
    package static func osStatusLine(_ status: Int32) -> String {
        "OSStatus \(status)"
    }

    // MARK: - Key screen bodies (key lost)

    /// No recovery file.
    package static let noRecoveryFileBody = "The key that opens it stays on the Mac that created it, and this folder has "
        + "no recovery file. If your old Mac still works, open Watchtower there, choose Settings → System → "
        + "Database → Prepare to move to a new Mac… and save the recovery file. Bring it to this Mac and "
        + "choose it here. Otherwise, start fresh."
    /// A recovery file that matches the sidecar's key id (spec §8).
    package static let recoveryFileReadyBody = "The key that opens it stays on the Mac that created it. "
        + "Enter the recovery phrase you made on your old Mac."
    /// A damaged recovery file.
    package static let recoveryFileDamagedBody = "This folder's recovery file is damaged and can't be used. "
        + "If your old Mac still works, save its recovery file there and choose it here. Otherwise, start fresh."
    /// A recovery file from another database.
    package static let recoveryFileOtherDatabaseBody = "This folder's recovery file belongs to a different "
        + "Watchtower database. If your old Mac still works, save its recovery file there and choose it here. "
        + "Otherwise, start fresh."
    /// `.wrongKey`: a key loads but does not open the file, so a phrase or a
    /// copied recovery file cannot help (Go's `ErrWrongKey` sentence).
    package static let wrongKeyBody = "The key on this Mac doesn't open this database, and a recovery phrase "
        + "can't help. Start fresh, or send a report with Report a Problem… so we can look into it."
    /// `.damaged`: the file cannot be the key's database (spec §8.1 Stage 3
    /// additions, O15; Go's `damaged` sentence).
    package static let damagedBody = "This database file is damaged and can't be opened. Start fresh, or send "
        + "a report with Report a Problem… so we can look into it."

    // MARK: - Key screen buttons

    package static let enterRecoveryPhraseButton = "Enter recovery phrase…"
    package static let chooseRecoveryFileButton = "Choose recovery file…"
    package static let startFreshButton = "Start fresh"
    package static let checkAgainButton = "Check Again"
    package static let tryAgainButton = "Try Again"
    package static let reportProblemButton = "Report a Problem…"
    package static let quitButton = "Quit"

    // MARK: - Save and choose the recovery file

    package static let saveRecoveryFileButton = "Save Recovery File…"
    package static let chosenFileNotRecovery = "This isn't a Watchtower recovery file, or it's damaged."
    package static let chosenFileOtherDatabase = "This recovery file belongs to a different Watchtower database."
    package static func recoveryFileNotRead(reason: String) -> String {
        "Watchtower couldn't read the recovery file: \(reason)"
    }
    package static func recoveryFileNotSaved(reason: String) -> String {
        "Watchtower couldn't save the recovery file: \(reason)"
    }

    // MARK: - Start fresh confirm

    package static let startFreshConfirmTitle = "Start fresh?"
    package static let startFreshConfirmMessage = "Your current database is kept as an unreadable file and "
        + "Watchtower starts empty. Accounts need to be connected again."
    /// Destructive; Cancel is the default, so one Enter never sets the
    /// database aside.
    package static let startFreshConfirmButton = "Start Fresh"
    package static let cancelButton = "Cancel"

    // MARK: - Enter recovery phrase sheet

    package static let recoverySheetTitle = "Enter your recovery phrase"
    package static let recoveryPhraseHint = "24 letters and digits, in six groups of four"
    package static let unlockButton = "Unlock"
    /// The working state's line, beside its spinner.
    package static let unlockingLine = "Unlocking…"
    package static let unlockedTitle = "Unlocked"
    package static let unlockedBody = "Your accounts keep working. Pair your iPhone again in Settings → Mobile. "
        + "Your recovery phrase still works with copies of this folder: once you've moved, make a new one or "
        + "forget it in Settings → System → Database."
    package static let continueButton = "Continue"

    // MARK: - Settings → System → Database

    package static let settingsSectionTitle = "Database"
    package static let statusMac = "Encrypted · the key stays on this Mac"
    package static let statusDev = "Encrypted with a development key (not bound to this Mac). "
        + "Migration Assistant carries it as it is."
    package static let statusPlaintext = "Not encrypted yet. Migration Assistant carries it as it is."
    package static let recoveryNotSetUp = "Recovery phrase: not set up"
    package static func recoverySetUp(on date: String) -> String {
        "Recovery phrase: set up on \(date)"
    }
    package static let recoveryDamaged = "Recovery phrase: damaged — make a new one"
    package static let recoveryOtherDatabase = "Recovery phrase: belongs to another database — make a new one"
    /// A recovery file that exists but cannot be read (O16, m10).
    package static let recoveryUnreadable = "Recovery phrase: couldn't read the recovery file"
    package static func restoredOn(_ date: String) -> String {
        "Restored on this Mac on \(date)"
    }
    package static let prepareButton = "Prepare to move to a new Mac…"
    package static let forgetButton = "Forget Recovery Phrase…"

    // MARK: - Forget confirm

    package static let forgetConfirmTitle = "Forget the recovery phrase?"
    package static let forgetConfirmMessage = "The recovery file is deleted from this Mac. "
        + "Copies of your Watchtower folder made earlier still open with the old phrase."
    /// Destructive; Cancel is the default.
    package static let forgetConfirmButton = "Forget"

    // MARK: - Prepare to move sheet

    /// The sheet's title in every state.
    package static let prepareTitle = "Prepare to move to a new Mac"
    package static let prepareIntro = "Use Migration Assistant to move from this Mac to the new one: it carries "
        + "your Watchtower data and your account sign-ins. Your database stays locked to this Mac until you "
        + "enter a recovery phrase on the new one. Keep the phrase somewhere safe even if you're not moving: "
        + "it also opens a copy of your folder if this Mac stops working. Move Mac to Mac: Time Machine "
        + "backups don't include Watchtower's data. Your iPhone needs to be paired again after the move."
    /// Secondary text under the intro.
    package static let prepareWarning = "Anyone with this phrase and a copy of your Watchtower folder can "
        + "read your data."
    /// With a recovery file present.
    package static let prepareReplaces = "This replaces your current recovery phrase; the old one stops "
        + "working with this Mac's file."
    package static let createPhraseButton = "Create Recovery Phrase"
    package static let replacePhraseButton = "Replace Recovery Phrase"
    package static let phraseNote = "Write it down or save it in your password manager. "
        + "Watchtower can't show it again."
    /// Under the phrase: the phrase alone opens nothing.
    package static let phraseFileNote = "The new Mac needs this phrase and the recovery file. Migration "
        + "Assistant carries the file. Moving another way? Save it, and keep it apart from the phrase."
    package static let copyButton = "Copy"
    /// Copy's label for two seconds after a copy.
    package static let copiedButton = "Copied"
    package static let doneButton = "Done"
    package static let closeButton = "Close"
    /// The Prepare sheet's and the Forget confirm's sentence when no
    /// `watchtower` binary is found (not in §8.1: a launch failure, shown
    /// like the CLI's own sentences).
    package static let recoveryCLINotFound = "Watchtower couldn't run its watchtower command: it was not found."
    /// The Prepare sheet's and the Forget confirm's sentence when the
    /// recovery command cannot run (O16, m9): the system's reason, its own
    /// closing period dropped, in one sentence.
    package static func recoveryCLIFailed(reason: String) -> String {
        var reason = reason.trimmingCharacters(in: .whitespacesAndNewlines)
        if reason.hasSuffix(".") { reason.removeLast() }
        return "Watchtower couldn't run its watchtower command: \(reason)."
    }

    // MARK: - Home card

    package static let homeCardText = "Your Watchtower data is locked to this Mac. "
        + "Create a recovery phrase so you can move it to a new Mac."
    package static let homeCardCreateButton = "Create Recovery Phrase…"
    package static let homeCardNotNowButton = "Not Now"
}
