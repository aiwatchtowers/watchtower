/// The key screen's and the Start fresh confirm's text, copied from spec
/// §8.1 (canonical: where another source differs, §8.1 wins), and the Enter
/// recovery phrase sheet's. Settings → System → Database, the Prepare sheet
/// and the Home card bring their own text with their screens.
package enum DatabaseKeyCopy {
    // MARK: - Key screen titles

    /// `.keyMissing`, `.wrongKey`.
    package static let keyLostTitle = "Watchtower can't unlock its database on this Mac."
    /// `.notThisBuild`: the spec §5.4 sentence, in place of the title (Go's
    /// `dbkey.ErrNoEntitlement`).
    package static let notThisBuildTitle = "This database is locked to the signed Watchtower app on this Mac. "
        + "Use the installed app, or point this build at its own workspace."
    /// `.locked`.
    package static let lockedTitle = "Watchtower's database key is not available yet."
    /// `.keychain`, `.sidecarCorrupt`.
    package static let unreadableTitle = "Watchtower couldn't read its database key."

    /// `.keychain`'s secondary text.
    package static func osStatusLine(_ status: Int32) -> String {
        "OSStatus \(status)"
    }

    // MARK: - Key screen bodies (key lost)

    /// No recovery file.
    package static let noRecoveryFileBody = "The key that opens it stays on the Mac that created it, and this folder has "
        + "no recovery file. If your old Mac still works, open Watchtower there, choose Settings → System → "
        + "Database → Prepare to move to a new Mac…, then move again or copy its dbkey.recovery into this "
        + "workspace folder and choose Check Again. Otherwise, start fresh."
    /// A recovery file that matches the sidecar's key id (spec §8).
    package static let recoveryFileReadyBody = "The key that opens it stays on the Mac that created it. "
        + "Enter the recovery phrase you made on your old Mac."
    /// A damaged recovery file.
    package static let recoveryFileDamagedBody = "This folder's recovery file is damaged and can't be used. "
        + "If your old Mac still works, make a new recovery phrase there and move again. Otherwise, start fresh."
    /// A recovery file from another database.
    package static let recoveryFileOtherDatabaseBody = "This folder's recovery file belongs to a different "
        + "Watchtower database. If your old Mac still works, make a new recovery phrase there and move again. "
        + "Otherwise, start fresh."

    // MARK: - Key screen buttons

    package static let enterRecoveryPhraseButton = "Enter recovery phrase…"
    package static let startFreshButton = "Start fresh"
    package static let checkAgainButton = "Check Again"
    package static let tryAgainButton = "Try Again"
    package static let reportProblemButton = "Report a Problem…"
    package static let quitButton = "Quit"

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
}
