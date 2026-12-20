import Foundation

/// What the live line, the steps list and the agents list draw: one value for
/// a workbench session's Workchat (`SessionFeedLive`) and for a chat. It
/// carries only what those views read; each source gets an adapter.
package struct LiveWorkSnapshot: Equatable, Sendable {
    package var observedAt: Date?
    package var conversation: String
    /// When the current turn started.
    package var startedAt: Date?
    /// A turn is running.
    package var active: Bool
    package var current: SessionLiveAction?
    package var latest: SessionLiveAction?
    package var agents: [SessionLiveAgent]
    package var agentsState: String
    package var agentsMore: Int
    package var steps: [SessionLiveAction]
    package var stepsMore: Int

    package init(
        observedAt: Date?,
        conversation: String = "",
        startedAt: Date? = nil,
        active: Bool = true,
        current: SessionLiveAction? = nil,
        latest: SessionLiveAction? = nil,
        agents: [SessionLiveAgent] = [],
        agentsState: String = "known",
        agentsMore: Int = 0,
        steps: [SessionLiveAction] = [],
        stepsMore: Int = 0
    ) {
        self.observedAt = observedAt; self.conversation = conversation; self.startedAt = startedAt; self.active = active
        self.current = current; self.latest = latest; self.agents = agents; self.agentsState = agentsState
        self.agentsMore = agentsMore; self.steps = steps; self.stepsMore = stepsMore
    }

    /// The Workchat adapter: every field of the feed's live block.
    package init(_ live: SessionFeedLive) {
        self.init(observedAt: live.observedAt, conversation: live.conversation, startedAt: live.turnAt,
                  active: live.turnActive, current: live.current, latest: live.latest, agents: live.agents,
                  agentsState: live.agentsState, agentsMore: live.agentsMore, steps: live.steps,
                  stepsMore: live.stepsMore)
    }
}
