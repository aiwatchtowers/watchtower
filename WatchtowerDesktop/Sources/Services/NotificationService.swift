import Foundation
import os
import UserNotifications
import WatchtowerCore

/// FNV-1a hash for stable, collision-resistant notification identifiers.
private func fnv1aHash(_ string: String) -> UInt64 {
    var hash: UInt64 = 14_695_981_039_346_656_037
    for byte in string.utf8 {
        hash ^= UInt64(byte)
        hash &*= 1_099_511_628_211
    }
    return hash
}

/// Every Watchtower notification on the Mac goes through here. Each `send*`
/// names its `NotificationKind`; `post` adds it when the routes deliver it on
/// the Mac, and independently hands every phone-capable, non-hub-native
/// notice to the hub's outbox (`notifications.emit`), which alone decides for
/// the phone (deviation 13). Only `sendTestNotification` skips the routes.
///
/// `@unchecked Sendable`: the emit state sits behind a lock; the routes, the
/// center, `UserDefaults` and the `@Sendable` clock are safe to share.
final class NotificationService: @unchecked Sendable {
    static let shared = NotificationService()

    /// `UserDefaults` key of the last failed emit's time; a successful emit
    /// removes it. The Notifications screen shows it while a phone is linked.
    static let lastEmitFailureKey = "notifications.lastEmitFailureAt"

    /// How many emitted keys are remembered: a notice a center re-detects on
    /// every poll (held while the Mac is paused) is emitted once.
    static let rememberedEmits = 512

    private struct EmitState {
        var emitter: NoticeEmitting?
        var emitted: Set<String> = []
        var emittedOrder: [String] = []
        var pending: [Int: Task<Void, Never>] = [:]
        var nextPending = 0

        /// Remembers `key`; false when it was already emitted.
        mutating func remember(_ key: String) -> Bool {
            guard emitted.insert(key).inserted else { return false }
            emittedOrder.append(key)
            if emittedOrder.count > NotificationService.rememberedEmits {
                emitted.remove(emittedOrder.removeFirst())
            }
            return true
        }
    }

    private let routes: NotificationRouting
    private let center: NotificationPosting
    private let defaults: UserDefaults
    private let now: @Sendable () -> Date
    private let rulesWait: Duration
    private let emitState: OSAllocatedUnfairLock<EmitState>

    /// `rulesWait`: how long a one-off decision (the update banner) waits
    /// for the rules' first read before it decides with the defaults.
    init(
        routes: NotificationRouting = NotificationRoutesStore.shared,
        center: NotificationPosting = .live,
        emitter: NoticeEmitting? = nil,
        defaults: UserDefaults = .standard,
        rulesWait: Duration = .seconds(10),
        now: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.routes = routes
        self.center = center
        self.defaults = defaults
        self.rulesWait = rulesWait
        self.now = now
        emitState = OSAllocatedUnfairLock(initialState: EmitState(emitter: emitter))
    }

    /// The emitter from now on (the app's tower, once it has one); nil stops
    /// emitting.
    func setEmitter(_ emitter: NoticeEmitting?) {
        emitState.withLock { $0.emitter = emitter }
    }

    /// When the last emit failed, if no emit has succeeded since.
    static func lastEmitFailure(_ defaults: UserDefaults = .standard) -> Date? {
        defaults.object(forKey: lastEmitFailureKey) as? Date
    }

    // MARK: - Meeting notification categories

    static let meetingReminderCategoryID = "meeting_reminder"
    static let meetingStopCategoryID = "meeting_stop_recording"
    static let joinActionID = "meeting_join"
    static let joinRecordActionID = "meeting_join_record"
    static let stopRecordingActionID = "meeting_stop_recording_action"

    /// Registers the meeting notification action categories. Called once at
    /// app launch, next to the delegate installation in `WatchtowerApp.init`
    /// (`setNotificationCategories` replaces the whole set — these are the
    /// only categories the app uses).
    static func registerMeetingCategories() {
        let join = UNNotificationAction(identifier: joinActionID, title: "Join", options: [.foreground])
        let joinRecord = UNNotificationAction(identifier: joinRecordActionID, title: "Join + Record", options: [.foreground])
        let reminder = UNNotificationCategory(
            identifier: meetingReminderCategoryID,
            actions: [join, joinRecord],
            intentIdentifiers: []
        )
        let stopAction = UNNotificationAction(identifier: stopRecordingActionID, title: "Stop recording", options: [])
        let stopCategory = UNNotificationCategory(
            identifier: meetingStopCategoryID,
            actions: [stopAction],
            intentIdentifiers: []
        )
        UNUserNotificationCenter.current().setNotificationCategories([reminder, stopCategory])
    }

