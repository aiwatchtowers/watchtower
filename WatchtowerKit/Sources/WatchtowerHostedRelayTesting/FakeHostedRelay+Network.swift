import Foundation
import os
import WatchtowerHostedRelay
import WatchtowerRelayProto

/// The fake on the client's network seams: `POST /v1/op` and the blob URLs through `http`,
/// `GET /v1/ws` through `sockets` (README "Transports"; Worker `http/op.ts`, `http/blob.ts`,
/// `do/device/ws.ts`, `do/zone/fanout.ts`). Everything answers at once: an op runs under the
/// fake's lock and its answer, events and closes are queued on the socket before `send` returns.
extension FakeHostedRelay {
    public var http: any RelayHTTP {
        FakeRelayHTTP(relay: self)
    }

    public var sockets: any RelaySocketDialer {
        FakeRelayDialer(relay: self)
    }

    static let closeGoingAway = 1001
    static let closePolicyViolation = 1008
    static let closeUnsupportedVersion = 4000
    static let closeUnauthenticated = 4001
    static let closeAccountDeleted = 4403
    /// Worker `fanout.ts` `MAX_INLINE_RECORD_BYTES`: the largest envelope an event's single `record` carries.
    static let maxInlineRecordBytes = 64 << 10
    /// Worker `fanout.ts` `MAX_INLINE_FRAME_BYTES`: the most framed bytes of the records one event carries.
    static let maxInlineFrameBytes = 256 << 10
    /// Worker `fanout.ts` `RECORD_OVERHEAD_BYTES`.
    static let recordOverheadBytes = 32
    /// Worker `ws.ts` `CAPABILITIES`.
    static let capabilities = ["records_inline"]

    // MARK: - HTTPS

    /// README "HTTP status": 400 + `UNSUPPORTED_VERSION` without `Relay-Protocol-Version: 1`,
    /// 400 + `ERROR_CODE_UNSPECIFIED` for a body that is not a `Request`, else `respond`.
    func post(_ url: URL, body: Data, headers: [String: String]) throws -> (status: Int, body: Data) {
        try locked {
            defer { closeDeletedSockets() }
            guard !state.faults.crashed else { throw URLError(.cannotConnectToHost) }
            guard url.path == "/v1/op" else { return (404, Data()) }
            var answer: (status: Int, response: Relay_V1_Response)
            if Self.header("Relay-Protocol-Version", in: headers) != String(HostedRelay.protocolVersion) {
                answer = (400, Self.failure(.unsupportedVersion, "unsupported protocol version"))
            } else if let request = try? Relay_V1_Request(serializedBytes: body) {
                answer = respond(request, bearer: Self.bearer(headers))
            } else {
                answer = (400, Self.failure(.unspecified, "invalid request"))
            }
            // `crashAfterNext`: the op ran, the answer never leaves.
            guard !state.faults.crashed else { throw URLError(.networkConnectionLost) }
            return (answer.status, try answer.response.serializedData())
        }
    }

    /// Worker `blob.ts` PUT: the URL's attachment (404 when it is gone), before its upload URL
    /// expires (403), exactly the declared size (413 longer, 400 shorter).
    func putBlob(_ url: URL, _ data: Data) throws -> Int {
        try locked {
            guard !state.faults.crashed else { throw URLError(.cannotConnectToHost) }
            guard let id = Self.blobID(url), let attachment = attachment(id) else { return 404 }
            guard now <= attachment.writableUntil else { return 403 }
            if data.count > attachment.size { return 413 }
            if data.count < attachment.size { return 400 }
            state.blobs[id] = data
            return 200
        }
    }

    /// Worker `blob.ts` GET: the bytes of a committed attachment no record write dropped, else 404.
    func getBlob(_ url: URL) throws -> (status: Int, data: Data?) {
        try locked {
            guard !state.faults.crashed else { throw URLError(.cannotConnectToHost) }
            guard let id = Self.blobID(url), attachment(id)?.committed == true, let data = state.blobs[id] else { return (404, nil) }
            return (200, data)
        }
    }

    private func attachment(_ id: String) -> Zone.Attachment? {
        state.zones.values.lazy.compactMap { $0.attachments[id] }.first
    }

    private static func blobID(_ url: URL) -> String? {
        let prefix = "/v1/blob/"
        guard url.path.hasPrefix(prefix) else { return nil }
        let id = String(url.path.dropFirst(prefix.count))
        return id.isEmpty || id.contains("/") ? nil : id
    }

