import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// In Git with recipes that were only on this Mac: the question it asks, and
/// the row of an In Git folder where two recipes wait for the network.
@MainActor
enum PushRecipesShotFixtures {
    static let shots = [
        DesignShot(name: "workbench-push-recipes-question", prepare: { try await question() },
                   size: NSSize(width: 440, height: 160)),
        DesignShot(name: "workbench-push-recipes-row", prepare: { try await row() },
                   size: NSSize(width: 760, height: 280))
    ]

    private static func question() async throws -> AnyView {
        let (model, _) = await loaded(state: "local")
        await model.set(.git, folderID: 1)
        let question = try XCTUnwrap(model.pendingPushQuestion)
        return AnyView(PushRecipesSheet(question: question, cancel: {}, push: {}).detailBackground())
    }

    private static func row() async throws -> AnyView {
        let (model, folders) = await loaded(state: "git")
        let pushes = Pushes()
        for index in 0..<2 {
            let json = #"{"path":"/tmp/acme-app/r\#(index).md","folder_id":1,"state":"waiting_network","main_branch":"main"}"#
            pushes.statuses["r\(index)"] = try JSONDecoder().decode(RecipeGitStatus.self, from: Data(json.utf8))
        }
        model.pushes = pushes
        return AnyView(AgentSettingsAutomationsSection(
            model: model, workbenchID: 1, folders: folders, foldersError: nil, loadFolders: {}, pushes: pushes
        )
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .detailBackground())
    }

    private static func loaded(state: String) async -> (FolderAutomationsViewModel, BenchFolders) {
        let folders = BenchFolders(folders: [
            WorkbenchFolder(id: 1, workbenchID: 1, folderPath: "/tmp/acme-app", position: 0,
                            name: "acme-app")
        ], homeID: 1)
        let model = FolderAutomationsViewModel(cli: WorkbenchCLI(runner: Runner(state: state)))
        await model.load(workbenchID: 1, folders: folders)
        return (model, folders)
    }

    private final class Pushes: FolderPushStatuses {
        var statuses: [String: RecipeGitStatus] = [:]
        let hasRead = true
        let statusReadFailed = false
        func refreshed() async -> Bool { true }
    }

    private struct Runner: CLIRunnerProtocol {
        let state: String

        func run(args: [String]) async throws -> Data {
            let candidates = state == "local"
                ? #"{"path":"/tmp/acme-app/a.md","name":"Triage"},{"path":"/tmp/acme-app/b.md","name":"Weekly report"}"#
                : ""
            return Data((#"{"folder_id":1,"state":"\#(state)","tracked":[],"staged_removal":[],"untracked":[],"#
                         + #""push_candidates":[\#(candidates)]}"#).utf8)
        }

        func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
        func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
    }
}