    // MARK: - The gate

    /// The routes' Mac decision for `kind` now.
    func macDecision(_ kind: NotificationKind) -> NotificationDecision {
        routes.decision(kind, .mac, now: now())
    }

    /// Adds `request` when the routes deliver `kind` on the Mac (a pause
    /// silences every kind, locked ones included: NOTIFY-01, NOTIFY-02), and
    /// emits it for the phone whatever the Mac decided. `emitKey` (nil =
    /// `request.identifier`) is for a notice whose identifier is a Mac
    /// "replace" id, reused on purpose so a newer banner replaces an older
    /// one: each occurrence then needs its own key, or the outbox keeps only
    /// the first (`INSERT OR IGNORE`).
    private func post(_ request: UNNotificationRequest, kind: NotificationKind, emitKey: String? = nil) {
        if macDecision(kind).deliver { center.add(request) }
        emit(kind: kind, request: request, key: emitKey ?? request.identifier)
    }

    /// Hands `request` to the hub's outbox without posting it on the Mac:
    /// key `request.identifier`, so the later `post` of a held notice is the
    /// same row. A hub-native or Mac-only kind is not emitted; a key already
    /// emitted is not emitted again. Never blocks: the emit runs in a task, a
    /// failure is logged as a code and recorded under `lastEmitFailureKey`,
    /// and is not retried.
    func emitOnly(kind: NotificationKind, request: UNNotificationRequest) {
        emit(kind: kind, request: request, key: request.identifier)
    }

    private func emit(kind: NotificationKind, request: UNNotificationRequest, key: String) {
        guard kind.info.phoneCapable, !kind.info.hubNative else { return }
        let title = request.content.title
        let body = request.content.body
        let deeplink = kind.deeplink
        emitState.withLock { state in
            guard let emitter = state.emitter, state.remember(key) else { return }
            state.nextPending += 1
            let id = state.nextPending
            state.pending[id] = Task.detached { [weak self] in
                do {
                    try await emitter.emit(key: key, kind: kind, title: title, body: body, deeplink: deeplink)
                    self?.emitEnded(id, failure: nil)
                } catch {
                    self?.emitEnded(id, failure: (error as? NoticeEmitError)?.code ?? "failed")
                }
            }
        }
    }

    private func emitEnded(_ id: Int, failure code: String?) {
        if let code {
            defaults.set(now(), forKey: Self.lastEmitFailureKey)
            NSLog("NotificationService: notice not sent to iPhone (%@)", code)
        } else {
            defaults.removeObject(forKey: Self.lastEmitFailureKey)
        }
        emitState.withLock { _ = $0.pending.removeValue(forKey: id) }
    }

    /// Returns once no emit is under way (a test seam).
    func emitsSettled() async {
        while let task = emitState.withLock({ $0.pending.values.first }) {
            await task.value
        }
    }

    func requestPermission() async -> Bool {
        do {
            return try await UNUserNotificationCenter.current()
                .requestAuthorization(options: [.alert, .sound, .badge])
        } catch {
            return false
        }
    }

    // MARK: - Requests the holding centers build at detection

