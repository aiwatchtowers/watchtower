import Foundation
import WatchtowerSync

/// #2771 (spec 2026-12-09-relay-heartbeat-first-design, "Phone — app"): the heartbeat the screens read, and whether the
/// phone's load of the Mac's data is still moving.
///
/// `loadProgressAt`'s writers, all on the main actor, so one at a time:
/// - `noteForegroundLoad` (the app became active): now — a fresh grace, so a load cut by the background or a cycle
///   that failed last evening never carries its old time into the morning;
/// - `noteLoadStarted` (a fetch cycle begins): now, only while nil — a cycle starting while it is set, or one that
///   fails, leaves it, so a streak of failing cycles with no page counts from its last real progress and hits
///   `ReplicaFreshness.catchUpLimit`;
/// - `noteLoadProgress` (every page the pull stored, data or mailbox, and every new attachment within one): now;
/// - the fetch cycle's success (`performFetch`): nil.
/// The last write wins. Every write but the clear is "now", so order matters only against the clear: a page or an
/// attachment reported after it (its main-actor hop landing late) starts a new grace, which ages out by the cap if no
/// load follows. In memory only: after a relaunch it is nil until the launch's fetch cycle begins.
extension HubSession {
    /// Reads the Mac's heartbeat from the replica into `heartbeat`, merged with the mailbox stamp
    /// (`ReplicaStore.heartbeat(from:store:)`). A read that fails keeps the last one: the fetch itself succeeded.
    /// A moved stamp is told (`onHeartbeatMoved`), whichever read saw it: a mailbox peek, a page apply, a fetch's end.
    func readHeartbeat() {
        let last = heartbeat?.updatedAt
        do {
            heartbeat = try store.reader.read { [store] db in
                try ReplicaStore.heartbeat(from: db, store: store)
            }
        } catch {
            Self.logger.error("heartbeat read failed: \(String(describing: error), privacy: .public)")
        }
        if heartbeat?.updatedAt != last { onHeartbeatMoved?() }
    }

    func noteForegroundLoad() {
        loadProgressAt = now()
    }

    func noteLoadStarted() {
        if loadProgressAt == nil { loadProgressAt = now() }
    }

    func noteLoadProgress() {
        loadProgressAt = now()
        noteFirstLoadMoved()
    }

    /// A page the relay pull stored while it may still read more: the load moved; a data page reaches the screens
    /// (`applyPulledPage`), a mailbox page may carry the Mac's heartbeat copy (`peekMailboxHeartbeat`).
    func pageBuffered(_ zone: CloudZoneID) async {
        noteLoadProgress()
        switch zone {
        case .data: await applyPulledPage()
        case .relay: await peekMailboxHeartbeat()
        }
    }

    /// Takes the Mac's heartbeat stamp from the mailbox page just stored (`RelayFeed.peekHeartbeat`, which never
    /// throws and moves no token) and reads the merged heartbeat, while the app is active. The models observing the
    /// `heartbeat` kind re-read on their own. Pages stored during a peek are covered by one more round, not one each;
    /// its pair is its own, so a relay page during a data apply is never folded into that apply (which reads no
    /// mailbox).
    func peekMailboxHeartbeat() async {
        guard isActive, !stopped else { return }
        guard !heartbeatPeekRunning else {
            heartbeatPeekOwed = true
            return
        }
        heartbeatPeekRunning = true
        defer { heartbeatPeekRunning = false }
        repeat {
            heartbeatPeekOwed = false
            await feed.peekHeartbeat()
            // The app may have left or the session stopped during the peek: the screens are not touched then.
            guard isActive, !stopped else { return }
            readHeartbeat()
            refreshFirstLoad()
        } while heartbeatPeekOwed
    }
}
