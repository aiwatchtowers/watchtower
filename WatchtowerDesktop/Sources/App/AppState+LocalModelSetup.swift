import Foundation
import WatchtowerCore

extension AppState {
    /// The setup of a local model, over the same config.yaml as the settings
    /// section, which shows a saved model at once.
    func makeLocalModelSetup(
        makeRunner: @escaping @Sendable () -> any CLIRunnerProtocol = { ProcessCLIRunner.makeDefault() ?? UnresolvedCLIRunner() }
    ) -> LocalModelSetup {
        let configPath = { [sharedConfig] in sharedConfig.connectionConfigPath }
        let onSaved: () -> Void = { [weak self] in
            self?.sharedConfig.reloadLocalServer()
            self?.reloadLocalOnly()
            Task { await self?.localOnlySettings.refresh() }
        }
        return LocalModelSetup(
            makeRunner: makeRunner,
            configPath: configPath,
            puller: LocalModelPullStreamer(binaryPath: { ProcessCLIRunner.makeDefault()?.binaryPath }, configPath: configPath),
            serverApp: LocalServerApp(),
            onSaved: onSaved
        )
    }

    /// Shows a download that the last run left. Never under XCTest: it would
    /// ask this Mac's own CLI.
    func readLocalModelSetup() {
        guard ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] == nil else { return }
        localModelSetup.readAtStart()
    }
}
