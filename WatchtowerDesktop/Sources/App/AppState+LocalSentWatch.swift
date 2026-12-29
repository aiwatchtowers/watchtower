import GRDB

extension AppState {
    /// The notice when ticked data starts going to Claude or Codex: the
    /// previous watch stopped, a new one polling.
    func initLocalSentWatch(dbPool: DatabasePool) {
        localSentWatch?.stop()
        let watch = LocalSentWatch(dbPool: dbPool)
        localSentWatch = watch
        watch.start()
    }
}
