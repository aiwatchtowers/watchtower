import Foundation
import os
@testable import WatchtowerHostedRelay
import WatchtowerHostedRelayTesting
import WatchtowerRelayProto
@testable import WatchtowerSync
import XCTest

/// #2758: a pull with many pages (a night's backlog) tells the phone after each page it stored, so the screens show
/// what came while the rest still downloads; the engine-fetched signal still comes once, at the pull's end.
extension HostedRelayTransportTests {
    /// The data zone's buffered names each time the page handler fired for a data page, read inside the handler.
    private func recordPages(_ transport: HostedRelayTransport, store: TransportStore) async -> OSAllocatedUnfairLock<[[String]]> {
        let pages = OSAllocatedUnfairLock<[[String]]>(initialState: [])
        await transport.setPageBufferedHandler { [store] zone in
            guard zone == .data else { return }
            let names = (try? store.changes(in: .data, since: nil).changed.map(\.recordName)) ?? []
            pages.withLock { $0.append(names) }
        }
        return pages
    }

    func testEachStoredPageIsAnnouncedBeforeThePullEnds() async throws {
        let (mac, phone) = try await hub()
        for name in ["a", "b", "c"] { try await macSave(mac, dataZone(mac), name) }
        var limits = try relay.limits
        limits.changesPageBytes = 1
        try relay.limits = limits
        let store = try TransportStore.inMemory()
        let (transport, log) = try await makeTransport(phone, mac: mac, store: store)
        let pages = await recordPages(transport, store: store)

        try await transport.pull()

        XCTAssertEqual(pages.withLock { $0 }, [["a"], ["a", "b"], ["a", "b", "c"]], "one call per page, the page already stored")
        XCTAssertEqual(log.fetches, 1, "the engine is told once, at the end")
    }

    func testAnInterruptedPullAnnouncesThePagesItStored() async throws {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        let zone = dataZone(mac)
        for name in ["a", "b", "c"] { try await macSave(mac, zone, name) }
        var limits = try relay.limits
        limits.changesPageBytes = 1
        try relay.limits = limits
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let pages = await recordPages(transport, store: store)
        intercepting.answer { request in
            if case .changes(let changes) = request.op, changes.zone == zone, changes.sinceSeq == 1 {
                throw URLError(.networkConnectionLost)
            }
            return nil
        }

        do {
            try await transport.pull()
            XCTFail("the interrupted pull did not throw")
        } catch {}

        XCTAssertEqual(pages.withLock { $0 }, [["a"]], "the page stored before the failure is announced")
    }

    func testAPullThatStoresNothingAnnouncesNoPage() async throws {
        let (mac, phone) = try await hub()
        try await macSave(mac, dataZone(mac), "a")
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        try await transport.pull()
        let pages = await recordPages(transport, store: store)

        try await transport.pull()

        XCTAssertEqual(pages.withLock { $0 }, [], "an empty page is not announced")
    }

    func testARelayZonePageIsNotAnnounced() async throws {
        let (mac, phone) = try await hub()
        try await macSave(mac, mailbox(mac, phone), "m")
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let pages = await recordPages(transport, store: store)

        try await transport.pull()

        XCTAssertEqual(try store.changes(in: .relay, since: nil).changed.map(\.recordName), ["m"], "the mailbox page is stored")
        XCTAssertEqual(pages.withLock { $0 }, [], "the replica reads only the data zone")
    }
}

/// #2771: a page names its zone (the phone reads a mailbox page mid-pull too), and each attachment a page downloads
/// past the zone's high-water mark is progress, so a slow page of large files still shows the load moving. The mark
/// starts over once per resync start, never per pull: a page that fails on one attachment every cycle re-downloads
/// the same records and reports nothing.
extension HostedRelayTransportTests {
    /// The handlers' calls in order: "progress" per reported attachment, "page:<zone>" per buffered page.
    private func recordProgress(_ transport: HostedRelayTransport) async -> OSAllocatedUnfairLock<[String]> {
        let calls = OSAllocatedUnfairLock<[String]>(initialState: [])
        await transport.setPageBufferedHandler { zone in calls.withLock { $0.append("page:\(zone.rawValue)") } }
        await transport.setProgressHandler { calls.withLock { $0.append("progress") } }
        return calls
    }

