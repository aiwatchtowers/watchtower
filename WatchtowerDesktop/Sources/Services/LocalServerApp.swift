import AppKit
import WatchtowerCore

/// Ollama's app, found and opened through macOS: no shell, no permission
/// prompt.
struct LocalServerApp: LocalServerAppProviding {
    static let bundleIdentifier = "com.electron.ollama"
    private static let site = "https://ollama.com/download"

    private var url: URL? { NSWorkspace.shared.urlForApplication(withBundleIdentifier: Self.bundleIdentifier) }

    var isInstalled: Bool { url != nil }

    func open() async -> Bool {
        guard let url else { return false }
        do {
            _ = try await NSWorkspace.shared.openApplication(at: url, configuration: NSWorkspace.OpenConfiguration())
            return true
        } catch {
            let error = error as NSError // its text may hold a path in the home folder
            NSLog("LocalServerApp: opening Ollama failed: %@ %ld", error.domain, error.code)
            return false
        }
    }

    func openSite() {
        if let site = URL(string: Self.site) { NSWorkspace.shared.open(site) }
    }
}