    static func bearer(_ headers: [String: String]) -> String? {
        guard let value = header("Authorization", in: headers), value.hasPrefix("Bearer ") else { return nil }
        return String(value.dropFirst("Bearer ".count))
    }

    /// HTTP header names are case-insensitive.
    static func header(_ name: String, in headers: [String: String]) -> String? {
        headers.first { $0.key.caseInsensitiveCompare(name) == .orderedSame }?.value
    }

    // MARK: - WebSocket

    /// Worker `ws.ts` `accept`: 401 unless the bearer is a live session of an account not deleted; then every earlier
    /// socket of the device is displaced (`GoingAway`, 1001) and this one waits for `Hello`.
    func dial(_ url: URL, headers: [String: String]) throws -> FakeRelaySocket {
        try locked {
            guard !state.faults.crashed else { throw RelayDialError.unreachable }
            if !state.faults.dialRefusals.isEmpty { throw RelayDialError.http(status: state.faults.dialRefusals.removeFirst()) }
            guard url.path == "/v1/ws" else { throw RelayDialError.http(status: 404) }
            guard let token = Self.bearer(headers), let session = holding(token), !accountDeleted(session.deviceID) else {
                throw RelayDialError.http(status: 401)
            }
            for earlier in state.sockets where earlier.deviceID == session.deviceID { goAway(earlier) }
            let socket = FakeRelaySocket(relay: self, deviceID: session.deviceID, token: token)
            state.sockets.append(socket)
            return socket
        }
    }

    /// A frame from the client (`send`). A socket the server already closed ignores it.
    func receive(_ data: Data, on socket: FakeRelaySocket) {
        locked {
            guard state.sockets.contains(where: { $0 === socket }) else { return }
            guard let frame = try? Relay_V1_Frame(serializedBytes: data) else { return close(socket, code: Self.closePolicyViolation) }
            guard socket.hello else { return hello(frame, on: socket) }
            guard case .request(let request) = frame.kind else { return close(socket, code: Self.closePolicyViolation) }
            // Expired or revoked: every frame ends the connection.
            guard let session = holding(socket.token) else { return expire(socket) }
            var response: Relay_V1_Response
            switch request.op {
            case .register(let op)?:
                state.log.append(.register(op))
                response = Self.publicOnSocket
            case .challenge(let op)?:
                state.log.append(.challenge(op))
                response = Self.publicOnSocket
            case .login(let op)?:
                state.log.append(.login(op))
                response = Self.publicOnSocket
            case .subscribe(let subscribe)?:
                state.log.append(.subscribe(subscribe))
                guard let answer = self.subscribe(subscribe.zones, session, on: socket) else { return }
                response = answer
            default:
                response = respond(request, bearer: socket.token).response
                // `crashAfterNext`: the op ran, the socket was cut before the answer.
                if state.faults.crashed { return }
                // `cutSocketAfterNext`: the op ran, this socket is cut before the answer.
                if let op = request.op, takeCutAfter(Self.name(op)) {
                    socket.cut()
                    state.sockets.removeAll { $0 === socket }
                    return
                }
            }
            response.id = request.id
            var out = Relay_V1_Frame()
            out.response = response
            socket.deliver(out)
            closeDeletedSockets()
        }
    }

    private static var publicOnSocket: Relay_V1_Response {
        failure(.unspecified, "register, challenge and login: use POST /v1/op")
    }

    /// The client closed its socket: it stops getting frames.
    func forget(_ socket: FakeRelaySocket) {
        locked { state.sockets.removeAll { $0 === socket } }
    }

    /// Worker `ws.ts` `hello`: the protocol version (else an error `Response` and 4000), the
    /// upgrade's token still holding (else 4001), then `HelloOk`.
    private func hello(_ frame: Relay_V1_Frame, on socket: FakeRelaySocket) {
        guard case .hello(let hello) = frame.kind else { return close(socket, code: Self.closePolicyViolation) }
        guard hello.protocolVersion == HostedRelay.protocolVersion else {
            var out = Relay_V1_Frame()
            out.response = Self.failure(.unsupportedVersion, "unsupported protocol version")
            socket.deliver(out)
            return close(socket, code: Self.closeUnsupportedVersion)
        }
        guard hello.sessionToken == socket.token, holding(socket.token) != nil else {
            return close(socket, code: Self.closeUnauthenticated)
        }
        socket.hello = true
        var out = Relay_V1_Frame()
        out.helloOk.connectionID = socket.connectionID
        if !state.faults.withoutRecordsInline { out.helloOk.capabilities = Self.capabilities }
        socket.deliver(out)
    }

