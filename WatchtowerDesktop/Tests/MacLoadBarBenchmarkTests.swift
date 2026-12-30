import os
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The app's CPU time for the bottom bar's group (mac load look spec §2.1):
/// 120 reads, which is the bar's 10 minutes at one read every 5 s, each with
/// new numbers, so every read redraws the group. Measured is the whole test
/// process: the tower client with its JSON, the model, SwiftUI's update of
/// the real `StatusBarView` and its drawing into a bitmap. Not in it: the
/// socket's system calls (`BenchmarkGetOverSocket` has both ends of them) and
/// the window server's compositing, which is not the app's CPU time.
///
/// It prints a `BENCH …` line and runs only with `WT_BENCH=1`; nothing is
/// asserted about the time, so a loaded machine cannot fail it.
@MainActor
final class MacLoadBarBenchmarkTests: XCTestCase {
    /// A daemon whose every answer differs from the one before in all three numbers.
    private final class Tower: TowerTransport {
        private let asked = OSAllocatedUnfairLock(initialState: 0)

        var gets: Int { asked.withLock { $0 } }

        func call(_ request: Request) async throws -> Response {
            switch request.command {
            case "tower.hello":
                return try ok(request, HelloResponse(interfaceVersion: InterfaceVersion.current, build: "test", syncPaused: false, noSync: false))
            case "mac_load.get":
                let read = asked.withLock { count -> Int in
                    count += 1
                    return count
                }
                let gigabyte: Int64 = 1 << 30
                return try ok(request, MacLoadState(
                    enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: Double(5 + read * 7 % 90),
                    memUsed: Int64(8 + read * 5 % 50) * gigabyte, memTotal: 64 * gigabyte, memPressure: "normal",
                    diskFree: Int64(100 + read * 11 % 800) * 1_000_000_000, diskTotal: 1_000_000_000_000))
            default:
                return Response(id: request.id, status: .refused)
            }
        }

        func watch(_ request: Request) -> AsyncThrowingStream<ChangedEvent, Error> {
            AsyncThrowingStream { $0.finish(throwing: TowerTransportError.down) }
        }

        private func ok(_ request: Request, _ value: some Encodable) throws -> Response {
            Response(id: request.id, status: .ok, result: try RawJSON(data: JSONEncoder().encode(value)))
        }
    }

    /// A window that says it is on screen and is never ordered in.
    private final class StubWindow: NSWindow {
        override var isVisible: Bool { true }
        override var occlusionState: NSWindow.OcclusionState { .visible }
    }

    /// User and system CPU time of this process, all threads.
    private static func cpuSeconds() -> Double {
        var usage = rusage()
        getrusage(RUSAGE_SELF, &usage)
        func seconds(_ time: timeval) -> Double { Double(time.tv_sec) + Double(time.tv_usec) / 1e6 }
        return seconds(usage.ru_utime) + seconds(usage.ru_stime)
    }

    func testTheBarsTenMinutesOfReads() async throws {
        try XCTSkipUnless(ProcessInfo.processInfo.environment["WT_BENCH"] == "1", "benchmark only")
        let reads = 120
        let clock = TowerTestClock()
        let tower = Tower()
        let model = MacLoadModel.over(tower, clock: clock)

        let suite = "MacLoadBarBenchmarkTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defaults.set(true, forKey: "macLoad.showInStatusBar")
        let path = FileManager.default.temporaryDirectory.appendingPathComponent("watchtower-macload-bench-\(UUID().uuidString).yaml")
        try "mac_load: {enabled: true}".write(to: path, atomically: true, encoding: .utf8)
        let app = AppState.isolated()
        app.sharedConfig = ConfigService(configPath: path.path)
        app.macLoad = model
        app.followMacLoadSwitch(model)

        let area = NSRect(x: 0, y: 0, width: 1_100, height: 40)
        let view = NSHostingView(rootView: StatusBarView().environment(app).defaultAppStorage(defaults))
        let window = StubWindow(contentRect: area, styleMask: [], backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = view
        addTeardownBlock { @MainActor in
            window.contentView = nil
            UserDefaults().removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: path)
        }

        // The group appears and asks once: turns, not time, and not measured.
        for _ in 0..<2_000 where tower.gets == 0 {
            view.layoutSubtreeIfNeeded()
            await Task.yield()
        }
        XCTAssertEqual(tower.gets, 1, "the bar never asked")

        func draw() throws -> NSBitmapImageRep {
            view.layoutSubtreeIfNeeded()
            let bitmap = try XCTUnwrap(view.bitmapImageRepForCachingDisplay(in: area))
            view.cacheDisplay(in: area, to: bitmap)
            return bitmap
        }

        // One run is no measurement: the same 10 minutes several times over,
        // so the spread shows.
        let rounds = 7
        var spent: [Double] = []
        var read = 0
        for _ in 1...rounds {
            var pictures = Set<Data>()
            var checking = 0.0 // the test's own work on a picture, taken out
            let started = Self.cpuSeconds()
            for _ in 1...reads {
                read += 1
                // The answer is in and the bar sleeps until its next read.
                await clock.waitForSleeper(at: .seconds(5 * read))
                let bitmap = try draw()
                let before = Self.cpuSeconds()
                pictures.insert(try XCTUnwrap(bitmap.tiffRepresentation))
                checking += Self.cpuSeconds() - before
                clock.advance(by: .seconds(5))
            }
            // The last read of the round is asked for and answered inside it.
            await clock.waitForSleeper(at: .seconds(5 * (read + 1)))
            spent.append(Self.cpuSeconds() - started - checking)
            // The numbers on screen changed with the reads: a round that draws one picture measured nothing.
            XCTAssertGreaterThan(pictures.count, reads / 2)
        }

        XCTAssertEqual(tower.gets, rounds * reads + 1)
        let sorted = spent.sorted()
        print("BENCH mac-load-bar: \(reads) reads a round, cpu s a round: "
            + spent.map { String(format: "%.3f", $0) }.joined(separator: " "))
        print(String(
            format: "BENCH mac-load-bar: min %.3f, median %.3f, max %.3f s; median %.2f ms a read",
            sorted[0], sorted[rounds / 2], sorted[rounds - 1], sorted[rounds / 2] / Double(reads) * 1_000))
    }
}
