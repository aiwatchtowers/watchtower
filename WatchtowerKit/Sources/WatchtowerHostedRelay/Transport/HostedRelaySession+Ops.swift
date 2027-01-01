import Foundation
import os
import WatchtowerRelayProto

/// The device's ops over its one socket (live link R2): a `Request` frame on the open socket, HTTPS
/// (`client.perform`) without one.
extension HostedRelaySession {
    /// One op: over the socket while it is live, else over HTTPS. The fallback is safe by what the
    /// relay may have run:
    /// - refused before its frame was handed to the socket (no live socket, a socket replaced
    ///   meanwhile), or answered `UNAUTHENTICATED` (the op did not run): it goes over HTTPS whatever it
    ///   is, once; the HTTPS path logs in again on its own `UNAUTHENTICATED`;
    /// - the socket lost after the frame was handed to it, or no answer within the HTTPS request
    ///   timeout (`HostedRelayConnection.requestTimeout`; the op may have run): only an idempotent op
    ///   is sent again over HTTPS, once: a read, or a save or delete whose every item is conditional
    ///   (`expected_seq` / `must_not_exist`). A resent save that conflicts with a copy provably its own
    ///   first write is answered as saved (`ownWrites`). Any other op throws `.unreachable`, as a lost
    ///   HTTPS answer does, and its caller's own retry re-reads first.
    ///
    /// The public ops (`register`, `challenge`, `login`) always go over HTTPS: the socket's `Hello`
    /// needs the session they produce.
    public func send(_ op: Relay_V1_Request.OneOf_Op) async throws -> Relay_V1_Response {
        try await send(op, abandoned: nil, https: nil)
    }

    /// `send`; once `abandoned` fires, nobody waits for the op any more: no HTTPS fallback
    /// and no retry on the socket. `https`: the op's one HTTPS request, shared with `read`.
    private func send(
        _ op: Relay_V1_Request.OneOf_Op, abandoned: Latch?, https: SharedHTTPSRequest?
    ) async throws -> Relay_V1_Response {
        guard let connection, Self.rides(op) else { return try await overHTTPS(op, https) }
        let name = HostedRelayClient.name(op)
        do {
            return try await connection.request(op, abandoned: abandoned)
        } catch where abandoned?.fired == true {
            throw error
        } catch HostedRelayConnection.SocketLoss.notSent {
            Self.logger.info("relay \(name, privacy: .public): not sent on the socket, over HTTPS")
            return try await overHTTPS(op, https)
        } catch HostedRelayError.server(code: .unauthenticated, _) {
            Self.logger.info("relay \(name, privacy: .public): unauthenticated on the socket, over HTTPS")
            return try await overHTTPS(op, https)
        } catch HostedRelayConnection.SocketLoss.lost {
            guard Self.idempotent(op) else {
                Self.logger.error("relay \(name, privacy: .public): no answer on the socket after the request, not resent")
                throw HostedRelayError.unreachable
            }
            Self.logger.info("relay \(name, privacy: .public): no answer on the socket after the request, resent over HTTPS")
            return Self.ownWrites(in: try await overHTTPS(op, https), of: op)
        }
    }

    /// `op` over HTTPS: the request `shared` holds, made by whichever asks first, or the op's own.
    nonisolated private func overHTTPS(
        _ op: Relay_V1_Request.OneOf_Op, _ shared: SharedHTTPSRequest?
    ) async throws -> Relay_V1_Response {
        guard let shared else { return try await client.perform(op) }
        let client = client
        return try await shared.answer { try await client.perform(op) }
    }