    /// Worker `ws.ts` `subscribe`: every zone must pass the read check, or none is added.
    /// Nil when `silenceSubscribe` swallows the answer.
    private func subscribe(_ zones: [String], _ session: Session, on socket: FakeRelaySocket) -> Relay_V1_Response? {
        if zones.contains(where: state.faults.silenced.contains) {
            state.faults.silenced.subtract(zones)
            return nil
        }
        if let code = takeFault("subscribe") { return Self.failure(code, "injected fault") }
        for zone in zones {
            do {
                try access(zone, session, .read)
            } catch let failure as RelayFailure {
                return Self.failure(failure.code, failure.message)
            } catch {
                return Self.failure(.unspecified, "internal error")
            }
        }
        socket.subscriptions.formUnion(zones)
        return Self.okResponse()
    }

    // MARK: - Fan-out

    /// The seq of every zone `op` may write, before it runs (lock held).
    func zoneSeqs(_ op: Relay_V1_Request.OneOf_Op?) -> [String: UInt64] {
        let zones: [String]
        switch op {
        case .save(let save)?: zones = save.items.map(\.record.zone)
        case .delete(let delete)?: zones = [delete.zone]
        default: zones = []
        }
        return Dictionary(zones.map { ($0, state.zones[$0]?.lastSeq ?? 0) }) { first, _ in first }
    }

    /// The records a save stored, as the zone holds them now, by zone and in request order; empty for any other
    /// answer. A record written again later in the same call is left out (its zone's change is then bare).
    func savedRecords(_ response: Relay_V1_Response) -> [String: [Relay_V1_Record]] {
        guard case .save(let result) = response.result else { return [:] }
        var out: [String: [Relay_V1_Record]] = [:]
        for saved in result.saved {
            guard let stored = state.zones[saved.zone]?.records[saved.name], stored.seq == saved.recordSeq else { continue }
            out[saved.zone, default: []].append(Self.proto(stored, zone: saved.zone, envelope: true))
        }
        return out
    }

    /// Worker `fanout.ts` `recordFrameBytes`: what a record takes of an event's frame budget.
    static func frameBytes(_ record: Relay_V1_Record) -> Int {
        record.envelope.count + record.name.utf8.count + record.zone.utf8.count + record.attachmentID.utf8.count
            + recordOverheadBytes
    }

    /// Worker `zone.ts` `announce`: the changes of one write to a zone whose seq went from `before` to `seq`.
    /// When `saved` are exactly the writes after `before` (a save), they go out oldest first in chunks within the
    /// frame budget, one change per chunk at its last record's seq; a record over the budget is a bare change of
    /// its own. Any other write (a delete) is one bare change at `seq`.
    static func changes(zone: String, before: UInt64, seq: UInt64, saved: [Relay_V1_Record]) -> [Relay_V1_ZoneChanged] {
        func change(_ upTo: UInt64, _ records: [Relay_V1_Record]) -> Relay_V1_ZoneChanged {
            var changed = Relay_V1_ZoneChanged()
            changed.zone = zone
            changed.seq = upTo
            changed.records = records
            return changed
        }
        let covers = UInt64(saved.count) == seq - before
            && saved.enumerated().allSatisfy { $1.recordSeq == before + 1 + UInt64($0) }
        guard covers else { return [change(seq, [])] }
        var out: [Relay_V1_ZoneChanged] = []
        var chunk: [Relay_V1_Record] = []
        var bytes = 0
        func flush() {
            if let last = chunk.last { out.append(change(last.recordSeq, chunk)) }
            chunk = []
            bytes = 0
        }
        for record in saved {
            let size = frameBytes(record)
            if size > maxInlineFrameBytes {
                flush()
                out.append(change(record.recordSeq, []))
                continue
            }
            if bytes + size > maxInlineFrameBytes { flush() }
            chunk.append(record)
            bytes += size
        }
        flush()
        return out
    }

