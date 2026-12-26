import Foundation
import WatchtowerHostedRelay
import WatchtowerSync

/// Which way a scanned code links (relay client Phase 3, R4).
enum LinkRoute: Equatable {
    /// iCloud, as before the relay.
    case cloudKit
    /// A relay pairing slot with the Mac `mac` (its relay device id), vouched for with `authPub` (its `relay_auth`
    /// public key, raw bytes).
    case relay(mac: String, authPub: Data)
    /// No link: the failure screen.
    case refuse(LinkFailure)
}

/// The paying check's answer: paying, and the Macs in this account's slots.
typealias RelayAccountAnswer = (paying: Bool, macs: [String])

/// The link route rule (R4; #2191), pure. A code whose hub is on iCloud *offers Relay* when its relay identity is
/// coherent, its `transports` lists `relay` (a code without `transports` goes by the identity alone), and it carries
/// `relay_switch: true` (ask #1827: only a Mac that moves itself to Relay after the pairing sends it). A hub on Relay
/// needs only the coherent identity. In order:
///
/// | Code | Relay on this phone | Paying answer | Route |
/// |---|---|---|---|
/// | hub on iCloud, offers Relay | available | yes, but every slot holds another Mac, and iCloud is usable | `.cloudKit` |
/// | offers Relay | available | yes | `.relay` (also for a hub on iCloud) |
/// | offers Relay | available | none, device entitled | `.refuse` with its reason (`RelayNoAnswer`: `.relayUnreachable`, `.relayNotVerified`, `.relayFailed`) |
/// | hub on iCloud | available | none (a failed registration included, even one asking for an update), device not entitled | `.cloudKit` |
/// | hub on iCloud | available | a registration asking for an update, device entitled | `.refuse(.updateApp)` |
/// | offers Relay | available | `.updateRequired` (on a hub on iCloud: of the read, not of the registration) | `.refuse(.updateApp)` |
/// | hub on iCloud, no `relay_switch` (an older Mac) | any | not asked | `.cloudKit` |
/// | hub on iCloud | off, or not paying | — | `.cloudKit` |
/// | hub on Relay | off, or not paying | — | `.macOnRelay` / `.needsRelay` |
/// | neither route | — | — | `.refuse(.refused)` |
///
/// An iCloud link to a Mac on Relay would only ever receive `hub_on_relay`, so a hub on Relay is never linked over
/// iCloud.
enum LinkRoutePolicy {
    /// `decide` with a paying answer that carries no slots (the route tests).
    static func decide(
        _ code: LinkPayload,
        relay: RelayAvailability,
        entitled: () async -> Bool = { false },
        paying: () async -> Result<Bool, HostedRelayPairing.Refusal>
    ) async -> LinkRoute {
        await route(
            code, relay: relay, entitled: entitled, iCloudUsable: { true },
            account: { await paying().map { (paying: $0, macs: []) }.mapError { .refused($0) } }
        )
    }

    /// `account` is asked only when the code offers Relay and the relay is available. On a hub on Relay, an answer
    /// that is not a definite yes or no refuses with its reason: it is never read as "not paying". On a hub
    /// on iCloud it does so only when `entitled` (the device's StoreKit entitlement, read only then) says this phone
    /// pays; otherwise the phone links over iCloud as before. A paying phone whose slots all hold other Macs links an
    /// iCloud hub over iCloud rather than stop at the slots screen, but only when `iCloudUsable` (asked only then):
    /// without iCloud the slots screen, where a slot can be freed, is the only way on.
    static func route(
        _ code: LinkPayload,
        relay: RelayAvailability,
        entitled: () async -> Bool,
        iCloudUsable: () async -> Bool,
        account: () async -> Result<RelayAccountAnswer, AccountFailure>
    ) async -> LinkRoute {
        guard hubOnRelay(code) else {
            guard code.offersCloudKit else {
                // A code that names no route this phone can use (a v4 code with neither iCloud nor a relay identity).
                return .refuse(.refused)
            }
            guard offersRelay(code), case .available = relay, let mac = code.relayDeviceID,
                  let authPub = code.relayAuthPub.flatMap(WireBytes.fromBase64URL) else { return .cloudKit }
            switch await account() {
            case let .success(answer) where answer.paying:
                let slotsFull = answer.macs.count >= HostedRelayLimits.maxMacSlots && !answer.macs.contains(mac)
                guard slotsFull, await iCloudUsable() else { return .relay(mac: mac, authPub: authPub) }
                return .cloudKit
            case .success, .failure(.refused(.notPaying)): return .cloudKit
            case .failure(.refused(.updateRequired)): return .refuse(.updateApp)
            // A registration that failed (an update asked for included) is a read without an answer: the free
            // iCloud path stays open (#2488); a phone that pays is told what stops it.
            case .failure(.notRegistered(.updateRequired)): return await entitled() ? .refuse(.updateApp) : .cloudKit
            case .failure(let failure): return await entitled() ? .refuse(failure.reason.linkFailure) : .cloudKit
            }
        }
        guard code.offersRelay, let mac = code.relayDeviceID,
              let authPub = code.relayAuthPub.flatMap(WireBytes.fromBase64URL) else { return .refuse(.refused) }
        // A Mac on Relay that also offers iCloud is a Mac switched to Relay; one that does not is a headless host.
        let cannotUse: LinkRoute = .refuse(code.offersCloudKit ? .macOnRelay(macName: code.macName) : .needsRelay(macName: code.macName))
        guard case .available = relay else { return cannotUse }
        switch await account() {
        case let .success(answer): return answer.paying ? .relay(mac: mac, authPub: authPub) : cannotUse
        case .failure(.refused(.notPaying)): return cannotUse
        case .failure(.refused(.updateRequired)), .failure(.notRegistered(.updateRequired)): return .refuse(.updateApp)
        case .failure(let failure): return .refuse(failure.reason.linkFailure)
        }
    }

