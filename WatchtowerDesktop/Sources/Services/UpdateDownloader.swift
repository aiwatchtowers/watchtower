import Foundation
import os
import WatchtowerCore

/// One self-update download (`UpdateService.downloadUpdate`) over its own
/// `URLSession`, so the delegate sees every chunk: `onProgress` gets the
/// bytes as they arrive (throttled by `UpdateDownloadProgress.record`), and a
/// watchdog cancels a transfer that has not received a byte for
/// `UpdateDownloadProgress.stallLimit`, throwing `Stalled`. A slow transfer
/// that keeps moving runs to the end: the per-resource timeout is a day, not
/// the default week but far past a 120 MB zip at a few KB/s.
final class UpdateDownloader: NSObject, URLSessionDownloadDelegate, @unchecked Sendable {
    /// No byte arrived for `UpdateDownloadProgress.stallLimit`.
    struct Stalled: Error {}

    /// How often the watchdog looks at the last activity.
    static let watchdogTick: Duration = .seconds(5)

    private struct State {
        var progress: UpdateDownloadProgress
        var continuation: CheckedContinuation<URLResponse, Error>?
        /// Moving the finished file failed (the delegate cannot throw).
        var moveError: Error?
        var stalled = false
    }

    private let destination: URL
    private let onProgress: @MainActor @Sendable (UpdateDownloadProgress) -> Void
    private let state: OSAllocatedUnfairLock<State>

    private init(destination: URL, onProgress: @escaping @MainActor @Sendable (UpdateDownloadProgress) -> Void) {
        self.destination = destination
        self.onProgress = onProgress
        state = OSAllocatedUnfairLock(initialState: State(progress: UpdateDownloadProgress(start: .now)))
    }

    /// Downloads `request` to `destination` (replacing a file there). Throws
    /// `Stalled`, the transfer's error, or `UpdateError.httpError` on a
    /// non-2xx answer. Cancelling the calling task cancels the transfer.
    static func download(
        _ request: URLRequest,
        to destination: URL,
        onProgress: @escaping @MainActor @Sendable (UpdateDownloadProgress) -> Void
    ) async throws {
        let response = try await UpdateDownloader(destination: destination, onProgress: onProgress).run(request)
        if let http = response as? HTTPURLResponse, !(200..<300).contains(http.statusCode) {
            try? FileManager.default.removeItem(at: destination)
            throw UpdateError.httpError(http.statusCode)
        }
    }

    private func run(_ request: URLRequest) async throws -> URLResponse {
        let configuration = URLSessionConfiguration.ephemeral
        // The watchdog reports a stall first; this is only the backstop.
        configuration.timeoutIntervalForRequest = UpdateDownloadProgress.stallLimit * 2
        configuration.timeoutIntervalForResource = 24 * 60 * 60
        let queue = OperationQueue()
        queue.maxConcurrentOperationCount = 1
        // The session retains its delegate until invalidated.
        let session = URLSession(configuration: configuration, delegate: self, delegateQueue: queue)
        defer { session.finishTasksAndInvalidate() }
        let task = session.downloadTask(with: request)

        let watchdog = Task.detached { [state] in
            while true {
                do { try await Task.sleep(for: Self.watchdogTick) } catch { return }
                let stalled = state.withLock { current in
                    if current.progress.isStalled(at: .now) { current.stalled = true }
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
                    state.withLock { $0.continuation = continuation }
                    task.resume()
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
            current.progress.record(received: totalBytesWritten, expected: totalBytesExpectedToWrite, at: .now)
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
        let (continuation, moveError) = state.withLock { current in
            defer { current.continuation = nil }
            return (current.continuation, current.moveError)
        }
        if let error = error ?? moveError {
            continuation?.resume(throwing: error)
        } else if let response = task.response {
            continuation?.resume(returning: response)
        } else {
            continuation?.resume(throwing: URLError(.badServerResponse))
        }
    }
}
