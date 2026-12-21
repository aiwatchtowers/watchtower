import AppKit
import DesignKit
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The one-time encryption at launch (db encryption Stage 3, spec §6.5;
/// mockups `docs/design/mockups/db-encryption-stage3/index.html` §1–§5):
/// the splash, the notices and the done notice in the detail header's slot,
/// the key screen's R9 variants with Restore Unencrypted Copy…, and its
/// damaged variant (O15). Sample values only.
@MainActor
enum DatabaseEncryptionShotFixtures {
    private static let splashSize = NSSize(width: 900, height: 560)
    private static let noticeSize = NSSize(width: 900, height: 200)
    private static let keySize = NSSize(width: 900, height: 560)

    static var shots: [DesignShot] {
        splashShots + noticeShots + doneShots + keyScreenShots
    }

    // MARK: - Splash (§1)

    private static var splashShots: [DesignShot] {
        [("launch-encrypting", 4, false), ("launch-encrypting-skip", 16, true)].map { name, elapsed, canSkip in
            DesignShot(name: name, size: splashSize) {
                AnyView(SplashContent(progress: SplashProgress(
                    line: DatabaseEncryptionCopy.progressLine(bytes: 1_400_000_000, elapsedSeconds: elapsed),
                    subtitle: DatabaseEncryptionCopy.subtitle,
                    canSkip: canSkip
                )) {})
            }
        }
    }

    // MARK: - Notices (§2)

    private static var noticeShots: [DesignShot] {
        let notices: [(String, String)] = [
            ("disk", DatabaseEncryptionCopy.diskNotice(needs: 2_800_000_000, available: 1_100_000_000)),
            ("in-use", DatabaseEncryptionCopy.inUseNotice),
            ("failed", DatabaseEncryptionCopy.failedNotice),
            ("gave-up", DatabaseEncryptionCopy.gaveUpNotice),
            ("unsupported-fs", DatabaseEncryptionCopy.unsupportedNotice)
        ]
        return notices.map { name, text in
            DesignShot(name: "encrypt-notice-\(name)", size: noticeSize) {
                AnyView(VStack(spacing: 0) {
                    DatabaseCompactionNoticeView(text: text) {}
                    Spacer(minLength: 0)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
                .detailBackground())
            }
        }
    }

    // MARK: - The done notice (§3)

    private static let doneCopies = [
        PlaintextCopy(name: "watchtower.db.bak-1", bytes: 600_000_000),
        PlaintextCopy(name: "watchtower.db.old", bytes: 300_000_000)
    ]
    private static let refusal = "watchtower.db.old is not a plaintext copy of the database any more; nothing was deleted."

    private static var doneShots: [DesignShot] {
        [
            DesignShot(name: "encrypt-done", size: noticeSize) { doneSlot(copies: []) },
            DesignShot(name: "encrypt-done-copies", size: noticeSize) { doneSlot(copies: doneCopies) },
            DesignShot(name: "encrypt-done-copies-confirm", size: NSSize(width: 900, height: 380)) {
                AnyView(doneSlot(copies: doneCopies).overlay { deleteConfirm })
            },
            DesignShot(name: "encrypt-done-copies-refused", size: noticeSize) {
                doneSlot(copies: doneCopies, deleteError: refusal)
            },
            // ask #1303: the list did not run at a relaunch.
            DesignShot(name: "encrypt-done-list-failed", size: noticeSize) {
                doneSlot(copies: [], listFailed: true)
            }
        ]
    }

    private static func doneSlot(copies: [PlaintextCopy], deleteError: String? = nil, listFailed: Bool = false) -> AnyView {
        let sidecar = DatabaseKeySidecar(format: 1, keyID: "k1", kind: .mac, createdAt: "2026-12-14T10:00:00Z", restoredAt: nil)
        let notice = EncryptionDoneNotice.make(
            pendingKeyID: "k1", sidecar: sidecar, copies: copies, deleteError: deleteError, listFailed: listFailed
        )
        return AnyView(VStack(spacing: 0) {
            if let notice { EncryptionDoneNoticeView(notice: notice, copiesCount: copies.count) }
            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .detailBackground())
    }

    /// The delete's confirm, drawn from the notice's data (an alert does not
    /// render off screen): Delete destructive, Cancel the default.
    private static var deleteConfirm: some View {
        let confirm = EncryptionDoneNotice.deleteConfirm(count: doneCopies.count)
        return alertCard(title: confirm.title, message: confirm.message) {
            Button(confirm.confirmTitle) {}
                .buttonStyle(.kitDestructive)
                .frame(maxWidth: .infinity)
            Button(confirm.cancelTitle) {}
                .buttonStyle(.kitPrimary)
                .frame(maxWidth: .infinity)
        }
    }

    // MARK: - The key screen (§4, §4b)

    private static var keyScreenShots: [DesignShot] {
        let offered = DatabaseKeyFailure.encryptionUnfinished(swapped: true, restoreOffered: true)
        return [
            DesignShot(name: "key-screen-unfinished-sidecar", size: keySize) {
                screen(.encryptionUnfinished(swapped: false))
            },
            DesignShot(name: "key-screen-swapped-transient", size: keySize) {
                screen(.encryptionUnfinished(swapped: true))
            },
            DesignShot(name: "key-screen-swapped-restore", size: keySize) {
                screen(offered)
            },
            DesignShot(name: "key-screen-restore-confirm", size: keySize) {
                AnyView(screen(offered).overlay { restoreConfirm })
            },
            DesignShot(name: "key-screen-restoring", size: keySize) {
                screen(offered, restore: center(phase: .restoring))
            },
            DesignShot(name: "key-screen-restore-damaged", size: keySize) {
                screen(offered, restore: center(errorLine: "The unencrypted copy is damaged and can't be restored. "
                    + "Send a report with Report a Problem… so we can look into it."))
            },
            DesignShot(name: "key-screen-restore-key-unavailable", size: keySize) {
                screen(offered, restore: center(
                    errorLine: "Watchtower can't read its database key right now. Unlock this Mac and try again."
                ))
            },
            // O15 (mockup §5): a damaged database, not a wrong key.
            DesignShot(name: "key-screen-damaged", size: keySize) {
                screen(.damaged)
            }
        ]
    }

    private static func screen(_ failure: DatabaseKeyFailure, restore: DatabaseRestoreCenter? = nil) -> AnyView {
        AnyView(
            DatabaseKeyView(
                model: DatabaseKeyScreenModel(failure: failure),
                isWorking: false, startFreshError: nil, restore: restore ?? center()
            ) { _ in }
            .detailBackground()
        )
    }

    private static func center(phase: DatabaseRestoreCenter.Phase = .idle, errorLine: String? = nil) -> DatabaseRestoreCenter {
        DatabaseRestoreCenter(cli: ShotRestoreCLI(), log: { _ in }, phase: phase, errorLine: errorLine)
    }

    /// The confirm alert, drawn over the screen from the model's data (an
    /// alert does not render off screen): Restore, and Cancel as the default.
    private static var restoreConfirm: some View {
        let confirm = DatabaseKeyScreenModel.restoreConfirm
        return alertCard(title: confirm.title, message: confirm.message) {
            Button(confirm.confirmTitle) {}
                .buttonStyle(.kitSecondary)
                .frame(maxWidth: .infinity)
            Button(confirm.cancelTitle) {}
                .buttonStyle(.kitPrimary)
                .frame(maxWidth: .infinity)
        }
    }

    /// A macOS alert drawn as a view: the app icon, the title, the message
    /// and the buttons stacked.
    private static func alertCard(
        title: String,
        message: String,
        @ViewBuilder buttons: () -> some View
    ) -> some View {
        ZStack {
            Color.black.opacity(0.18)
            VStack(spacing: Spacing.medium) {
                Image(nsImage: NSImage(named: NSImage.applicationIconName) ?? NSImage())
                    .resizable()
                    .frame(width: 48, height: 48)
                Text(title).font(.headline)
                Text(message)
                    .font(.callout)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
                VStack(spacing: Spacing.compact, content: buttons)
            }
            .padding(Spacing.page)
            .frame(width: 280)
            .background(Surface.detail, in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
            .shadow(color: .black.opacity(0.3), radius: 20, y: 6)
        }
    }
}

/// The shots never run the restore.
private struct ShotRestoreCLI: DatabaseRestoreCLI {
    struct NotInShots: Error {}

    func restorePlaintext() async throws -> RestoreAnswer {
        throw NotInShots()
    }
}