    /// A read that stops depending on the socket's answer once `overHTTPS` fires. Fired already: HTTPS only. Fired
    /// while the socket is waited on: asked over HTTPS too, and the first answer wins. A refusal the relay gives over
    /// HTTPS is the read's, and so is an app too old or an attestation that failed; any other HTTPS failure leaves the
    /// read to the socket. Never fired: exactly `send`. Only for a read: it may run twice.
    ///
    /// The read has one HTTPS request at a time: the socket request's own fallback (`send`) and the one `overHTTPS`
    /// asked for are the same request, whichever comes first. Its answer or the relay's refusal is the read's once;
    /// after a failure that leaves the read to the socket, the fallback of a socket lost later asks again.
    ///
    /// The socket's request outlives a read that HTTPS ended: its deadline still retires a socket that stays silent
    /// (`HostedRelayConnection.requestTimeout`), which would otherwise hold the ops after this one. Its late answer is
    /// dropped, an `UNAVAILABLE` not retried. A cancelled read cancels it.
    private func read(_ op: Relay_V1_Request.OneOf_Op, overHTTPS: Latch) async throws -> Relay_V1_Response {
        if overHTTPS.fired { return try await client.perform(op) }
        // Without a socket `send` is on HTTPS already.
        guard connection != nil else { return try await send(op) }
        let abandoned = Latch()
        let socketDone = Latch()
        let https = SharedHTTPSRequest()
        let socket = Task {
            defer { socketDone.fire() }
            return try await self.send(op, abandoned: abandoned, https: https)
        }
        return try await withTaskCancellationHandler {
            defer { abandoned.fire() }
            return try await withThrowingTaskGroup(of: Relay_V1_Response?.self) { group in
                defer { group.cancelAll() }
                group.addTask {
                    // Not `socket.value` at once: that wait does not end with this group's cancellation.
                    await socketDone.wait()
                    guard socketDone.fired else { return nil }
                    return try await socket.value
                }
                group.addTask {
                    await overHTTPS.wait()
                    guard !Task.isCancelled else { return nil }
                    return try await self.askedOverHTTPS(op, https)
                }
                while let answer = try await group.next() {
                    if let answer { return answer }
                }
                try Task.checkCancellation()
                throw HostedRelayError.unreachable
            }
        } onCancel: {
            socket.cancel()
        }
    }

    /// `op` over HTTPS beside the socket's request; nil when its failure says nothing about the read.
    nonisolated private func askedOverHTTPS(
        _ op: Relay_V1_Request.OneOf_Op, _ https: SharedHTTPSRequest
    ) async throws -> Relay_V1_Response? {
        do {
            return try await overHTTPS(op, https)
        } catch let refusal as HostedRelayError {
            if Self.endsRead(refusal) { throw refusal }
            return nil
        } catch {
            return nil
        }
    }

    /// Whether an HTTPS failure is the read's own: a refusal the relay gave, an app too old, an attestation that
    /// failed. Any other one says nothing about the read.
    fileprivate static func endsRead(_ failure: any Error) -> Bool {
        switch failure as? HostedRelayError {
        case .server, .unsupportedVersion, .attestation: true
        case .undecodable, .unreachable, nil: false
        }
    }

    public func save(_ request: Relay_V1_Save) async throws -> Relay_V1_SaveResult {
        guard case .save(let result) = try await send(.save(request)).result else { throw Self.wrongAnswer }
        return result
    }

    public func delete(_ request: Relay_V1_Delete) async throws -> Relay_V1_DeleteResult {
        guard case .delete(let result) = try await send(.delete(request)).result else { throw Self.wrongAnswer }
        return result
    }

    /// A `TOKEN_EXPIRED` answer is the caller's: reset the zone's `since_seq` and pull again.
    public func changes(_ request: Relay_V1_Changes) async throws -> Relay_V1_ChangesResult {
        guard case .changes(let result) = try await send(.changes(request)).result else { throw Self.wrongAnswer }
        return result
    }

    /// `changes` for a pull a caller may have asked over HTTPS (`read`).
    func changes(_ request: Relay_V1_Changes, overHTTPS: Latch) async throws -> Relay_V1_ChangesResult {
        guard case .changes(let result) = try await read(.changes(request), overHTTPS: overHTTPS).result else { throw Self.wrongAnswer }
        return result
    }

    public func createUpload(_ request: Relay_V1_CreateUpload) async throws -> Relay_V1_Upload {
        guard case .upload(let result) = try await send(.createUpload(request)).result else { throw Self.wrongAnswer }
        return result
    }

    public func getDownload(_ request: Relay_V1_GetDownload) async throws -> Relay_V1_Download {
        guard case .download(let result) = try await send(.getDownload(request)).result else { throw Self.wrongAnswer }
        return result
    }

    /// `getDownload` for a pull a caller may have asked over HTTPS (`read`).
    func getDownload(_ request: Relay_V1_GetDownload, overHTTPS: Latch) async throws -> Relay_V1_Download {
        guard case .download(let result) = try await read(.getDownload(request), overHTTPS: overHTTPS).result else {
            throw Self.wrongAnswer
        }
        return result
    }

    public func accountState() async throws -> Relay_V1_AccountState {
        guard case .accountState(let result) = try await send(.getAccountState(Relay_V1_GetAccountState())).result else {
            throw Self.wrongAnswer
        }
        return result
    }

    // MARK: - Rules

    /// Whether `op` may go over the socket: every op but the public ones.
    static func rides(_ op: Relay_V1_Request.OneOf_Op) -> Bool {
        switch op {
        case .register, .challenge, .login: return false
        default: return true
        }
    }

