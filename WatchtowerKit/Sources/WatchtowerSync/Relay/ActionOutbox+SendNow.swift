import Foundation

extension ActionOutbox {
    /// Sends an action that is worth something only now (`mac_load_request`), straight to the mailbox: one conditional
    /// write (`ConditionalTransport`), which no transport queues. It has no overlay row and no `action_seq` (the hub
    /// applies an action without one outside the order), so one that does not go out is gone: never sent later, never
    /// listed as Not delivered, never in the way of the ordered ones. Returns whether the transport took it.
    @discardableResult
    public func sendNow(kind: ActionKind, params: [String: JSONValue] = [:]) async throws -> Bool {
        guard let deviceID else { throw ActionOutboxError.notLinked }
        guard transport.isConditional, !flushesHeld, !heldUntilListed else { return false }
        let action = ActionRequestPayload(
            id: UUID().uuidString, kind: kind, entityID: nil, params: params, createdAt: now(), deviceID: deviceID, hubID: hubID)
        let sealed = try await transport.seal(try CloudRecordFactory.record(for: action, modifiedAt: action.createdAt))
        // Before the write: its echo may come first. A refused write may have landed with its reply lost, so it stays.
        sentNow.insert(action.id)
        let outcomes = try await transport.saveSealed([ConditionalSave(record: sealed, expect: .absent)])
        guard case .saved = outcomes.first else { return false }
        return true
    }
}