    /// A new decision landed in the ledger (`ideas.kind = 'decision'`) —
    /// cross-source: Slack digest, Gmail, Jira, or meeting recap, wherever
    /// the consolidator mined it from. `ideaID` is already a stable, unique
    /// per-decision id, so no text hash is needed for a stable identifier.
    static func decisionRequest(ideaID: Int, title: String) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = "New decision"
        content.body = title
        content.sound = .default
        content.userInfo = ["ideaId": ideaID, "type": "decision"]
        return UNNotificationRequest(identifier: "decision-\(ideaID)", content: content, trigger: nil)
    }

    /// One identifier per briefing row, so the notice a pause held is the
    /// same one (and the same emit key) once it is posted.
    static func briefingRequest(briefingID: Int, attentionCount: Int) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = "Morning Briefing Ready"
        content.body = attentionCount > 0
            ? "\(attentionCount) items need attention"
            : "Your daily briefing is ready"
        content.sound = .default
        content.userInfo = ["type": "briefing"]
        return UNNotificationRequest(identifier: "briefing-\(briefingID)", content: content, trigger: nil)
    }

    /// A Claude plan limit is close or will be hit before its reset; a click
    /// opens Usage → Claude plan. One identifier per (kind, limit, window).
    static func planUsageRequest(_ notice: PlanUsageNotice) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = String(notice.title.prefix(200))
        content.body = String(notice.body.prefix(200))
        content.sound = .default
        content.userInfo = ["type": "plan_usage"]
        return UNNotificationRequest(identifier: notice.identifier, content: content, trigger: nil)
    }

    /// An account's data purge was scheduled or is done (board #601); a click
    /// opens the account's connection in Settings. One identifier per row and
    /// state (`AccountPurgeNoticePolicy`).
    static func accountPurgeRequest(_ notice: AccountPurgeNotice) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = String(notice.title.prefix(200))
        content.body = String(notice.body.prefix(200))
        content.sound = .default
        content.userInfo = ["type": "account_purge", "source": notice.source]
        return UNNotificationRequest(identifier: notice.identifier, content: content, trigger: nil)
    }

    /// Pre-meeting reminder. With a conference link the push carries the
    /// Join / Join + Record action category; without one it is plain. The
    /// dedup key (event id + start time) makes the identifier stable, so a
    /// re-poll can never double-post the same reminder.
    static func meetingReminderRequest(
        eventID: String, title: String, body: String, conferenceURL: String, dedupKey: String
    ) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        content.sound = .default
        content.userInfo = [
            "type": "meeting_reminder",
            "eventId": eventID,
            "eventTitle": title,
            "conferenceUrl": conferenceURL
        ]
        if !conferenceURL.isEmpty {
            content.categoryIdentifier = meetingReminderCategoryID
        }
        return UNNotificationRequest(
            identifier: "meeting-reminder-\(fnv1aHash(dedupKey))", content: content, trigger: nil)
    }

    /// "Meeting ended — still recording" push with a Stop-recording action.
    /// The dedup key embeds the 10-minute repeat-window index, so each window
    /// posts a fresh notification.
    static func stopRecordingRequest(eventID: String, title: String, dedupKey: String) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = "Meeting ended — still recording"
        content.body = title
        content.sound = .default
        content.userInfo = ["type": "meeting_stop_recording", "eventId": eventID]
        content.categoryIdentifier = meetingStopCategoryID
        return UNNotificationRequest(identifier: "meeting-stop-\(fnv1aHash(dedupKey))", content: content, trigger: nil)
    }

    /// Workbench activity (spec §6.5). The identifier comes from the policy and
    /// is stable per event, so a re-post replaces rather than stacks; the
    /// payload deep-links to the workbench pane (`NotificationDelegate.route`).
    static func workbenchRequest(_ notice: WorkbenchNotice) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = notice.title
        content.body = String(notice.body.prefix(200))
        content.sound = .default
        // Pre-rename `type`/`projectId` values: delivered pushes still route (spec 2026-10-02 A1).
        var info: [String: Any] = [
            // A proposal's card lives in the Inbox strip, not on the project page.
            "type": notice.kind == .actionAwaitsApproval ? "agent_action" : "project",
            "projectId": notice.route.projectID,
            "pane": notice.route.pane.rawValue
        ]
        if let subject = notice.route.subjectID { info["subjectId"] = subject }
        if let ask = notice.route.askID { info[NotificationForwarding.workbenchAskIDKey] = ask }
        content.userInfo = info
        return UNNotificationRequest(identifier: notice.identifier, content: content, trigger: nil)
    }

    // MARK: - Senders

    func sendDecisionNotification(ideaID: Int, title: String) {
        post(Self.decisionRequest(ideaID: ideaID, title: title), kind: .briefingDecision)
    }

    func sendTestNotification() {
        let content = UNMutableNotificationContent()
        content.title = "Watchtower"
        content.body = "Notifications are working!"
        content.sound = .default
        content.userInfo = ["type": "test"]

        let request = UNNotificationRequest(
            identifier: "test-\(Int(now().timeIntervalSince1970))",
            content: content,
            trigger: nil
        )
        // Not `post`: the test push ignores every rule, a pause included.
        center.add(request)
    }

    func sendBriefingNotification(briefingID: Int, attentionCount: Int) {
        post(Self.briefingRequest(briefingID: briefingID, attentionCount: attentionCount), kind: .briefingReady)
    }

    /// One push per update version (`UpdateService.noteAvailable` keeps the
    /// memo); clicking it opens the Software Update window. Returns whether
    /// the memo may be written: true once the system accepted the request,
    /// or when the routes turned it off or quiet hours dropped it (both
    /// consume it); false while the Mac is paused, so the memo stays
    /// unwritten and the push comes once notifications are back on. The
    /// launch's check can run before the rules are read: it waits for them
    /// (at most `rulesWait`, then decides with the defaults, failing open).
    func sendUpdateAvailableNotification(version: String) async -> Bool {
        _ = await routes.waitUntilLoaded(timeout: rulesWait)
        let decision = macDecision(.accountUpdate)
        guard decision.deliver else { return decision.reason != .paused }
        let content = UNMutableNotificationContent()
        content.title = "Watchtower update available"
        content.body = "Version \(version) is ready to download. Click to see what's new."
        content.sound = .default
        content.userInfo = ["type": "update"]

        let request = UNNotificationRequest(
            identifier: "update-\(fnv1aHash(version))",
            content: content,
            trigger: nil
        )
        do {
            try await center.addConfirmed(request)
            return true
        } catch {
            NSLog("NotificationService: update notification for %@ failed: %@", version, error.localizedDescription)
            return false
        }
    }

    func sendBoardConfigChangedNotification(boardName: String) {
        let content = UNMutableNotificationContent()
        content.title = "Board configuration changed"
        content.body = "\(boardName) — consider re-analyzing"
        content.sound = .default
        content.userInfo = ["type": "board_config_changed"]

        let stableHash = fnv1aHash(boardName)
        let request = UNNotificationRequest(
            identifier: "board-config-\(stableHash)",
            content: content,
            trigger: nil
        )
        post(request, kind: .accountBoardConfig)
    }

    /// A linked phone asks to type into Claude Code sessions (mobile POC
    /// spec §10, OD-2); the owner answers in Settings → Mobile.
    func sendMobileTypingRequestNotification(deviceID: String, name: String) {
        let content = UNMutableNotificationContent()
        content.title = MobileSettingsModel.allowQuestion(name: name)
        content.body = "Open Settings → Mobile to Allow it."
        content.sound = .default
        content.userInfo = ["type": "mobile_typing_request"]

        let request = UNNotificationRequest(
            identifier: "mobile-typing-request-\(fnv1aHash(deviceID))",
            content: content,
            trigger: nil
        )
        post(request, kind: .accountPhoneTyping)
    }

    func sendTargetExtractReadyNotification(count: Int) {
        let content = UNMutableNotificationContent()
        content.title = "Target draft ready"
        content.body = count == 1
            ? "1 target extracted — tap to review"
            : "\(count) targets extracted — tap to review"
        content.sound = .default
        content.userInfo = ["type": "target_extract"]

        let request = UNNotificationRequest(
            identifier: "target-extract-\(Int(now().timeIntervalSince1970))",
            content: content,
            trigger: nil
        )
        post(request, kind: .targetsExtract)
    }

    func sendTargetExtractFailedNotification(reason: String) {
        let content = UNMutableNotificationContent()
        content.title = "Target extraction failed"
        content.body = String(reason.prefix(200))
        content.sound = .default
        content.userInfo = ["type": "target_extract"]

        let request = UNNotificationRequest(
            identifier: "target-extract-\(Int(now().timeIntervalSince1970))",
            content: content,
            trigger: nil
        )
        post(request, kind: .targetsExtract)
    }

    /// Keyed by the saved transcript, so a recurring title (a daily
    /// standup) is a new notice each time, on the Mac and as an emit key.
    func sendTranscriptReadyNotification(title: String, transcriptID: Int64) {
        sendTranscriptNotification(title: "Transcript ready", body: title, identifier: "meeting-transcript-\(transcriptID)")
    }

    /// Each failure is its own notice: a repeated reason (the same error on
    /// another recording) still reaches the phone.
    func sendTranscriptFailedNotification(reason: String) {
        sendTranscriptNotification(
            title: "Transcription failed", body: reason, identifier: "meeting-transcript-failed-\(UUID().uuidString)")
    }

    /// One fixed identifier, so a second gap in the same call replaces the
    /// first push instead of stacking.
    func sendCallAudioSilentNotification() {
        let content = UNMutableNotificationContent()
        content.title = "No call audio"
        content.body = "Nothing has come from the call for over \(Int(CallAudioWatch.minGapSec / 60)) minutes. "
            + "If people are still talking, \(callAudioOutputHint)"
        content.sound = .default
        post(
            UNNotificationRequest(identifier: Self.callAudioSilentID, content: content, trigger: nil),
            kind: .meetingCallAudioSilent)
    }

    func withdrawCallAudioSilentNotification() {
        UNUserNotificationCenter.current().removeDeliveredNotifications(withIdentifiers: [Self.callAudioSilentID])
    }

    private static let callAudioSilentID = "call-audio-silent"

    /// A saved recording queued voices for the owner to label. The
    /// identifier is per transcript, so a re-save replaces rather than
    /// stacks the push; `userInfo` routes a tap to that recording's queue.
    func sendVoicesToLabelNotification(title: String, count: Int, transcriptID: Int64) {
        let content = UNMutableNotificationContent()
        content.title = count == 1 ? "1 voice to label" : "\(count) voices to label"
        content.body = String(title.prefix(200))
        content.sound = .default
        content.userInfo = ["type": "voice_label", "transcriptID": transcriptID]
        let request = UNNotificationRequest(
            identifier: "voice-label-\(transcriptID)",
            content: content,
            trigger: nil
        )
        post(request, kind: .meetingVoicesToLabel)
    }

    func sendWorkbenchNotice(_ notice: WorkbenchNotice) {
        post(Self.workbenchRequest(notice), kind: notice.kind.notificationKind)
    }

    /// A workbench session's agent waits for the owner or for approval
    /// (board #312). The workbench push's payload with the session as the
    /// subject, so a click opens that session; one identifier per session,
    /// so a newer state replaces its older banner.
    func sendSessionAgentNotice(_ notice: SessionAgentNoticePolicy.Notice) {
        let content = UNMutableNotificationContent()
        content.title = String(notice.title.prefix(200))
        content.body = String(notice.body.prefix(200))
        content.sound = .default
        content.userInfo = Self.sessionAgentUserInfo(notice)
        post(
            UNNotificationRequest(identifier: notice.identifier, content: content, trigger: nil), kind: notice.kind)
    }

    /// The workbench push's payload (`NotificationDelegate` routes it).
    static func sessionAgentUserInfo(_ notice: SessionAgentNoticePolicy.Notice) -> [String: Any] {
        [
            "type": "project",
            "projectId": notice.workbenchID,
            "pane": WorkbenchPane.terminal.rawValue,
            "subjectId": notice.sessionID
        ]
    }

    func sendPlanUsageNotice(_ notice: PlanUsageNotice) {
        post(Self.planUsageRequest(notice), kind: .accountPlanLimit)
    }

    func sendAccountPurgeNotice(_ notice: AccountPurgeNotice) {
        post(Self.accountPurgeRequest(notice), kind: .accountPurge)
    }

    /// Ticked data goes to Claude or Codex because the local model is missing
    /// (`LocalSentWatch`, once per outage); a click opens Settings → System.
    /// `reason` is the list entry's. One fixed identifier, so a later
    /// outage's banner replaces the older one.
    func sendLocalSentNotice(sources: [LocalOnlySettings.Source], reason: String) {
        let content = UNMutableNotificationContent()
        content.title = "\(LocalOnlySettings.names(sources)) text is going to Claude or Codex"
        content.body = reason == "model_missing"
            ? "The local model isn't installed. Set it up again to keep the data on this Mac."
            : "The local server isn't running. Open Ollama to keep the data on this Mac."
        content.sound = .default
        content.userInfo = ["type": "local_sent"]
        post(UNNotificationRequest(identifier: "local-sent", content: content, trigger: nil), kind: .accountLocalSent)
    }

    /// A run started from the "Run Automation…" palette or the tray ended
    /// (spec §12.7); one identifier per run, so a second post replaces the
    /// first. The texts come from `AutomationRunNotifier`. Its emit key is
    /// the run's own (`runEmitKey`): a disabled notice reuses the identifier.
    func sendAutomationRunFinished(
        name: String,
        status: AutomationRunStatus,
        summary: String,
        error: String,
        automationID: Int64,
        runID: Int64
    ) {
        let content = UNMutableNotificationContent()
        content.title = String(AutomationRunNotifier.title(name: name, status: status).prefix(200))
        content.body = String(AutomationRunNotifier.body(summary: summary, error: error).prefix(200))
        content.sound = .default
        content.userInfo = AutomationRunNotifier.userInfo(automationID: automationID, runID: runID)
        post(
            UNNotificationRequest(identifier: AutomationRunNotifier.identifier(runID: runID), content: content, trigger: nil),
            kind: .automationRun, emitKey: AutomationRunNotifier.runEmitKey(runID: runID))
    }

    /// The daemon turned an automation off by itself (#584). With a run it
    /// shares that run's identifier, so it replaces a quick-run notice
    /// rather than adding a second; its emit key is the disable's own
    /// (`disabledEmitKey`), so the phone still gets it.
    func sendAutomationDisabled(name: String, reason: String, automationID: Int64, runID: Int64?) {
        let content = UNMutableNotificationContent()
        content.title = String(AutomationRunNotifier.disabledTitle(name: name).prefix(200))
        content.body = String(reason.prefix(200))
        content.sound = .default
        content.userInfo = AutomationRunNotifier.userInfo(automationID: automationID, runID: runID)
        let request = UNNotificationRequest(
            identifier: AutomationRunNotifier.disabledIdentifier(automationID: automationID, runID: runID),
            content: content, trigger: nil)
        post(request, kind: .automationDisabled,
             emitKey: AutomationRunNotifier.disabledEmitKey(automationID: automationID, runID: runID, at: now()))
    }

    /// Several automations failed (`kind` `.automationRun`), or were
    /// disabled (`.automationDisabled`), in one poll (#584): one summary; a
    /// click opens the Automations tab. The identifier is fixed per kind, so
    /// a newer summary replaces the older banner; the emit key is the poll's
    /// (`summaryEmitKey`), so every summary reaches the phone.
    func sendAutomationsSummary(title: String, identifier: String, kind: NotificationKind) {
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = "Open Automations to see which."
        content.sound = .default
        content.userInfo = AutomationRunNotifier.userInfo(automationID: nil, runID: nil)
        post(
            UNNotificationRequest(identifier: identifier, content: content, trigger: nil), kind: kind,
            emitKey: AutomationRunNotifier.summaryEmitKey(kind: kind, at: now()))
    }

    /// A recipe waits for the owner before it can go to main. A second notice
    /// of the same save (a new reason, or the app died before the first was
    /// marked) replaces the banner.
    func sendAutomationNotPushed(_ notice: AutomationPushNotifier.Notice) {
        let content = UNMutableNotificationContent()
        content.title = AutomationPushNotifier.title
        content.body = String(notice.body.prefix(200))
        content.sound = .default
        content.userInfo = AutomationPushNotifier.userInfo(notice)
        post(UNNotificationRequest(identifier: notice.identifier, content: content, trigger: nil),
             kind: .automationNotPushed, emitKey: notice.key)
    }

    /// Every delivered session banner goes — on launch and on quit, when
    /// none can name a running session. Reads what was delivered; asks for
    /// no authorization.
    func withdrawAllSessionAgentNotices() {
        let center = UNUserNotificationCenter.current()
        center.getDeliveredNotifications { delivered in
            let ids = SessionAgentNoticePolicy.noticeIdentifiers(in: delivered.map(\.request.identifier))
            if !ids.isEmpty { center.removeDeliveredNotifications(withIdentifiers: ids) }
        }
    }

    /// The session is working again or stopped: its banner goes.
    func withdrawSessionAgentNotice(identifier: String) {
        UNUserNotificationCenter.current().removeDeliveredNotifications(withIdentifiers: [identifier])
    }

    func sendMeetingReminderNotification(eventID: String, title: String, body: String, conferenceURL: String, dedupKey: String) {
        post(
            Self.meetingReminderRequest(
                eventID: eventID, title: title, body: body, conferenceURL: conferenceURL, dedupKey: dedupKey),
            kind: .meetingReminder)
    }

    func sendStopRecordingNotification(eventID: String, title: String, dedupKey: String) {
        post(Self.stopRecordingRequest(eventID: eventID, title: title, dedupKey: dedupKey), kind: .meetingStillRecording)
    }

    private func sendTranscriptNotification(title: String, body: String, identifier: String) {
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = String(body.prefix(200))
        content.sound = .default
        content.userInfo = ["type": "meeting_transcript"]
        post(UNNotificationRequest(identifier: identifier, content: content, trigger: nil), kind: .meetingTranscript)
    }
}