    /// Whether the code's hub runs over Relay (`transport` relay, or a v4 code that offers only the relay).
    static func hubOnRelay(_ code: LinkPayload) -> Bool {
        code.transport == .relay || (code.transport == nil && !code.offersCloudKit && code.offersRelay)
    }

    /// Whether a code whose hub is on iCloud offers a Relay pairing: a coherent relay identity, `relay` in its
    /// `transports` when it lists them, and `relay_switch` (ask #1827): only a Mac that moves itself to Relay after
    /// such a pairing says so. An older Mac's code lacks it and links over iCloud, as before #2191.
    static func offersRelay(_ code: LinkPayload) -> Bool {
        code.offersRelay && (code.transports.map { $0.contains("relay") } ?? true) && code.switchesToRelay
    }

    /// The paying check over the relay's account state. A failure the pairing does not map is transient (`.unreachable`):
    /// its readers only ask whether the answer is definite.
    static func paying(_ accountState: () async throws -> RelayAccountAnswer) async -> Result<Bool, HostedRelayPairing.Refusal> {
        await account(accountState).map(\.paying).mapError(\.refusal)
    }

    /// `paying` with the account's slots kept, and whether it was the phone's first registration that failed
    /// (`RelayRegistrationFailed`, thrown by `HostedRelayLinkOps.accountState`).
    static func account(_ accountState: () async throws -> RelayAccountAnswer) async -> Result<RelayAccountAnswer, AccountFailure> {
        do {
            return .success(try await accountState())
        } catch let failed as RelayRegistrationFailed {
            return .failure(.notRegistered(failed.refusal))
        } catch HostedRelayPairing.Refusal.notPaying {
            return .success((paying: false, macs: []))
        } catch {
            return .failure(.refused(error as? HostedRelayPairing.Refusal))
        }
    }

    /// Why the route's account read has no answer. A nil refusal: the relay answered something the pairing does not map, or
    /// this iPhone failed before the call.
    enum AccountFailure: Error, Equatable {
        /// The read (or its login) failed.
        case refused(HostedRelayPairing.Refusal?)
        /// The phone's registration before its first read failed (#2488): on a hub on iCloud it never blocks the
        /// iCloud path, not even when it asks for an update.
        case notRegistered(HostedRelayPairing.Refusal?)

        private var mapped: HostedRelayPairing.Refusal? {
            switch self {
            case let .refused(refusal), let .notRegistered(refusal): refusal
            }
        }

        var refusal: HostedRelayPairing.Refusal { mapped ?? .unreachable }

        /// What the link screen says.
        var reason: RelayNoAnswer { mapped.map { RelayNoAnswer($0) } ?? .failed }
    }
}

/// The phone's registration on the relay, run once before its first account read, failed with `refusal`
/// (`.updateRequired` when App Attest or the relay asks for an update, `.attestationBackoff` with its end, `.unreachable`
/// when the relay did not answer, nil for anything else). Routing unwraps it (`LinkRoutePolicy.account`); every other
/// reader of the account maps `refusal`, else `cause`: the error itself, when registering threw one.
struct RelayRegistrationFailed: Error {
    let refusal: HostedRelayPairing.Refusal?
    var cause: (any Error)?
}

/// StoreKit's word on this device's Relay subscription (#3349): held, definitely none, or no answer (a read that timed
/// out or was cut short).
enum StoreKitSubscription: Equatable, Sendable {
    case active, inactive, unknown
}

