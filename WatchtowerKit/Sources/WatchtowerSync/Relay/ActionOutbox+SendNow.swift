import Foundation

extension ActionOutbox {
    /// Sends an action that is worth something only now (`mac_load_request`), straight to the mailbox: one conditional
    /// write (`ConditionalTransport`), which no transport queues. It has no overlay row and no `action_seq` (the hub
    /// applies an action without one outside the order), so one that does not go out is gone: never sent later, never
    /// listed as Not delivered, never in the way of the ordered ones. Off the outbox's chain: no queued action waits for
    /// it, only `holdFlushes()` and `drain()` do. Returns whether the transport took it.
    @discardableResult
    public func sendNow(kind: ActionKind, params: [String: JSONValue] = [:]) async throws -> Bool {
        let id = UUID()
        let sending = Task {
            defer { sendingNow[id] = nil }
            return try await performSendNow(kind: kind, params: params)
        }
        sendingNow[id] = sending
        return try await sending.value
    }

    /// Returns once no `sendNow` runs.
    func sendsNowEnded() async {
        while let running = sendingNow.values.first { _ = await running.result }
    }

    /// Tests only: see `sendNowSealedHook`.
    func setSendNowSealedHook(_ hook: (@Sendable () async -> Void)?) {
        sendNowSealedHook = hook
    }

    private var takesSendNow: Bool { transport.isConditional && !flushesHeld && !heldUntilListed }

    private func performSendNow(kind: ActionKind, params: [String: JSONValue]) async throws -> Bool {
        guard let deviceID else { throw ActionOutboxError.notLinked }
        guard takesSendNow else { return false }
        let action = ActionRequestPayload(
            id: UUID().uuidString, kind: kind, entityID: nil, params: params, createdAt: now(), deviceID: deviceID, hubID: hubID)
        let sealed = try await transport.seal(try CloudRecordFactory.record(for: action, modifiedAt: action.createdAt))
        await sendNowSealedHook?()
        // A hold may have come during the seal.
        guard takesSendNow else { return false }
        // Before the write: its echo may come first. A refused write may have landed with its reply lost, so it stays.
        sentNow.insert(action.id)
        let outcomes = try await transport.saveSealed([ConditionalSave(record: sealed, expect: .absent)])
        guard case .saved = outcomes.first else { return false }
        return true
    }
}
