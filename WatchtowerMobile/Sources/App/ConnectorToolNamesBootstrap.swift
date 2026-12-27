import ChatWire
import WatchtowerInterface
import WatchtowerKit

/// Hands the bundled registry's connector-call tool names (`tool_classes` in
/// the Kit's `agent_capabilities.json`) to the two packages that cannot read
/// the Kit themselves: the Inbox rows (`InboxListEntry`) and the chat cards
/// (`ConnectorCallProposal`). An older tower or hub sends approvals without
/// `tool_class`; these names classify them. The app's `init` runs it first,
/// before any inbox or chat decode.
///
/// Fails closed: a bundle that does not decode, or names a connector harness
/// with no connector-call tool, yields nil and nothing is set, so the Inbox
/// treats every unclassed approval as must-see. Setting is idempotent and
/// only adds names, so a second run (a test host, a relaunch) changes nothing.
enum ConnectorToolNamesBootstrap {
    static func run(names: Set<String>? = AgentSessionCapabilities.bundledConnectorCallToolNames) {
        guard let names else { return }
        InboxListEntry.setConnectorCallToolNames(names)
        ConnectorCallProposal.setConnectorCallToolNames(names)
    }
}
