import Foundation

/// A transport with a lifecycle and live events: what the phone drives beyond
/// plain save / delete / changes. `CloudSyncTransport` stays three requirements;
/// this is the optional surface.
public protocol LiveTransport: CloudSyncTransport, Sendable {
    func start() async
    func stop() async
    func sendNow() async
    func pull() async throws
    /// `pull`, saying whether it read every zone (board #3119): `.held` when it returned without reading one (a
    /// throttle, no engine, a zone's read on hold), so the return's numbers never claim a read that did not run.
    func pullReporting() async throws -> PullReach
    func fetchForPush(since: Date, grace: TimeInterval, pollOnFallback: Bool) async throws
    func availability() async -> CloudAvailability
    func setEventHandler(_ handler: (@Sendable (TransportEvent) -> Void)?) async
    func setAccountResetHandler(_ handler: (@Sendable () -> Void)?) async
    func setEngineFetchedHandler(_ handler: (@Sendable () -> Void)?) async
    /// Fired after each page a pull stored, while the pull may still have pages to read (#2758): what came so far can
    /// reach the screens before a long backlog ends. `setEngineFetchedHandler`'s signal still comes at the pull's end.
    /// Fired for every zone's page, with that zone (#2771: a mailbox page carries the Mac's heartbeat copy).
    func setPageBufferedHandler(_ handler: (@Sendable (CloudZoneID) -> Void)?) async
    /// Fired after each attachment a pull downloaded past the ground it already reported (#2771): a page of large
    /// files can take minutes before it is stored, and the phone shows the load still moving meanwhile.
    func setProgressHandler(_ handler: (@Sendable () -> Void)?) async
    /// The app became active (live link R6): bring the live connection up before the return's fetch reads.
    func wake() async
}

/// Whether a pull read every zone (`LiveTransport.pullReporting`).
public enum PullReach: Sendable, Equatable {
    /// Every zone was read to its end.
    case read
    /// At least one zone was not read: the transport held the read (a CloudKit throttle or no engine, a relay
    /// resync on hold after a stall).
    case held
}

extension LiveTransport {
    /// A transport that never holds a read: `pull`, then `.read`.
    public func pullReporting() async throws -> PullReach {
        try await pull()
        return .read
    }

    /// Nothing to wake: a transport with no socket of its own (CloudKit).
    public func wake() async {}

    /// No pages to announce: CloudKit's fetch runs end in one `setEngineFetchedHandler` signal.
    public func setPageBufferedHandler(_ handler: (@Sendable (CloudZoneID) -> Void)?) async {}

    /// No downloads within a page to report: CloudKit fetches assets with their records.
    public func setProgressHandler(_ handler: (@Sendable () -> Void)?) async {}
}
