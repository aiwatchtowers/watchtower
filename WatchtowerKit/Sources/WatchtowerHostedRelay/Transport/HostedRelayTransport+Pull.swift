import Foundation
import WatchtowerRelayProto
import WatchtowerSync

/// Server pages into the local buffer (R5): one pull in flight at a time, each zone paged from
/// its stored cursor, the cursor moving only with the page it covers; `TOKEN_EXPIRED` resyncs
/// the zone from 0 and deletes what the server forgot only after the resync's last page (R10).
/// Every page of a pull that started at 0 — a resync, or a zone's first pull — sets
/// `Changes.resync`, so the relay skips its tombstone floor on the middle pages (relay README
/// "Changes"); a pull from a stored cursor never does. A socket's pull comes from a zone event
/// the device's `HostedRelaySession` routed to this transport (its two zones only).
/// The owed zones are read at once (live link R6): their `changes` go out together, pipelined on the socket, the
/// data zone (the kinds' slices) first. A pull cancelled midway (the app left) keeps every page it stored: the next
/// pull reads each zone from its stored cursor.
extension HostedRelayTransport {
    /// Pulls `zones`, joining the pull in flight (which then pulls them too before it ends). `overHTTPS`: the pull,
    /// a joined one too, stops depending on the socket's answers from now to its end (`pull(only:overHTTPS:)`).
    func pullZones(_ zones: Set<CloudZoneID>, overHTTPS: Bool = false) async throws {
        // A pull cancelled by its caller ends without reading what it owes, its catch path clearing the owed set:
        // a new caller waits for it to end, then owes its zones to a fresh pull.
        while let ending = pullTask, ending.isCancelled {
            _ = await ending.result
        }
        zonesToPull.formUnion(zones)
        // A pull in flight starts the zone's lane again at once if its lane is done (`runLanes`).
        if pullTask != nil { wakeLanes() }
        let task = pullTask ?? startPull()
        if overHTTPS { pullOverHTTPS.fire() }
        // A caller cancelled (the app left mid-read, `HubSession.setActive(false)`) stops the pull it waits on.
        try await withTaskCancellationHandler {
            try await task.value
        } onCancel: {
            task.cancel()
        }
    }

    /// The new pull in flight, reading through the session until a caller asks for HTTPS.
    private func startPull() -> Task<Void, any Error> {
        pullOverHTTPS = Latch()
        let task = Task { try await self.drainPulls() }
        pullTask = task
        return task
    }

    /// A socket event's pull of `lanes`, started or joined without waiting for it (#2771): the zones are owed and the
    /// lanes woken (or a pull started) in this step on the actor, so the next event is delivered at once. A watcher
    /// per pull logs its failure; the end of the attach cancels the pull (`endAttach`), as it did while the event
    /// reader awaited it. A cancelled pull still ending is not waited on here either: the zones wait aside, and its
    /// watcher pulls them once it has ended (unless the socket went meanwhile).
    func pullForEvent(_ lanes: [CloudZoneID]) {
        // The earliest event still owed counts, through a deferral and a rescue alike (board #3119).
        let now = ContinuousClock.now
        for lane in lanes where eventOwedSince[lane] == nil { eventOwedSince[lane] = now }
        if let ending = pullTask, ending.isCancelled {
            zonesAfterCancelledPull.formUnion(lanes)
            guard afterCancelledPullWatcher == nil else { return }
            let token = afterCancelledPullToken
            afterCancelledPullWatcher = Task { [weak self] in
                _ = await ending.result
                await self?.pullAfterCancelledPull(token: token)
            }
            return
        }
        zonesToPull.formUnion(lanes)
        eventOwedZones.formUnion(lanes)
        let task: Task<Void, any Error>
        if let running = pullTask {
            wakeLanes()
            task = running
        } else {
            task = startPull()
        }
        guard eventPullWatchers[task] == nil else { return }
        let kind = Self.kind(lanes[0])
        eventPullWatchers[task] = Task { [weak self] in
            do {
                try await task.value
            } catch {
                Self.logger.error("relay pull after a zone event failed, \(kind, privacy: .public)")
            }
            await self?.forgetEventPullWatcher(task)
        }
    }

