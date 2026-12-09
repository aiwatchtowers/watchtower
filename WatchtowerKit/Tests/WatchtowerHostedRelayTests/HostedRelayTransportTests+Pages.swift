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
    /// The data zone's buffered names each time the page handler fired, read inside the handler.
    private func recordPages(_ transport: HostedRelayTransport, store: TransportStore) async -> OSAllocatedUnfairLock<[[String]]> {
        let pages = OSAllocatedUnfairLock<[[String]]>(initialState: [])
        await transport.setPageBufferedHandler { [store] in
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
