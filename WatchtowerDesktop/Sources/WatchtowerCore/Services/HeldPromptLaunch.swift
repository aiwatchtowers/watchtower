import Foundation

/// What a launch does about a first prompt that must not be a launch
/// argument (Go `sessionstart.holdPrompt`).
package enum HeldPromptLaunch {
    /// The prompt a launch stored on its row, and what the row held before.
    package struct Held: Equatable, Sendable {
        package let text: String
        package let before: String

        package init(text: String, before: String) {
            self.text = text
            self.before = before
        }
    }

    /// Run after `launch-args` and before the host is asked for anything.
    /// Nil: the launch goes as it is, its prompt an argument, when `args` do
    /// not ask to hold it (an older CLI never does) or the agent has no
    /// plugin of ours; a restart with no prompt of its own leaves the row's.
    /// Otherwise the prompt is stored first and only then is the host's age
    /// checked, as in Go: a refusal keeps it on the row, for the start after
    /// the host's restart. Throws: nothing may be launched.
    ///
    /// Races, and who wins: a run that began since `mark` was read refuses
    /// the store (`hold`); one that began after it refuses the launch in the
    /// host, and `takeBack` follows. The app gone after the store, or the
    /// host gone before it answers: the row keeps the prompt, and its next
    /// start sends it. An arming that appeared after `launch-args` finds the
    /// prompt an argument (the spec's accepted limit); one gone by then
    /// leaves it held, and the host types it.
    @MainActor
    package static func prepare(
        agent: AgentKind,
        args: AgentLaunchArgs,
        prompt: String?,
        mark: () throws -> String,
        hold: ((_ start: String, _ text: String) async throws -> String)?,
        hostWatchesPlugins: () async throws -> Bool
    ) async throws -> Held? {
        guard args.holdPrompt, agent.row?.caps.hookPlugin == true else { return nil }
        var held: Held?
        if let prompt, !prompt.isEmpty {
            guard let hold else { throw HeldPromptError.notStored }
            held = Held(text: prompt, before: try await hold(try mark(), prompt))
        }
        guard try await hostWatchesPlugins() else { throw HeldPromptError.hostOutdated }
        return held
    }
}