    private func pullAfterCancelledPull(token: Int) {
        // A watcher an ended attach left behind: the state belongs to the next attach's watcher.
        guard token == afterCancelledPullToken else { return }
        afterCancelledPullWatcher = nil
        let zones = zonesAfterCancelledPull
        zonesAfterCancelledPull = []
        guard !zones.isEmpty, !Task.isCancelled else { return }
        pullForEvent(CloudZoneID.allCases.filter(zones.contains))
    }

    private func forgetEventPullWatcher(_ task: Task<Void, any Error>) {
        eventPullWatchers[task] = nil
    }

    /// Why an event's records were not buffered in place of a read (board #3119: logged once per event).
    enum InlineRefusal: String {
        case recordless = "no records"
        case pullInFlight = "pull in flight"
        case held
        case unread = "first read or resync owed"
        case belowCursor = "below the cursor"
        case gap
        case deletion
        case attachment
        case notBuffered = "not buffered"
    }

    /// Buffers a zone event's own records in place of a `changes` read (live link R1); nil when `zone` needs no
    /// read for this event, else why it does. Only while no pull is in flight (a pull reads from the cursor this
    /// would move), no resync or first load is owed, and the transport is neither stopped nor held; an event at the cursor is
    /// already read, one below it is a read (the relay may have rebuilt the zone). The records must be the writes up to `seq`, contiguous by `record_seq`, starting no later
    /// than the cursor's next seq: any gap, a tombstone, a record-less event (a deletion, an over-budget save, a
    /// phone over its traffic budget, a folded buffer) is a read. So is a record with an attachment: the read
    /// downloads it. Synchronous on the actor: nothing runs between the cursor check and the page's transaction.
    func inlineRefusal(zone: CloudZoneID, seq: UInt64, records: [Relay_V1_Record]) -> InlineRefusal? {
        guard seq > 0 else { return .recordless }
        guard pullTask == nil else { return .pullInFlight }
        guard held() == nil else { return .held }
        do {
            let cursor = try store.relayCursor(zone: zone)
            guard cursor > 0, try !store.relayResyncPending(zone) else { return .unread }
            if seq == cursor { return nil }
            // Below the cursor is not a continuation (R3): the read tells a rebuilt zone (`TOKEN_EXPIRED`).
            guard seq > cursor else { return .belowCursor }
            guard !records.isEmpty else { return .recordless }
            if records.contains(where: \.deleted) { return .deletion }
            if records.contains(where: { !$0.attachmentID.isEmpty }) { return .attachment }
            guard let first = records.first?.recordSeq, first > 0, first <= cursor + 1,
                  records.enumerated().allSatisfy({ offset, record in record.recordSeq == first + UInt64(offset) }),
                  records.last?.recordSeq == seq
            else { return .gap }
            let changed = records.filter { $0.recordSeq > cursor }.map { Self.cloudRecord($0, zone: zone) }
            try store.bufferRelayPage(zone: zone, changed: changed, deleted: [], newSeq: seq, resync: false)
        } catch {
            Self.logger.error("relay inline records not buffered, reading instead, \(Self.kind(zone), privacy: .public)")
            return .notBuffered
        }
        engineFetchedHandler?()
        return nil
    }