/// The device's Relay entitlement read (StoreKit), shared by every scan while it runs. Each caller waits under its
/// own bound and leaves when it times out or is cancelled; a caller never cancels the read. A read older than
/// `maxAge` (on `clock`'s uptime) is abandoned when the next caller joins: its task is cancelled (StoreKit may ignore
/// that), its answer is dropped, and the caller waits on a new read. So at most one abandoned read is left per
/// `maxAge`, and a hung StoreKit read neither piles up waiters nor makes the phone "not entitled" for the session.
final class SharedEntitlementRead: @unchecked Sendable {
    /// How long one caller waits for the read before it counts as "not entitled".
    static let bound = Duration.seconds(5)
    /// How old a read in flight may get before a caller starts a new one.
    static let maxAge: TimeInterval = 60

    private struct Waiter {
        let continuation: CheckedContinuation<StoreKitSubscription, Never>
        var timeout: Task<Void, Never>?
    }

    private struct Running {
        let id: UInt64
        let startedAt: TimeInterval
        let task: Task<Void, Never>
    }

    private let read: @Sendable () async -> Bool
    private let clock: any LinkClock
    private let maxAge: TimeInterval
    private let lock = NSLock()
    private var running: Running?
    private var reads: UInt64 = 0
    private var waiters: [UInt64: Waiter] = [:]
    private var lastWaiter: UInt64 = 0

    init(
        maxAge: TimeInterval = SharedEntitlementRead.maxAge,
        clock: any LinkClock,
        read: @escaping @Sendable () async -> Bool
    ) {
        self.maxAge = maxAge
        self.clock = clock
        self.read = read
    }

    /// Reads started so far.
    var readsStarted: Int { lock.withLock { Int(reads) } }
    /// Callers waiting now.
    var waiting: Int { lock.withLock { waiters.count } }
    /// The read in flight (its task ends after its answer was handed out or dropped).
    var inFlight: Task<Void, Never>? { lock.withLock { running?.task } }

    /// The read's answer; false once `timeout` returns first or the caller is cancelled. A caller already cancelled
    /// starts nothing.
    func callAsFunction(timeout: @escaping @Sendable () async -> Void = { try? await Task.sleep(for: bound) }) async -> Bool {
        await answer(timeout: timeout) == .active
    }

    /// StoreKit's answer, `.unknown` when none came: `timeout` returned first or the caller was cancelled (#3349: the
    /// Deleted card offers **Manage Subscription** unless StoreKit definitely reports none).
    func answer(
        timeout: @escaping @Sendable () async -> Void = { try? await Task.sleep(for: bound) }
    ) async -> StoreKitSubscription {
        let id = lock.withLock {
            lastWaiter += 1
            return lastWaiter
        }
        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                guard join(id, continuation) else {
                    continuation.resume(returning: .unknown)
                    return
                }
                attach(Task {
                    await timeout()
                    self.leave(id)
                }, to: id)
            }
        } onCancel: {
            leave(id)
        }
    }

    /// One locked step: the caller becomes a waiter and joins the read in flight, or a new read starts for it when
    /// none runs or the one running is past `maxAge` (that one is cancelled and its answer dropped). A cancelled
    /// caller joins nothing: checked under the lock, so a cancel after the check finds the waiter in `leave`.
    private func join(_ id: UInt64, _ continuation: CheckedContinuation<StoreKitSubscription, Never>) -> Bool {
        let (joined, superseded): (Bool, Task<Void, Never>?) = lock.withLock {
            guard !Task.isCancelled else { return (false, nil) }
            waiters[id] = Waiter(continuation: continuation)
            let now = clock.uptime()
            if let running, now - running.startedAt < maxAge { return (true, nil) }
            let old = running?.task
            reads += 1
            let readID = reads
            running = Running(id: readID, startedAt: now, task: Task { [read] in
                let value = await read()
                self.finish(readID, value)
            })
            return (true, old)
        }
        superseded?.cancel()
        return joined
    }

    private func attach(_ timeout: Task<Void, Never>, to id: UInt64) {
        let answered = lock.withLock {
            guard waiters[id] != nil else { return true }
            waiters[id]?.timeout = timeout
            return false
        }
        if answered { timeout.cancel() }
    }

    /// The caller `id` stops waiting: no answer.
    private func leave(_ id: UInt64) {
        let waiter = lock.withLock { waiters.removeValue(forKey: id) }
        waiter?.timeout?.cancel()
        waiter?.continuation.resume(returning: .unknown)
    }

    /// The read `id` answered: every caller waiting gets `value`, unless a newer read replaced it.
    private func finish(_ id: UInt64, _ value: Bool) {
        let answered: [Waiter] = lock.withLock {
            guard running?.id == id else { return [] }
            running = nil
            defer { waiters = [:] }
            return Array(waiters.values)
        }
        for waiter in answered {
            waiter.timeout?.cancel()
            waiter.continuation.resume(returning: value ? .active : .inactive)
        }
    }
}
