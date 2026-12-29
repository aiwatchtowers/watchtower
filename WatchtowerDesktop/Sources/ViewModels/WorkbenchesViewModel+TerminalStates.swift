import Foundation

extension WorkbenchesViewModel {
    /// What the terminals ask of the polled agent states.
    static func followStates(_ agentStates: SessionAgentStateCenter?, in terminalCenter: TerminalCenter?) {
        // Keys typed into a permission dialog leave no draft in the prompt; a
        // dialog may be up unseen once the agent's events are lost.
        terminalCenter?.inputAnswersDialog = { [weak agentStates] id in
            agentStates?.statuses[id]?.mayShowDialog == true
        }
        terminalCenter?.terminalDialogMayBeUp = { [weak agentStates] id in agentStates?.statuses[id]?.terminalDialog == true }
        terminalCenter?.toolCallOpen = { [weak agentStates] id in agentStates?.statuses[id]?.toolCallOpen == true }
        terminalCenter?.eventsLost = { [weak agentStates] id in agentStates?.statuses[id]?.eventsLost == true }
    }
}
