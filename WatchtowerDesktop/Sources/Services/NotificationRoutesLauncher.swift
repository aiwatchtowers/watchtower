import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

/// Wires the notification rules to one database (the app's one call,
/// `AppState.startNotificationRoutes`):
/// 1. the legacy importer — first, so its overlay is in place before the
///    store's first read wakes a decision waiting for the rules (the update
///    banner); it retries in the session until the import lands;
/// 2. the routes store, reading `dbPool` and following `watcher`'s
///    `notifications.watch`;
/// 3. the service's emitter: Mac-detected notices reach the phone through
///    `notifications.emit`.
///
/// A second start (the database reopened) stops the previous importer first.
@MainActor
final class NotificationRoutesLauncher {
    static let shared = NotificationRoutesLauncher()

    /// The running importer; nil before the first start.
    private(set) var importer: LegacyNotificationImporter?

    func start(
        dbPool: DatabasePool,
        watcher: TowerClient?,
        tower: any TowerSending,
        store: NotificationRoutesStore = .shared,
        service: NotificationService = .shared,
        defaults: UserDefaults = .standard
    ) {
        importer?.stop()
        let importer = LegacyNotificationImporter(store: store, tower: tower, defaults: defaults) {
            try dbPool.read(NotificationQueries.load)
        }
        importer.start()
        self.importer = importer
        store.start(dbPool: dbPool, tower: watcher)
        service.setEmitter(TowerNoticeEmitter(tower: tower))
    }
}
