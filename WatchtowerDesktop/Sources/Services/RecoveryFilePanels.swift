import AppKit
import WatchtowerCore

/// The system panels for `dbkey.recovery`: Save Recovery File… on the old
/// Mac, Choose recovery file… on the new one. The panel is the owner's
/// consent to touch that one file, so neither raises a privacy prompt.
@MainActor
enum RecoveryFilePanels {
    static func save() -> URL? {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = DatabaseRecoveryFile.fileName
        panel.canCreateDirectories = true
        return panel.runModal() == .OK ? panel.url : nil
    }

    /// Any file: AirDrop or a browser may have renamed it, so its content is
    /// checked, not its name.
    static func choose() -> URL? {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        return panel.runModal() == .OK ? panel.url : nil
    }
}