    /// Pulls the owed zones until none is owed and no lane runs, each zone in its own lane (#2771). A zone owed while
    /// its lane runs is read again as soon as that lane ends, even while another zone's lane still runs: the mailbox
    /// (the Mac's heartbeat copy) never waits for an overnight data-zone tail. One zone never has two lanes at once
    /// (each lane pages from the cursor the other would move). The last check and the end of the pull are one step on
    /// the actor, so a caller that joins is always served. A zone that fails does not stop the lanes already running;
    /// after it only a zone a new event owes starts a lane, and only beside one still running (`runLanes`). The pull
    /// then throws the first failure, clearing what is still owed. A zone an event owes that got no lane (it
    /// joined the last lane running, or came as that lane ended) gets one fresh pull, as the event's own read: the
    /// failed lane is not retried, so a zone that keeps failing is read again only on its next event. A cancelled
    /// pull (the socket went, the app left) starts none, and the events of an ended attach owe nothing (`endAttach`).
    private func drainPulls() async throws {
        var buffered = false
        var failure: (any Error)?
        // Leaving the lanes' task group may suspend: a zone owed then is read by another round, not dropped.
        repeat {
            let round = await runLanes()
            buffered = buffered || round.buffered
            failure = round.failure
        } while failure == nil && !zonesToPull.isEmpty
        if failure != nil { zonesToPull.removeAll() }
        let rescued = failure != nil && !Task.isCancelled ? eventOwedZones : []
        eventOwedZones = []
        // A zone read again below, or waiting aside for a cancelled pull to end, keeps its event's time.
        eventOwedSince = eventOwedSince.filter { rescued.contains($0.key) || zonesAfterCancelledPull.contains($0.key) }
        pullTask = nil
        traffic.logPass(to: Self.logger)
        if buffered { engineFetchedHandler?() }
        if !rescued.isEmpty {
            pullForEvent(CloudZoneID.allCases.filter(rescued.contains))
        }
        if let failure { throw failure }
    }

    /// Runs a lane for every owed zone without one until none is owed and none runs; whether any buffered, and the
    /// first failure. Only the starts are in order (the data zone first): each lane's first request is handed over for
    /// sending before the next lane starts. While a lane runs, a waker child waits for `pullZones` to owe a zone, so a
    /// zone owed after its own lane ended starts again without waiting for the others. After a failure the same holds
    /// only for a zone a socket event owes (the Mac's next heartbeat copy, its first read failed, does not wait for a
    /// long data zone): a zone only a fetch owes stays owed until the pull ends, and so does any zone once no lane
    /// runs. A cancelled pull starts no new lane: what it still owes is its failure.
    private func runLanes() async -> (buffered: Bool, failure: (any Error)?) {
        laneWakeOwed = false
        return await withTaskGroup(of: (CloudZoneID, Result<Bool, any Error>)?.self) { group in
            var running: Set<CloudZoneID> = []
            // When each running lane's event came (board #3119), for the wait logged as the lane ends.
            var eventSince: [CloudZoneID: ContinuousClock.Instant] = [:]
            var waking = false
            var buffered = false
            var failure: (any Error)?
            while true {
                for zone in CloudZoneID.allCases where zonesToPull.contains(zone) && !running.contains(zone) {
                    if Task.isCancelled {
                        failure = failure ?? CancellationError()
                        break
                    }
                    // Past a refused zone, not out of the pass: the next one may be an event's.
                    guard failure == nil || (!running.isEmpty && eventOwedZones.contains(zone)) else { continue }
                    zonesToPull.remove(zone)
                    eventOwedZones.remove(zone)
                    eventSince[zone] = eventOwedSince.removeValue(forKey: zone)
                    if let since = eventSince[zone] { laneTookEvent?(zone, since) }
                    running.insert(zone)
                    let started = Latch()
                    group.addTask {
                        defer { started.fire() }
                        do {
                            let pulled = try await HostedRelayClient.$submitted.withValue({ started.fire() }, operation: {
                                try await self.pullZone(zone)
                            })
                            return (zone, .success(pulled))
                        } catch {
                            return (zone, .failure(error))
                        }
                    }
                    await started.wait()
                }
                if running.isEmpty {
                    // Ending the waker suspends, and a caller may owe a zone meanwhile: check again after it.
                    if waking {
                        wakeLanes()
                        _ = await group.next()
                        waking = false
                        continue
                    }
                    // The start pass started nothing, without suspending: the pull ends in this step.
                    break
                }
                if !waking {
                    group.addTask { await self.waitForOwedZone(); return nil }
                    waking = true
                }
                guard let next = await group.next() else { break }
                guard let (zone, result) = next else {
                    waking = false
                    continue
                }
                running.remove(zone)
                Self.logEventWait(zone, since: eventSince.removeValue(forKey: zone), result)
                switch result {
                case .success(let pulled): buffered = buffered || pulled
                case .failure(let error): failure = failure ?? error
                }
            }
            laneWakeOwed = false
            return (buffered, failure)
        }
    }

