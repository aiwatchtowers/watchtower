import Foundation
import GRDB
import WatchtowerCore

/// The two notification calls `DigestWatcher.poll()` depends on, pulled out
/// as a protocol so tests can inject a spy instead of exercising the real
/// `UNUserNotificationCenter` — which requires a proper app bundle and
/// crashes when it's missing one, e.g. under `swift test`.
protocol DigestWatcherNotifying: NoticeEmitOnly {
    func sendDecisionNotification(ideaID: Int, title: String)
    func sendBriefingNotification(briefingID: Int, attentionCount: Int)
}

extension NotificationService: DigestWatcherNotifying {}

@MainActor
@Observable
final class DigestWatcher {
    private var watchTask: Task<Void, Never>?
    private let dbPool: DatabasePool
    private let notificationService: DigestWatcherNotifying
    private let routes: NotificationRouting
    private let now: () -> Date
    private var lastCheckedDecisionID: Int
    private var lastCheckedBriefingID: Int

    /// At most this many decision banners per poll on the Mac; the rest are
    /// consumed there (still emitted for the phone).
    static let maxDecisionNotices = 5

    init(
        dbPool: DatabasePool,
        notificationService: DigestWatcherNotifying = NotificationService.shared,
        routes: NotificationRouting = NotificationRoutesStore.shared,
        now: @escaping () -> Date = Date.init
    ) {
        self.dbPool = dbPool
        self.notificationService = notificationService
        self.routes = routes
        self.now = now
        self.lastCheckedDecisionID = UserDefaults.standard.integer(forKey: "lastCheckedDecisionID")
        self.lastCheckedBriefingID = UserDefaults.standard.integer(forKey: "lastCheckedBriefingID")
    }

    func start() {
        // Initialize lastCheckedDecisionID if first run
        if lastCheckedDecisionID == 0 {
            do {
                let maxID = try dbPool.read { db in
                    try IdeaQueries.maxDecisionID(db)
                }
                lastCheckedDecisionID = maxID
                UserDefaults.standard.set(maxID, forKey: "lastCheckedDecisionID")
            } catch {
                // Will start from 0
            }
        }

        if lastCheckedBriefingID == 0 {
            do {
                let maxID = try dbPool.read { db in
                    try BriefingQueries.maxID(db)
                }
                lastCheckedBriefingID = maxID
                UserDefaults.standard.set(maxID, forKey: "lastCheckedBriefingID")
            } catch {}
        }

        watchTask?.cancel()
        watchTask = Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { break }
                self.poll()
                try? await Task.sleep(for: .seconds(60))
            }
        }
    }

    func stop() {
        watchTask?.cancel()
        watchTask = nil
    }

    /// Each new decision and briefing goes through the routes' Mac
    /// decision: delivered, it is posted (and emitted); refused, it is
    /// emitted for the phone only. A Mac pause holds the kind back (its
    /// watermark stays put, so what arrived meanwhile is posted once the
    /// pause ends); any other refusal consumes it, never replayed.
    func poll() {
        let at = now()
        let decisionGate = routes.decision(.briefingDecision, .mac, now: at)
        let briefingGate = routes.decision(.briefingReady, .mac, now: at)

        do {
            let newDecisions = try dbPool.read { db in
                try IdeaQueries.fetchNewDecisionsSince(db, afterID: lastCheckedDecisionID)
            }
            // The cap is the Mac's banner cap: past it a decision is still
            // emitted for the phone (deviation 13), never posted on the Mac.
            for (index, idea) in newDecisions.enumerated() {
                if decisionGate.deliver, index < Self.maxDecisionNotices {
                    notificationService.sendDecisionNotification(ideaID: idea.id, title: idea.title)
                } else {
                    notificationService.emitOnly(
                        kind: .briefingDecision,
                        request: NotificationService.decisionRequest(ideaID: idea.id, title: idea.title))
                }
            }
            if decisionGate.reason != .paused, let last = newDecisions.last {
                lastCheckedDecisionID = last.id
                UserDefaults.standard.set(lastCheckedDecisionID, forKey: "lastCheckedDecisionID")
            }
        } catch {
            print("[DigestWatcher] decision poll error: \(error.localizedDescription)")
        }

        do {
            let newBriefings = try dbPool.read { db in
                try BriefingQueries.fetchNewSince(db, afterID: lastCheckedBriefingID)
            }
            for briefing in newBriefings {
                let attention = briefing.parsedAttention.count
                if briefingGate.deliver {
                    notificationService.sendBriefingNotification(briefingID: briefing.id, attentionCount: attention)
                } else {
                    notificationService.emitOnly(
                        kind: .briefingReady,
                        request: NotificationService.briefingRequest(briefingID: briefing.id, attentionCount: attention))
                }
            }
            if briefingGate.reason != .paused, let last = newBriefings.last {
                lastCheckedBriefingID = last.id
                UserDefaults.standard.set(lastCheckedBriefingID, forKey: "lastCheckedBriefingID")
            }
        } catch {
            print("[DigestWatcher] briefing poll error: \(error.localizedDescription)")
        }
    }
}
