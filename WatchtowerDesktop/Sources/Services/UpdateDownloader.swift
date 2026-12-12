import Foundation
import os
import WatchtowerCore

/// One self-update download (`UpdateService.downloadUpdate`) over its own
/// `URLSession`, so the delegate sees every chunk: `onProgress` gets the
/// bytes as they arrive (throttled by `UpdateDownloadProgress.record`), and a
/// watchdog cancels a transfer that has not received a byte for the stall
/// limit, throwing `Stalled`. A slow transfer that keeps moving runs to the
/// end: the per-resource timeout is a day, far past a 120 MB zip at a few
/// KB/s.
final class UpdateDownloader: NSObject, URLSessionDownloadDelegate, @unchecked Sendable {
    /// No byte arrived for the stall limit.
    struct Stalled: Error {}

    /// The server answered the download with a non-2xx status.
    struct Refused: LocalizedError {
        let status: Int
        var errorDescription: String? { UpdateWindowCopy.downloadRefused(status: status) }
    }

    /// How often the watchdog looks at the last activity.
    static let watchdogTick: Duration = .seconds(5)

    /// The session configuration of a real download: ephemeral, with the
    /// idle timeout as a backstop behind the watchdog and a day for the
    /// whole transfer.
    static func configuration(stallLimit: Duration = UpdateDownloadProgress.stallLimit) -> URLSessionConfiguration {
        let configuration = URLSessionConfiguration.ephemeral
        let seconds = Double(stallLimit.components.seconds) + Double(stallLimit.components.attoseconds) / 1e18
        configuration.timeoutIntervalForRequest = 2 * seconds
        configuration.timeoutIntervalForResource = 24 * 60 * 60
        return configuration
    }

    private struct State {
        var progress: UpdateDownloadProgress
        var continuation: CheckedContinuation<URLResponse, Error>?
        /// A completion that arrived before the continuation was stored.
        var early: Result<URLResponse, Error>?
        /// Moving the finished file failed (the delegate cannot throw).
        var moveError: Error?
        var stalled = false
    }

    private let destination: URL
    private let onProgress: @MainActor @Sendable (UpdateDownloadProgress) -> Void
    private let state: OSAllocatedUnfairLock<State>
    private let now: @Sendable () -> SuspendingClock.Instant

    private init(
        destination: URL,
        now: @escaping @Sendable () -> SuspendingClock.Instant,
        onProgress: @escaping @MainActor @Sendable (UpdateDownloadProgress) -> Void
    ) {
        self.destination = destination
        self.now = now
        self.onProgress = onProgress
        state = OSAllocatedUnfairLock(initialState: State(progress: UpdateDownloadProgress(start: now())))
    }

    /// Downloads `request` to `destination` (replacing a file there) and
    /// returns the final byte counts. Throws `Stalled`, `Refused` on a
    /// non-2xx answer (nothing left at `destination`), or the transfer's
    /// error. Cancelling the calling task cancels the transfer. `now` is the
    /// clock the stall is measured on; a test passes one that moves only
    /// with the bytes it serves.
    @discardableResult
    static func download(
        _ request: URLRequest,
        to destination: URL,
        configuration: URLSessionConfiguration = UpdateDownloader.configuration(),
        stallLimit: Duration = UpdateDownloadProgress.stallLimit,
        watchdogTick: Duration = UpdateDownloader.watchdogTick,
        now: @escaping @Sendable () -> SuspendingClock.Instant = { .now },
        onProgress: @escaping @MainActor @Sendable (UpdateDownloadProgress) -> Void
    ) async throws -> UpdateDownloadProgress {
        try Task.checkCancellation()
        let downloader = UpdateDownloader(destination: destination, now: now, onProgress: onProgress)
        let response = try await downloader.run(
            request, configuration: configuration, stallLimit: stallLimit, watchdogTick: watchdogTick
        )
        if let http = response as? HTTPURLResponse, !(200..<300).contains(http.statusCode) {
            try? FileManager.default.removeItem(at: destination)
            throw Refused(status: http.statusCode)
        }
        return downloader.state.withLock { $0.progress }
    }

    private func run(
        _ request: URLRequest,
        configuration: URLSessionConfiguration,
        stallLimit: Duration,
        watchdogTick: Duration
    ) async throws -> URLResponse {
        let queue = OperationQueue()
        queue.maxConcurrentOperationCount = 1
        // The session retains its delegate until invalidated.
        let session = URLSession(configuration: configuration, delegate: self, delegateQueue: queue)
        defer { session.finishTasksAndInvalidate() }
        let task = session.downloadTask(with: request)

        let watchdog = Task.detached { [state, now] in
            while true {
                do { try await Task.sleep(for: watchdogTick) } catch { return }
                let stalled = state.withLock { current in
                    if current.progress.isStalled(at: now(), limit: stallLimit) { current.stalled = true }
                    return current.stalled
                }
                if stalled {
                    task.cancel()
                    return
                }
            }
        }
        defer { watchdog.cancel() }

        do {
            return try await withTaskCancellationHandler {
                try await withCheckedThrowingContinuation { continuation in
                    // A completion that beat us here (a cancel before the
                    // task ran) resumes at once instead of being lost.
                    let early: Result<URLResponse, Error>? = state.withLock { current in
                        if let early = current.early { return early }
                        current.continuation = continuation
                        return nil
                    }
                    if let early {
                        continuation.resume(with: early)
                    } else {
                        task.resume()
                    }
                }
            } onCancel: {
                task.cancel()
            }
        } catch {
            if state.withLock({ $0.stalled }) { throw Stalled() }
            throw error
        }
    }

    // MARK: - URLSessionDownloadDelegate

    func urlSession(
        _ session: URLSession,
        downloadTask: URLSessionDownloadTask,
        didWriteData bytesWritten: Int64,
        totalBytesWritten: Int64,
        totalBytesExpectedToWrite: Int64
    ) {
        let snapshot: UpdateDownloadProgress? = state.withLock { current in
            current.progress.record(received: totalBytesWritten, expected: totalBytesExpectedToWrite, at: now())
                ? current.progress : nil
        }
        guard let snapshot else { return }
        let onProgress = onProgress
        Task { @MainActor in onProgress(snapshot) }
    }

    /// The temporary file is gone once this returns: move it now.
    func urlSession(_ session: URLSession, downloadTask: URLSessionDownloadTask, didFinishDownloadingTo location: URL) {
        do {
            let fm = FileManager.default
            try? fm.removeItem(at: destination)
            try fm.moveItem(at: location, to: destination)
        } catch {
            state.withLock { $0.moveError = error }
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        let result: Result<URLResponse, Error>
        if let error = error ?? state.withLock({ $0.moveError }) {
            result = .failure(error)
        } else if let response = task.response {
            result = .success(response)
        } else {
            result = .failure(URLError(.badServerResponse))
        }
        let continuation = state.withLock { current in
            defer { current.continuation = nil }
            if current.continuation == nil { current.early = result }
            return current.continuation
        }
        continuation?.resume(with: result)
    }
}