    /// Worker `ws.ts` `notify`: `change` as one socket gets it. With `records`, plus the single `record` when
    /// there is exactly one and its envelope fits 64 KiB; bare for a device over its traffic budget. An older
    /// relay (`setRecordsInline(false)`) sends only that single `record`.
    private func event(_ change: Relay_V1_ZoneChanged, for socket: FakeRelaySocket) -> Relay_V1_Frame {
        var changed = change
        if state.faults.trafficOver.contains(socket.deviceID) {
            changed.records = []
        } else if change.records.count == 1, change.records[0].envelope.count <= Self.maxInlineRecordBytes {
            changed.record = change.records[0]
        }
        if state.faults.withoutRecordsInline { changed.records = [] }
        var frame = Relay_V1_Frame()
        frame.event.zoneChanged = changed
        return frame
    }

    /// Worker `fanout.ts`: the `ZoneChanged`s (`changes`) of every zone whose seq moved, `saved` being what the
    /// write stored, to every socket past Hello subscribed to the zone whose session still holds (else it ends,
    /// 4001) and may read it. Nothing waits here, so changes are never merged.
    func fanOut(since before: [String: UInt64], saved: [String: [Relay_V1_Record]]) {
        for (name, old) in before.sorted(by: { $0.key < $1.key }) {
            guard let zone = state.zones[name], zone.lastSeq > old else { continue }
            var changes = Self.changes(zone: name, before: old, seq: zone.lastSeq, saved: saved[name] ?? [])
            if state.faults.withoutRecordsInline, changes.count > 1 {
                // The older relay: one event per write, at the zone's seq.
                changes = Self.changes(zone: name, before: old, seq: zone.lastSeq, saved: [])
            }
            for socket in state.sockets where socket.hello && socket.subscriptions.contains(name) {
                guard let session = holding(socket.token) else {
                    expire(socket)
                    continue
                }
                guard (try? access(name, session, .read)) != nil else { continue }
                for change in changes { socket.deliver(event(change, for: socket)) }
            }
        }
    }

    // MARK: - Server-side socket actions (lock held)

    /// The session of `token` when it is still live.
    func holding(_ token: String) -> Session? {
        guard let session = state.sessions[token], now < session.expiresAt else { return nil }
        return session
    }

    /// The device's socket past Hello.
    func liveSocket(of deviceID: String) -> FakeRelaySocket? {
        state.sockets.first { $0.deviceID == deviceID && $0.hello }
    }

    func close(_ socket: FakeRelaySocket, code: Int) {
        socket.serverClose(code)
        state.sockets.removeAll { $0 === socket }
    }

    /// Worker `ws.ts` `accountDeleted`: after the answer of `delete_account`, the phone's socket ends with 4403.
    /// The real relay may also close before the answer; `cutSocketAfterNext("deleteAccount")` covers that order.
    func closeDeletedSockets() {
        for socket in state.sockets where accountDeleted(socket.deviceID) { close(socket, code: Self.closeAccountDeleted) }
    }

    /// Displacement or drain: `GoingAway`, then 1001.
    func goAway(_ socket: FakeRelaySocket) {
        var frame = Relay_V1_Frame()
        frame.goingAway = Relay_V1_GoingAway()
        socket.deliver(frame)
        close(socket, code: Self.closeGoingAway)
    }

    /// The session ended mid-connection: `Control{SESSION_EXPIRED}`, then 4001.
    func expire(_ socket: FakeRelaySocket) {
        var frame = Relay_V1_Frame()
        frame.event.control.kind = .sessionExpired
        socket.deliver(frame)
        close(socket, code: Self.closeUnauthenticated)
    }
}

/// `FakeHostedRelay.http`: ops, blob uploads and downloads, as `URLSessionRelayHTTP` would see them.
struct FakeRelayHTTP: RelayHTTP {
    let relay: FakeHostedRelay

    func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
        try relay.post(url, body: body, headers: headers)
    }

    func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
        try relay.putBlob(url, try Data(contentsOf: file))
    }

    /// Like `URLSessionRelayHTTP`: only a 2xx body is written, and a body past `maxBytes`
    /// throws `URLError(.dataLengthExceedsMaximum)`.
    func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
        let (status, data) = try relay.getBlob(url)
        guard let data else { return status }
        if Int64(data.count) > maxBytes { throw URLError(.dataLengthExceedsMaximum) }
        try data.write(to: file)
        return status
    }
}

