import CloudKit
import Foundation

/// The direct `CKDatabase` calls a fetch waits on (the zone poll, the phone's zone check, the deletes of the mailbox
/// records it settled and the read of one's current copy), ended by `stop()`:
/// `CKSyncEngine.cancelOperations()` does not reach them, so a call the server never answers would hold the pull, and
/// whoever waits for it (a phone's route move), for good.
extension CloudKitTransport {
    /// What an ended call throws: the transport was stopped, so the server's answer, if one still comes, is unread.
    struct StoppedDirectCall: Error {}

    /// Runs `call`, ending the wait when the transport stops first. The call's task is cancelled then, but the wait
    /// does not depend on the call honouring it: its late result is dropped here, before anything reads or stores it.
    ///
    /// `directCalls` has three writers, all on this actor: this registers the wait, the call's own end and `stop()`
    /// (`endDirectCalls`) each remove it. Whoever removes it resumes it, so it resumes once; the loser finds nothing.
    /// The caller's own cancel only reaches the call, whose end then resumes the wait.
    func untilStopped<Value: Sendable>(_ call: @escaping @Sendable () async throws -> Value) async throws -> Value {
        guard !isStopped else { throw StoppedDirectCall() }
        let id = UUID()
        // Actor-isolated: its body runs after this job suspends, so the wait is registered before it can end. A stop may
        // still come in between; then the call is not made.
        let work = Task {
            guard self.directCalls[id] != nil else { throw StoppedDirectCall() }
            return try await call()
        }
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                directCalls[id] = {
                    work.cancel()
                    continuation.resume(throwing: StoppedDirectCall())
                }
                Task {
                    let result = await work.result
                    guard self.directCalls.removeValue(forKey: id) != nil else { return }
                    continuation.resume(with: result)
                }
            }
        } onCancel: {
            work.cancel()
        }
    }

    /// `stop()`'s part, with `isStopped` already set, so no call registers after it.
    func endDirectCalls() {
        let running = directCalls.values
        directCalls = [:]
        for end in running { end() }
    }
}