    private func progressCount(_ calls: OSAllocatedUnfairLock<[String]>) -> Int {
        calls.withLock { $0.filter { $0 == "progress" }.count }
    }

    /// The Mac saves one record per name in `zone`, each with its own attachment.
    private func macSaveWithAttachments(_ mac: HostedRelayClient, _ zone: String, _ names: [String]) async throws {
        for name in names {
            let attachment = try await macUpload(mac, zone, Data(name.utf8))
            try await macSave(mac, zone, name, attachmentID: attachment)
        }
    }

    /// An intercepting backend whose every third blob GET answers 404 (the attachment stays live): with three
    /// attachments on the page, the third fails the page on every pull.
    private func hubFailingEveryThirdDownload() async throws -> (HostedRelayClient, HostedRelayClient, InterceptingRelayHTTP) {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        return (mac, phone, try XCTUnwrap(http))
    }

    private func failEveryThirdDownload(_ intercepting: InterceptingRelayHTTP) {
        let gets = OSAllocatedUnfairLock(initialState: 0)
        intercepting.download { _ in
            let count = gets.withLock { count -> Int in
                count += 1
                return count
            }
            return count.isMultiple(of: 3) ? 404 : nil
        }
    }

    func testMailboxPageFiresTheHandlerWithItsZone() async throws {
        let (mac, phone) = try await hub()
        try await macSave(mac, mailbox(mac, phone), "m")
        let store = try TransportStore.inMemory()
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)

        try await transport.pull()

