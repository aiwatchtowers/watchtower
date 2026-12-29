import Foundation
import Observation

/// The **Compare…** panel of one recipe changed both on this Mac and on main:
/// the two texts, and the owner's choice about them. The calls come as
/// closures: a choice is the push center's, which holds the press and sends
/// the recipe after it.
///
/// A choice names the blob and save number of the texts on screen, never a
/// later status's, so Go refuses one made about a text the owner did not see.
@MainActor
@Observable
package final class RecipeCompareModel {
    package enum State: Equatable, Sendable {
        case loading
        /// Why the texts could not be read, in Go's words.
        case failed(String)
        case ready(RecipeComparison)
    }

    /// One side of the panel. `lines` nil: there is no such file on that side.
    package struct Column: Equatable, Sendable {
        package static let deletedText = "Deleted"
        package let title: String
        package let lines: [OwnerAskSnapshotDiff.Line]?
    }

    package private(set) var state: State = .loading
    package private(set) var isChoosing = false
    /// Why the last choice came to nothing.
    package private(set) var error: String?
    /// The recipe is no longer in conflict: the panel has nothing to ask.
    package private(set) var isSettled = false

    @ObservationIgnored private let read: () async throws -> RecipeComparison
    /// nil: Go took the choice; else why not.
    @ObservationIgnored private let resolve: (PushChoice) async -> String?
    @ObservationIgnored private var hasStarted = false
    /// A save number the statuses showed, newer than the texts may be.
    @ObservationIgnored private var seenGeneration: Int64?

    package init(
        read: @escaping () async throws -> RecipeComparison,
        resolve: @escaping (PushChoice) async -> String?
    ) {
        self.read = read
        self.resolve = resolve
    }

    package func loadIfNeeded() async {
        guard !hasStarted else { return }
        await load()
    }

    /// Reads both texts; never under a choice that is running.
    package func load() async {
        guard !isChoosing else { return }
        hasStarted = true
        state = .loading
        error = nil
        do {
            let comparison = try await read()
            state = .ready(comparison)
            // The conflict changed while it was read: once more.
            if let seen = seenGeneration, seen > comparison.generation {
                seenGeneration = nil
                await load()
            }
        } catch {
            state = .failed(AutomationsViewModel.message(for: error))
        }
    }

    /// What the statuses say about the recipe now. `isAnswer` false (never
    /// read, or the last read failed) says nothing.
    package func follow(_ status: RecipeGitStatus?, isAnswer: Bool) async {
        guard isAnswer else { return }
        guard let status, status.state == .conflict else {
            isSettled = true
            return
        }
        guard !isChoosing else { return }
        seenGeneration = status.generation
        if case let .ready(shown) = state, status.generation > shown.generation {
            seenGeneration = nil
            await load()
        }
    }

    /// **Keep Mine**; true when Go took it.
    package func keepMine() async -> Bool {
        await choose { .keepMine(mainBlob: $0.mainBlob, generation: $0.generation) }
    }

    /// **Take Main's**; true when Go took it.
    package func takeMain() async -> Bool {
        await choose { .takeMain(mainBlob: $0.mainBlob, generation: $0.generation) }
    }

    private func choose(_ choice: (RecipeComparison) -> PushChoice) async -> Bool {
        guard !isChoosing, case let .ready(shown) = state else { return false }
        isChoosing = true
        defer { isChoosing = false }
        error = nil
        error = await resolve(choice(shown))
        return error == nil
    }

    /// Main's text beside this Mac's, each with the lines the other lacks
    /// marked.
    package static func columns(_ comparison: RecipeComparison, mainBranch: String) -> [Column] {
        let lines = OwnerAskSnapshotDiff(previous: comparison.mainText ?? "", current: comparison.mineText ?? "").lines
        let onMain = lines.filter { if case .added = $0 { false } else { true } }
        let onMac = lines.filter { if case .removed = $0 { false } else { true } }
        return [
            Column(title: "On \(mainBranch)", lines: comparison.mainText.map { _ in onMain }),
            Column(title: "On this Mac", lines: comparison.mineText.map { _ in onMac })
        ]
    }
}