    /// A read a socket event asked for that ended a second or more after the event (board #3119): the event's wait
    /// for its zone's lane (a long read of the same zone ahead of it) plus the read. Kinds and numbers only.
    private static func logEventWait(_ zone: CloudZoneID, since: ContinuousClock.Instant?, _ result: Result<Bool, any Error>) {
        guard let since else { return }
        let waited = ContinuousClock.now - since
        guard waited >= .seconds(1) else { return }
        let ms = HostedRelayConnection.ms(waited)
        let outcome = if case .success = result { "read" } else { "failed" }
        logger.info("relay event to read \(kind(zone), privacy: .public): \(outcome, privacy: .public) in \(ms, privacy: .public) ms")
    }

    /// The waker's wait: returns at once for a wake that came before it.
    private func waitForOwedZone() async {
        if laneWakeOwed {
            laneWakeOwed = false
            return
        }
        await withCheckedContinuation { laneWake = $0 }
    }

    /// Wakes the pull's waker, or leaves the wake for it if it is not waiting yet.
    private func wakeLanes() {
        if let wake = laneWake {
            laneWake = nil
            wake.resume()
        } else {
            laneWakeOwed = true
        }
    }

    /// Pages `zone` from its cursor to the end; true when it buffered anything. Each run's outcome is noted as its
    /// zone's latest (`zoneRunOutcomes`, board #3119): read, or not (a resync on hold skipped it, or stalled now).
    /// A run that throws notes nothing (its pull fails).
    private func pullZone(_ zone: CloudZoneID) async throws -> Bool {
        zoneRuns += 1
        let run = zoneRuns
        let pulled = try await pageZone(zone)
        if run > zoneRunOutcomes[zone]?.run ?? 0 { zoneRunOutcomes[zone] = (run, pulled.read) }
        return pulled.buffered
    }