        XCTAssertEqual(calls.withLock { $0 }, ["page:\(CloudZoneID.relay.rawValue)"], "the mailbox page, with its zone")
    }

    func testEachNewAttachmentReportsProgress() async throws {
        let (mac, phone) = try await hub()
        try await macSaveWithAttachments(mac, dataZone(mac), ["a", "b", "c"])
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)

        try await transport.pull()

        XCTAssertEqual(
            calls.withLock { $0 }, ["progress", "progress", "progress", "page:\(CloudZoneID.data.rawValue)"],
            "one call per downloaded attachment, before the page is stored")
    }

    func testRefetchedAttachmentsAfterAFailedPageAreNotProgress() async throws {
        let (mac, phone, intercepting) = try await hubFailingEveryThirdDownload()
        try await macSaveWithAttachments(mac, dataZone(mac), ["a", "b", "c"])
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)
        failEveryThirdDownload(intercepting)

        do {
            try await transport.pull()
            XCTFail("the 404 on a live attachment did not fail the page")
        } catch HostedRelayError.undecodable(status: 404) {}
        XCTAssertEqual(progressCount(calls), 2, "the two attachments before the failure are new ground")

        do {
            try await transport.pull()
            XCTFail("the 404 on a live attachment did not fail the page")
        } catch HostedRelayError.undecodable(status: 404) {}
        XCTAssertEqual(progressCount(calls), 2, "the same records downloaded again are not progress")
    }

    func testResyncResetsTheProgressMark() async throws {
        let (mac, phone) = try await hub()
        try await macSaveWithAttachments(mac, dataZone(mac), ["a", "b", "c"])
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)
        try await transport.pull()
        XCTAssertEqual(progressCount(calls), 3)

        try await transport.readFromStart(.data)
        try await transport.pull()

        XCTAssertEqual(progressCount(calls), 6, "a resync reads the zone from the start again: real progress")
    }

    func testDataLoadRestartResetsTheProgressMark() async throws {
        let (mac, phone) = try await hub()
        try await macSaveWithAttachments(mac, dataZone(mac), ["a", "b", "c"])
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)
        try await transport.pull()
        XCTAssertEqual(progressCount(calls), 3)

        try transport.restartDataLoadIfIdle()
        try await transport.pull()

        XCTAssertEqual(progressCount(calls), 6, "a restarted load reads the zone from the start again")
    }

    func testTokenExpiredMidPullResetsTheMark() async throws {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        let zone = dataZone(mac)
        try await macSaveWithAttachments(mac, zone, ["a", "b", "c"])
        var limits = try relay.limits
        limits.changesPageBytes = 1
        try relay.limits = limits
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)
        try await transport.pull()
        XCTAssertEqual(progressCount(calls), 3)
        let cursor = try store.relayCursor(zone: .data)
        try await macSaveWithAttachments(mac, zone, ["d", "e"])
        // The pull from the stored cursor reads d, then the relay refuses its second page once.
        let refused = OSAllocatedUnfairLock(initialState: false)
        intercepting.answer { request in
            guard case .changes(let changes) = request.op, changes.zone == zone, changes.sinceSeq > cursor,
                  refused.withLock({ done in defer { done = true }; return !done })
            else { return nil }
            var error = Relay_V1_Error()
            error.code = .tokenExpired
            var response = Relay_V1_Response()
            response.error = error
            return response
        }

        try await transport.pull()

        XCTAssertTrue(refused.withLock { $0 }, "the second page was refused")
        XCTAssertEqual(progressCount(calls), 3 + 1 + 5, "d, then a to e again from 0 within the same pull")
    }

    func testResyncFailingTwiceOnOneAttachmentIsNotProgress() async throws {
        let (mac, phone, intercepting) = try await hubFailingEveryThirdDownload()
        try await macSaveWithAttachments(mac, dataZone(mac), ["a", "b", "c"])
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)
        try await transport.pull()
        XCTAssertEqual(progressCount(calls), 3)
        try await transport.readFromStart(.data)
        failEveryThirdDownload(intercepting)

        do {
            try await transport.pull()
            XCTFail("the 404 on a live attachment did not fail the page")
        } catch HostedRelayError.undecodable(status: 404) {}
        XCTAssertEqual(progressCount(calls), 3 + 2, "the resync's first pass is new ground up to the failure")

        do {
            try await transport.pull()
            XCTFail("the 404 on a live attachment did not fail the page")
        } catch HostedRelayError.undecodable(status: 404) {}
        XCTAssertEqual(progressCount(calls), 3 + 2, "the pending resync keeps its mark: its second pass is not progress")
        XCTAssertTrue(try store.relayResyncPending(.data), "the resync is still owed")
    }

    func testAGoneAttachmentIsNotProgress() async throws {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        let zone = dataZone(mac)
        try await macSaveWithAttachments(mac, zone, ["a"])
        let gone = try await macUpload(mac, zone, Data("b".utf8))
        try await macSave(mac, zone, "b", attachmentID: gone)
        // The relay answers NOT_FOUND for b's attachment: gone, b is kept without a file.
        intercepting.answer { request in
            guard case .getDownload(let download) = request.op, download.attachmentID == gone else { return nil }
            var error = Relay_V1_Error()
            error.code = .notFound
            var response = Relay_V1_Response()
            response.error = error
            return response
        }
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)

        try await transport.pull()

        XCTAssertEqual(progressCount(calls), 1, "only a's download came back")
        let mark = await transport.progressMarks[.data]
        XCTAssertEqual(mark?.seq, 1, "the gone record does not raise the mark")

        try await macSaveWithAttachments(mac, zone, ["c"])
        try await transport.pull()
        XCTAssertEqual(progressCount(calls), 2, "a later real download past the mark counts")
    }

    func testADownloadThatOutlivesItsResyncIsNotProgress() async throws {
        var http: InterceptingRelayHTTP?
        let (mac, phone) = try await hub { base in
            let intercepting = InterceptingRelayHTTP(base)
            http = intercepting
            return intercepting
        }
        let intercepting = try XCTUnwrap(http)
        try await macSaveWithAttachments(mac, dataZone(mac), ["a", "b", "c"])
        let store = try TransportStore(path: try storePath())
        let (transport, _) = try await makeTransport(phone, mac: mac, store: store)
        let calls = await recordProgress(transport)
        try await transport.pull()
        try await transport.readFromStart(.data)
        let started = store.relayResyncGeneration(.data)
        // A new resync starts while the page's second blob GET is in flight: that download and the third, both of
        // the old pass's page, are not the new pass's progress.
        let gets = OSAllocatedUnfairLock(initialState: 0)
        intercepting.download { [store] _ in
            let count = gets.withLock { count -> Int in
                count += 1
                return count
            }
            if count == 2 { try? store.beginRelayResync(.data) }
            return nil
        }

        try await transport.pull()

        XCTAssertEqual(store.relayResyncGeneration(.data), started + 1, "the resync started mid-download")
        XCTAssertEqual(progressCount(calls), 3 + 1, "the old page's downloads after the resync started are dropped")
        let mark = await transport.progressMarks[.data]
        XCTAssertEqual(mark?.generation, started, "the new resync has no mark")
        XCTAssertEqual(mark?.seq, 1)
    }
}