struct FakeRelayDialer: RelaySocketDialer {
    let relay: FakeHostedRelay

    func dial(_ url: URL, headers: [String: String]) async throws -> any RelaySocket {
        try relay.dial(url, headers: headers)
    }
}

/// One socket of the fake. Its server side (`hello`, `subscriptions`) is guarded by the
/// relay's lock; its pipe (what the client reads) by its own lock, always taken after the
/// relay's and never the other way round.
final class FakeRelaySocket: RelaySocket, @unchecked Sendable {
    struct Gone: Error {}

    private struct Pipe {
        var inbound: [RelaySocketMessage] = []
        var receiver: CheckedContinuation<RelaySocketMessage, any Error>?
        var pingWaiters: [CheckedContinuation<Void, any Error>] = []
        /// Closed by either side or cut: nothing more goes either way; what is queued is still read.
        var ended = false
    }

    let deviceID: String
    /// The upgrade's token: `Hello` must repeat it.
    let token: String
    let connectionID = UUID().uuidString
    var hello = false
    var subscriptions: Set<String> = []
    /// `silenceSockets`: no frame goes to the client any more (relay lock held).
    var silent = false

    private let relay: FakeHostedRelay
    private let pipe = OSAllocatedUnfairLock(initialState: Pipe())

    init(relay: FakeHostedRelay, deviceID: String, token: String) {
        self.relay = relay
        self.deviceID = deviceID
        self.token = token
    }

    // MARK: - Server side

    func deliver(_ frame: Relay_V1_Frame) {
        guard !silent else { return }
        guard let data = try? frame.serializedData() else { return }
        push(.binary(data))
    }

    /// The server's close frame, read after what is queued.
    func serverClose(_ code: Int) {
        push(.closed(code: code))
        let waiters = pipe.withLock { pipe in
            pipe.ended = true
            defer { pipe.pingWaiters = [] }
            return pipe.pingWaiters
        }
        for waiter in waiters { waiter.resume(throwing: Gone()) }
    }

    /// A crash: no close frame, unread frames lost.
    func cut() {
        let (receiver, waiters) = pipe.withLock { pipe in
            pipe.ended = true
            pipe.inbound = []
            defer {
                pipe.receiver = nil
                pipe.pingWaiters = []
            }
            return (pipe.receiver, pipe.pingWaiters)
        }
        receiver?.resume(throwing: Gone())
        for waiter in waiters { waiter.resume(throwing: Gone()) }
    }

    private func push(_ message: RelaySocketMessage) {
        let receiver: CheckedContinuation<RelaySocketMessage, any Error>? = pipe.withLock { pipe in
            guard !pipe.ended else { return nil }
            guard let receiver = pipe.receiver else {
                pipe.inbound.append(message)
                return nil
            }
            pipe.receiver = nil
            return receiver
        }
        receiver?.resume(returning: message)
    }

    // MARK: - RelaySocket

    func send(_ data: Data) async throws {
        guard !pipe.withLock({ $0.ended }) else { throw Gone() }
        relay.receive(data, on: self)
    }

    func receive() async throws -> RelaySocketMessage {
        try await withCheckedThrowingContinuation { continuation in
            let result: Result<RelaySocketMessage, any Error>? = pipe.withLock { pipe in
                if !pipe.inbound.isEmpty { return .success(pipe.inbound.removeFirst()) }
                if pipe.ended { return .failure(Gone()) }
                pipe.receiver = continuation
                return nil
            }
            if let result { continuation.resume(with: result) }
        }
    }

    func ping() async throws {
        let pongs = relay.pongs
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, any Error>) in
            let result: Result<Void, any Error>? = pipe.withLock { pipe in
                if pipe.ended { return .failure(Gone()) }
                if pongs { return .success(()) }
                pipe.pingWaiters.append(continuation)
                return nil
            }
            if let result { continuation.resume(with: result) }
        }
    }

    func close(code: Int) async {
        let (receiver, waiters) = pipe.withLock { pipe in
            pipe.ended = true
            defer {
                pipe.receiver = nil
                pipe.pingWaiters = []
            }
            return (pipe.receiver, pipe.pingWaiters)
        }
        receiver?.resume(throwing: Gone())
        for waiter in waiters { waiter.resume(throwing: Gone()) }
        relay.forget(self)
    }
}
