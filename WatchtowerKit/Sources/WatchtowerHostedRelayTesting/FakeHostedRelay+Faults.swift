import Foundation
import WatchtowerRelayProto

/// What a test may break on the fake only (R15): op failures, refused dials, deploys,
/// displacement, a crash, missing pongs, an unanswered subscribe, cut sessions, an older relay's events,
/// a device over its traffic budget and a deletion whose flag is lost.
extension FakeHostedRelay {
    struct Faults {
        /// Op case name → the codes its next calls answer, one per call.
        var failures: [String: [Relay_V1_ErrorCode]] = [:]
        /// HTTP statuses the next upgrades are refused with, one per dial.
        var dialRefusals: [Int] = []
        var crashed = false
        var pongs = true
        /// Zones whose next subscribe gets no answer.
        var silenced: Set<String> = []
        /// Op case name → how many of its next calls run and then crash the server unanswered.
        var crashAfter: [String: Int] = [:]
        /// Op case name → how many of its next socket calls run and then have their socket cut unanswered.
        var cutAfter: [String: Int] = [:]
        /// An older relay: no `records_inline` capability, events carry only the single `record`.
        var withoutRecordsInline = false
        /// Devices over their traffic budget: their events carry no records.
        var trafficOver: Set<String> = []
        /// The next `delete_account` commits in the account and fails to mark the phone.
        var deletionFlagFails = false
        /// Phones whose account is deleted but which are not marked yet.
        var unmarked: Set<String> = []
    }

    /// Off: the relay before `ZoneChanged.records`. `HelloOk` names no capability and an event carries only the
    /// single `record`, for a save of exactly one record whose envelope fits 64 KiB.
    public func setRecordsInline(_ on: Bool) {
        locked { state.faults.withoutRecordsInline = !on }
    }

    /// On: the device is over its traffic budget, so its events carry no records (Worker `ws.ts` `trafficOver`).
    public func setTrafficOver(_ over: Bool, deviceID: String) {
        locked {
            if over { state.faults.trafficOver.insert(deviceID) } else { state.faults.trafficOver.remove(deviceID) }
        }
    }

    /// The next `delete_account` commits in the account, fails to mark the phone and answers `UNSPECIFIED` (Worker
    /// `ops.ts` `deleteAccount`: an internal error between the two). Until a repeat marks it, the phone logs in, its
    /// socket stays open and its other ops answer `NOT_FOUND` (here every op; in the Worker those that reach the
    /// account). The repeat answers `Ok`; after that `ACCOUNT_DELETED`.
    public func failDeletionFlag() {
        locked { state.faults.deletionFlagFails = true }
    }

    /// The next `times` calls of `op` (the oneof case name: `save`, `createUpload`,
    /// `subscribe`, ...) answer `code` before anything else is checked, over HTTPS or a socket.
    public func failNext(_ op: String, with code: Relay_V1_ErrorCode, times: Int = 1) {
        locked { state.faults.failures[op, default: []].append(contentsOf: Array(repeating: code, count: times)) }
    }

    /// The next `times` upgrades answer HTTP `status` (401 makes the client log in again).
    public func refuseNextDial(status: Int, times: Int = 1) {
        locked { state.faults.dialRefusals.append(contentsOf: Array(repeating: status, count: times)) }
    }

    /// A rollout: requests already received have their answers queued (every op runs to the
    /// end before this can), then every socket closes with 1001 and no `GoingAway` frame,
    /// as Cloudflare's platform close does (R32 of the relay). State is kept.
    public func deploy() {
        locked {
            for socket in state.sockets { close(socket, code: Self.closeGoingAway) }
        }
    }

    /// Server-side displacement of the device's socket: `GoingAway`, then 1001.
    public func displace(deviceID: String) {
        locked {
            for socket in state.sockets where socket.deviceID == deviceID { goAway(socket) }
        }
    }

    /// The server dies: every socket is cut (no close frame, unread frames lost), dials and
    /// HTTPS requests fail as unreachable until `restart()`.
    public func crash() {
        locked { crashNow() }
    }

    /// The next call of `op` runs (its writes stay) and then the server crashes before the
    /// answer is queued: the caller cannot tell whether it ran. `restart()` brings it back.
    public func crashAfterNext(_ op: String) {
        locked { state.faults.crashAfter[op, default: 0] += 1 }
    }

    /// The next call of `op` over a socket runs (its writes stay) and then that socket is cut before the
    /// answer: the server stays up, so the caller's HTTPS works and its socket redials.
    public func cutSocketAfterNext(_ op: String) {
        locked { state.faults.cutAfter[op, default: 0] += 1 }
    }

    /// The sockets open now go silent: they stay open and subscribed and their ops still run, but no answer and no
    /// event comes on them again. A later dial and HTTPS work.
    public func silenceSockets() {
        locked {
            for socket in state.sockets { socket.silent = true }
        }
    }

    /// Whether `cutSocketAfterNext` armed a cut for this socket call of `op`, consumed (lock held).
    func takeCutAfter(_ op: String) -> Bool {
        guard let count = state.faults.cutAfter[op], count > 0 else { return false }
        state.faults.cutAfter[op] = count > 1 ? count - 1 : nil
        return true
    }

    /// `crash` with the lock held.
    func crashNow() {
        state.faults.crashed = true
        for socket in state.sockets { socket.cut() }
        state.sockets = []
    }

    /// Whether `crashAfterNext` armed a crash for this call of `op`, consumed (lock held).
    func takeCrashAfter(_ op: String) -> Bool {
        guard let count = state.faults.crashAfter[op], count > 0 else { return false }
        state.faults.crashAfter[op] = count > 1 ? count - 1 : nil
        return true
    }

    /// The server is back with the state it had.
    public func restart() {
        locked { state.faults.crashed = false }
    }

    /// Off: pings get no pong until the socket closes (the client's 10 s pong deadline).
    public func setPongs(_ on: Bool) {
        locked { state.faults.pongs = on }
    }

    var pongs: Bool {
        locked { state.faults.pongs }
    }

    /// The next subscribe that names `zone` gets no answer (the client's 10 s subscribe deadline).
    public func silenceSubscribe(zone: String) {
        _ = locked { state.faults.silenced.insert(zone) }
    }

    /// The device's sessions end now: HTTPS answers `UNAUTHENTICATED`, and each of its
    /// sockets gets `Control{SESSION_EXPIRED}` then close 4001 (Worker `ws.ts` `expire`).
    public func expireSessions(of deviceID: String) {
        locked {
            state.sessions = state.sessions.filter { $0.value.deviceID != deviceID }
            for socket in state.sockets where socket.deviceID == deviceID { expire(socket) }
        }
    }

    /// The code `failNext` queued for `op`, consumed (lock held).
    func takeFault(_ op: String) -> Relay_V1_ErrorCode? {
        guard var codes = state.faults.failures[op], !codes.isEmpty else { return nil }
        let code = codes.removeFirst()
        state.faults.failures[op] = codes
        return code
    }
}