    /// `pullZone`'s pages: whether it buffered anything, and whether it read the zone to its end (false: a stalled
    /// resync's hold skipped it, or the resync stalled now). A cancelled pull stores no page past the cancel.
    private func pageZone(_ zone: CloudZoneID) async throws -> (buffered: Bool, read: Bool) {
        try gate()
        if try store.relayResyncStalled(zone) {
            // A stall from an earlier process holds too, from now.
            let until = resyncHolds[zone] ?? holdResync(zone)
            guard clock.now() >= until else { return (false, false) }
            try store.beginRelayResync(zone)
        }
        var resync = try store.relayResyncPending(zone)
        var since = try store.relayCursor(zone: zone)
        var isLoad = try store.relayResyncIsLoad(zone)
        var restarted = false
        if !resync, since == 0 {
            // A zone's first pull is a load like a resync: persisted, so a failure midway or a restart shows it
            // as unfinished (`dataLoadComplete`) and the next pull resumes it from the stored cursor.
            try store.beginRelayResync(zone, load: true)
            (resync, isLoad) = (true, true)
        }
        var fromZero = resync || since == 0
        var buffered = false
        while true {
            var request = Relay_V1_Changes()
            request.zone = zoneName(zone)
            request.sinceSeq = since
            request.limit = Self.pageLimit
            request.resync = fromZero
            energy?.record(zone == .data ? .dataZonePoll : .relayZonePoll)
            // The pass this page belongs to, read before it is requested: a resync starting while the page's
            // attachments download makes all of them the old pass's (`reportProgress`).
            let generation = store.relayResyncGeneration(zone)
            let page: Relay_V1_ChangesResult
            do {
                page = try await call(zone) { try await self.session.changes(request, overHTTPS: self.pullOverHTTPS) }
            } catch HostedRelayError.server(code: .tokenExpired, _) where since > 0 {
                if resync, isLoad, !restarted {
                    // A load, not a resync after TOKEN_EXPIRED: the first pull restarts from 0 at once, as it
                    // always did (once per pull; a second refusal stalls like a resync).
                    restarted = true
                    try store.beginRelayResync(zone, load: true)
                    (fromZero, since) = (true, 0)
                    continue
                }
                if resync {
                    // The relay refused a flagged middle page of the resync (README: a `since_seq`
                    // above the zone's seq still expires, e.g. a zone rebuilt mid-resync): starting
                    // again at once could stall at the same page.
                    try store.markRelayResyncStalled(zone)
                    holdResync(zone)
                    Self.logger.error("relay resync stalled partway, held, \(Self.kind(zone), privacy: .public)")
                    return (buffered, false)
                }
                Self.logger.info("relay pull: token expired, resyncing \(Self.kind(zone), privacy: .public)")
                try store.beginRelayResync(zone)
                (resync, fromZero, since) = (true, true, 0)
                continue
            }
            try Task.checkCancellation()
            recordPageTraffic(page)
            if page.more, page.newSeq <= since {
                Self.logger.error("relay pull: a page that does not move, \(Self.kind(zone), privacy: .public)")
                throw HostedRelayError.undecodable(status: 200)
            }
            var changed: [CloudRecord] = []
            var deleted = page.deleted
            for record in page.changed {
                if record.deleted {
                    deleted.append(record.name)
                } else {
                    changed.append(try await incoming(record, zone: zone, generation: generation))
                }
            }
            try store.bufferRelayPage(zone: zone, changed: changed, deleted: deleted, newSeq: page.newSeq, resync: resync)
            if !changed.isEmpty || !deleted.isEmpty {
                buffered = true
                // After the page's transaction: the stored page is what the phone may show while the rest downloads.
                // Every zone, named: a mailbox page carries the Mac's heartbeat copy (#2771).
                pageBufferedHandler?(zone)
            }
            since = page.newSeq
            if !page.more { break }
        }
        if resync {
            let gone = try store.finishRelayResync(zone)
            if !gone.isEmpty {
                Self.logger.info("relay resync: \(gone.count) records gone, \(Self.kind(zone), privacy: .public)")
                buffered = true
            }
        }
        await resubscribeIfRefused(zone)
        return (buffered, true)
    }

    /// The replica has a sweep pending and wants the whole data zone again (a route return onto a store whose
    /// cursor is above 0): starts a load from 0 unless one is running (it is resumed at its cursor, so a restart
    /// midway does not begin again). Nothing to do while the cursor is 0: the first pull is the load.
    nonisolated public func restartDataLoadIfIdle() throws {
        if try store.relayResyncPending(.data) { return }
        guard try store.relayCursor(zone: .data) > 0 else { return }
        try store.beginRelayResync(.data, load: true)
    }

    /// The next pull reads `zone` from 0 again, as a `TOKEN_EXPIRED` resync does (what the server no longer holds
    /// leaves the buffer at its end): for a reader that must see what an earlier consumer of this store read and
    /// compacted (relay client Phase 3 Task 12, the drain of a mailbox the phone left).
    public func readFromStart(_ zone: CloudZoneID) throws {
        try store.beginRelayResync(zone)
    }

    /// Pulls only `zones`, without flushing the plain send queue first (`pull()` flushes and pulls both): the drain
    /// of a mailbox the phone left reads that mailbox alone, so a refusal of the data zone never stops it, and sends
    /// nothing the store still has queued (relay client Phase 3 Task 12). Throws as `pull()` does.
    /// `overHTTPS`: for a caller that cannot wait out a socket that is open and answers nothing (30 s, then the
    /// session resends over HTTPS): the pull's reads go over HTTPS. A pull in flight is joined, never doubled: a read
    /// it already waits for on the socket is asked over HTTPS too and the first answer is its page, so that pull's
    /// other callers get the same pages, sooner. Cursors, gate and page apply are the same either way.
    public func pull(only zones: Set<CloudZoneID>, overHTTPS: Bool = false) async throws {
        try gate()
        try await pullZones(zones, overHTTPS: overHTTPS)
    }

