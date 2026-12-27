import GRDB
import WatchtowerCore

extension AppState {
    func startMeetingReminders(dbPool: DatabasePool) {
        let center = MeetingReminderCenter(dbPool: dbPool, recorderCenter: meetingRecorderCenter)
        meetingReminderCenter = center
        center.start()
    }

    func startDigestWatcher(dbPool: DatabasePool) {
        Task {
            let granted = await NotificationService.shared.requestPermission()
            guard granted else { return }
            let watcher = DigestWatcher(dbPool: dbPool)
            self.digestWatcher = watcher
            watcher.start()
        }
    }
}
