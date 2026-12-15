import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

/// Settings → System → Database and the Prepare to move sheet (db
/// encryption Stage 2, Task 15; spec §8.1, mockups §4 and §5). Sample values
/// only: the workspace is `acme`, the phrase is the mockups'.
@MainActor
enum DatabaseSettingsShotFixtures {
    private static let size = NSSize(width: 640, height: 0)
    private static let sheetSize = NSSize(width: 420, height: 0)
    private static let created = "2026-12-14T10:00:00Z"
    private static let mac = DatabaseKeyStatus(kind: .mac, createdAt: created)

    static var shots: [DesignShot] {
        let sections: [(String, DatabaseKeyStatus, RecoveryFileState)] = [
            ("mac-no-phrase", mac, .absent),
            ("mac-phrase", mac, .ready(createdAt: created)),
            ("mac-restored", DatabaseKeyStatus(kind: .mac, createdAt: created, restoredAt: "2026-12-15T10:00:00Z"),
             .ready(createdAt: created)),
            ("mac-damaged", mac, .corrupt),
            // Stage 3 mockups 6a and 6b (O16, m8 and m10).
            ("key-unreadable", DatabaseKeyStatus(kind: .mac, failure: .keychain(status: -25293), createdAt: created),
             .absent),
            ("recovery-unreadable", mac, .unreadable),
            ("dev", DatabaseKeyStatus(kind: .dev, createdAt: created), .absent),
            ("plaintext", DatabaseKeyStatus(kind: .plaintext), .absent)
        ]
        let sheets: [(String, PrepareMoveModel.State, Bool)] = [
            ("intro", .intro(replacing: false), false),
            ("intro-replace", .intro(replacing: true), false),
            ("working", .working, false),
            ("phrase", .phrase("K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE"), false),
            ("phrase-copied", .phrase("K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE"), true),
            ("error", .error("Another Watchtower process is changing the database key. Try again in a moment."), false)
        ]
        return sections.map { name, status, recovery in
            DesignShot(name: "settings-database-\(name)", size: size) {
                section(DatabaseSettingsModel(status: status, recovery: recovery,
                                              locale: Locale(identifier: "en_US"), timeZone: .gmt))
            }
        } + sheets.map { name, state, copied in
            DesignShot(name: "settings-database-prepare-\(name)", size: sheetSize) {
                AnyView(
                    PrepareMoveSheetContent(state: state, showsCopied: copied,
                                            onCancel: {}, onCreate: {}, onCopy: {}, onDone: {})
                        .background(Surface.window)
                )
            }
        } + [
            // Stage 3 mockups 6c (O16, m9): the command cannot run (a sample reason).
            DesignShot(name: "prepare-sheet-cli-error", size: sheetSize) {
                AnyView(
                    PrepareMoveSheetContent(
                        state: .error(DatabaseKeyCopy.recoveryCLIFailed(reason: "The file couldn't be opened.")),
                        showsCopied: false, onCancel: {}, onCreate: {}, onCopy: {}, onDone: {}
                    )
                    .background(Surface.window)
                )
            },
            DesignShot(name: "settings-database-loading", size: size) {
                AnyView(Form {
                    Section(DatabaseKeyCopy.settingsSectionTitle) { DatabaseSettingsStatusRow(model: nil, loaded: false) }
                }
                .formStyle(.grouped)
                .detailBackground())
            },
            DesignShot(name: "settings-database-forget-confirm", size: NSSize(width: 420, height: 0)) {
                AnyView(ForgetConfirmMock().padding(Spacing.page).frame(maxWidth: .infinity).detailBackground())
            }
        ]
    }

    /// The section between Workspace and AI, as in System.
    private static func section(_ model: DatabaseSettingsModel) -> AnyView {
        AnyView(Form {
            Section("Workspace") {
                LabeledContent("Active Workspace") { Text("acme").foregroundStyle(.secondary) }
            }
            Section(DatabaseKeyCopy.settingsSectionTitle) {
                DatabaseSettingsStatusRow(model: model, loaded: true)
                DatabaseSettingsDetailRows(model: model, onForget: {}, onPrepare: {})
            }
            Section("AI") {
                LabeledContent("Provider") { Text("Claude").foregroundStyle(.secondary) }
            }
        }
        .formStyle(.grouped)
        .detailBackground())
    }
}

/// The Forget confirm drawn as the alert's content (a system alert does not
/// render in a shot), with the production words.
private struct ForgetConfirmMock: View {
    var body: some View {
        VStack(spacing: Spacing.medium) {
            VStack(spacing: Spacing.small) {
                Text(DatabaseKeyCopy.forgetConfirmTitle).font(.headline)
                Text(DatabaseKeyCopy.forgetConfirmMessage).font(.callout).foregroundStyle(.secondary)
            }
            .multilineTextAlignment(.center)
            .fixedSize(horizontal: false, vertical: true)
            HStack(spacing: Spacing.regular) {
                Button(DatabaseKeyCopy.forgetConfirmButton) {}.buttonStyle(.kitDestructive)
                Button(DatabaseKeyCopy.cancelButton) {}.buttonStyle(.kitPrimary)
            }
        }
        .padding(Spacing.page)
        .frame(width: 300)
        .background(Surface.window, in: RoundedRectangle(cornerRadius: Radius.row))
        .card(fill: nil)
    }
}