    /// Whether a socket is open now with the data zone subscribed: a new data record then comes inside its event.
    nonisolated public var dataSocketLive: Bool {
        session.isSubscribed(dataZone)
    }

    /// Holds the stalled resync of `zone` for `resyncStallHold`; returns the deadline.
    @discardableResult
    private func holdResync(_ zone: CloudZoneID) -> Date {
        let until = clock.now().addingTimeInterval(Self.resyncStallHold)
        resyncHolds[zone] = until
        return until
    }

    /// A server record as the buffer keeps it (R7: the writer's clock is `serverAt`; no author),
    /// its attachment downloaded to the stash first, except an attachment this device uploaded
    /// itself (a recording: nothing on the phone reads it back) or one gone by the download
    /// (`download` answers nil): those records are kept without a file (#1469). Each attachment that came back is
    /// progress (`reportProgress`) when it is new ground; a gone one downloaded nothing and is not. `generation`: the
    /// store's resync generation when the page was requested.
    private func incoming(_ record: Relay_V1_Record, zone: CloudZoneID, generation: UInt64) async throws -> CloudRecord {
        guard !record.attachmentID.isEmpty,
              try !store.isRelayOwnAttachment(record.attachmentID, name: record.name, zone: zone) else {
            return Self.cloudRecord(record, zone: zone)
        }
        let asset = try await download(record, zone: zone)
        if asset != nil { reportProgress(record.recordSeq, zone: zone, generation: generation) }
        return Self.cloudRecord(record, zone: zone, asset: asset)
    }

    /// Calls `progressHandler` for a download past the zone's mark and raises the mark (#2771). A page that fails
    /// on one attachment keeps its cursor, so the next pull downloads the same records again: below the mark, they
    /// are not progress, and a page stuck that way reports nothing. The mark starts over once per resync start
    /// (the store's `relayResyncGeneration`), never per pull: a resync reads the zone from 0 again, which is real
    /// progress, while a resync still pending after a failed page keeps its generation and its mark. `generation` is
    /// the one the page was requested under: when a resync started since, the page's downloads belong to the pass it
    /// replaced and are dropped, the new pass's mark untouched.
    private func reportProgress(_ seq: UInt64, zone: CloudZoneID, generation: UInt64) {
        guard generation == store.relayResyncGeneration(zone) else { return }
        var mark = progressMarks[zone] ?? (generation: generation, seq: 0)
        if mark.generation != generation { mark = (generation, 0) }
        guard seq > mark.seq else { return }
        progressMarks[zone] = (generation, seq)
        progressHandler?()
    }

    /// The relay's `Record` as a `CloudRecord` of `zone` (pages and conflicts).
    static func cloudRecord(_ record: Relay_V1_Record, zone: CloudZoneID, asset: URL? = nil) -> CloudRecord {
        let at = Date(timeIntervalSince1970: TimeInterval(record.clientModifiedAtMs) / 1000)
        return CloudRecord(
            recordName: record.name, zone: zone, kind: WireKind.envelope, modifiedAt: at, payload: record.envelope,
            assetFileURL: asset, origin: RecordOrigin(author: nil, serverAt: at), recordSeq: record.recordSeq)
    }

    /// Counts a `changes` page that came back (the debug meter; nothing in Release).
    private func recordPageTraffic(_ page: Relay_V1_ChangesResult) {
        #if DEBUG
        traffic.recordPage(bytes: (try? page.serializedData().count) ?? 0)
        #endif
    }

    /// Re-reads `zone` after a refused write (R6, R8); a failure is only logged.
    func reread(_ zone: CloudZoneID) async {
        do {
            try await pullZones([zone])
        } catch {
            Self.logger.error("relay re-read after a refused write failed, \(Self.kind(zone), privacy: .public)")
        }
    }
}