    /// Whether running `op` twice leaves what running it once does: a read, or a write whose every item
    /// carries a precondition.
    static func idempotent(_ op: Relay_V1_Request.OneOf_Op) -> Bool {
        switch op {
        case .changes, .getAccountState, .getDownload:
            return true
        case .save(let save):
            // A `must_not_exist` save replayed after its first write ran may recreate a record the hub
            // deleted in between: the hub's `RelaySeen` makes that re-read a no-op, as the caller's own retry would.
            return !save.items.isEmpty && save.items.allSatisfy { item in
                switch item.expect {
                case .expectedSeq?: return true
                case .mustNotExist(let on)?: return on
                case nil: return false
                }
            }
        case .delete(let delete):
            return !delete.items.isEmpty && delete.items.allSatisfy(\.hasExpectedSeq)
        default:
            return false
        }
    }

    /// `response` to a resent conditional save, each conflict that is provably the item's first write
    /// (it ran before the socket dropped) turned into that item saved: the current copy is the item as
    /// sent, byte for byte, and for an `expected_seq` item its seq is past the expected one. A copy at
    /// or before it is one the first write could not have made (a `resend_from` rewrite of identical
    /// bytes conflicting on a stale seq stays a conflict). Anything else, an answer that does not cover
    /// the request among it, is returned as it came.
    static func ownWrites(in response: Relay_V1_Response, of op: Relay_V1_Request.OneOf_Op) -> Relay_V1_Response {
        guard case .save(let request) = op, case .save(var result) = response.result,
              !result.conflicts.isEmpty, result.saved.count + result.conflicts.count == request.items.count
        else { return response }
        var conflicts: [Int: Relay_V1_SaveConflict] = [:]
        for conflict in result.conflicts {
            let index = Int(conflict.index)
            guard index < request.items.count, conflicts[index] == nil else { return response }
            conflicts[index] = conflict
        }
        var saved = result.saved.makeIterator()
        var answered: [Relay_V1_Record] = []
        var left: [Relay_V1_SaveConflict] = []
        for (index, item) in request.items.enumerated() {
            guard let conflict = conflicts[index] else {
                guard let record = saved.next() else { return response }
                answered.append(record)
                continue
            }
            if conflict.hasCurrent, isOwn(conflict.current, item) {
                answered.append(conflict.current)
            } else {
                left.append(conflict)
            }
        }
        result.saved = answered
        result.conflicts = left
        var mapped = response
        mapped.save = result
        return mapped
    }

    /// Whether the relay's `current` is what `item` wrote: its record byte for byte, and past its expected seq.
    private static func isOwn(_ current: Relay_V1_Record, _ item: Relay_V1_SaveItem) -> Bool {
        let sent = item.record
        guard !current.deleted, current.name == sent.name, current.envelope == sent.envelope,
              current.clientModifiedAtMs == sent.clientModifiedAtMs, current.attachmentID == sent.attachmentID
        else { return false }
        if case .expectedSeq(let expected)? = item.expect { return current.recordSeq > expected }
        return true
    }

    private static var wrongAnswer: HostedRelayError {
        .undecodable(status: 200)
    }
}

/// One op's HTTPS request, shared by the callers that may each ask for it: the first starts it, the rest wait for
/// the same answer. A request that failed without ending the read (`endsRead`) is forgotten, so a later caller
/// starts a new one. A waiter that is cancelled cancels the request: `read` cancels its waiters only once nobody
/// waits for its answer any more.
private final class SharedHTTPSRequest: Sendable {
    private struct Slot {
        var started = 0
        var request: (number: Int, task: Task<Relay_V1_Response, any Error>)?
    }

    private let slot = OSAllocatedUnfairLock(initialState: Slot())

    func answer(_ start: @escaping @Sendable () async throws -> Relay_V1_Response) async throws -> Relay_V1_Response {
        let task = slot.withLock { slot in
            if let request = slot.request { return request.task }
            slot.started += 1
            let number = slot.started
            // The request forgets itself before its failure reaches a waiter, so no caller meets a finished one.
            let started = Task { [self] in
                do {
                    return try await start()
                } catch {
                    if !HostedRelaySession.endsRead(error) { forget(number) }
                    throw error
                }
            }
            slot.request = (number, started)
            return started
        }
        return try await withTaskCancellationHandler {
            try await task.value
        } onCancel: {
            task.cancel()
        }
    }

    private func forget(_ number: Int) {
        slot.withLock { slot in
            if slot.request?.number == number { slot.request = nil }
        }
    }
}
