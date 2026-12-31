import ChatUI
import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// "New session on the Mac" (spec §6.5, §13 B6): the workbench, the target
/// (fixed from a target's detail, picked from the Workbench header), the
/// agent, the brief, "Bring the window forward on the Mac" (off) and "Plan
/// first, then ask me" (on). From the header the target picker opens on
/// "No target — describe the task" (#1189): New Session on the Mac, with the
/// owner's task as the first message. A target that already has a session offers
/// Open it or Start a new one. Once sent, the sheet follows the Mac:
/// Sent to your tower → Starting <agent> → Open session. The sheet that sent the start opens its session by itself once
/// the phone holds the session's record (#4097). The progress lives in `SessionStarter`, so the sheet can be left and
/// reopened, and then offers the button. The images of the brief (phone images mockup 5) are the sheet's own: a target
/// switch and a sent start keep them (Start a new one sends them again), leaving the sheet drops them.
struct StartSessionSheet: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.dismiss) private var dismiss
    let workbenchID: Int64
    /// Set from a target's detail; nil from the Workbench header.
    let fixedTargetID: Int64?
    let onOpenSession: (Int64) -> Void
    @State private var draft: StartSessionDraft
    @State private var sendError: String?
    @State private var images: StagedImages?
    /// The camera's full-screen cover hides the sheet without closing it.
    @State private var camera = false
    /// Photos picked from the library are still loading: not staged yet.
    @State private var loadingPhotos = false
    @State private var runner: SessionRunner
    /// The starts this sheet sent: their session opens by itself.
    @State private var sent = SheetStarts()
    @Environment(\.scenePhase) private var scenePhase
    @State private var watchman: WatchmanStartModel?
    /// The Watchman start sent from this sheet: how it ended shows on the whole sheet, not on a panel.
    @State private var followed: String?
    /// The form is filled for a new start in the place of a kept one whose session is over.
    @State private var startsAnew = false
    /// The kept start sent again from here: a gone target's ends under its own subject, not this form's.
    @State private var retried: String?
    /// The tab whose host presents this sheet: its kept start's filled hand-over is recorded under it
    /// (`SessionStarter.startSheetHandOvers`).
    private let hostTab: AppTab
    /// This sheet to `SessionStarter`, which keeps the start it follows.
    @State private var sheetID = UUID()
    private let openedForWatchman: Bool

    init(
        workbenchID: Int64,
        target: WorkbenchTarget?,
        fixed: Bool,
        runner: SessionRunner = .me,
        task: String = "",
        hostTab: AppTab = .workbench,
        onOpenSession: @escaping (Int64) -> Void
    ) {
        self.hostTab = hostTab
        self.workbenchID = workbenchID
        fixedTargetID = fixed ? target?.id : nil
        openedForWatchman = fixed && runner == .watchman
        _runner = State(initialValue: runner)
        self.onOpenSession = onOpenSession
        // The header's New session is New Session on the Mac: no target.
        var draft = StartSessionDraft(target: target, untargeted: !fixed && target == nil)
        if !task.isEmpty { draft.brief = task }
        _draft = State(initialValue: draft)
    }

    private var starter: SessionStarter { env.sessionStarts }

    /// The kept start whose filled hand-over sheet is open over this one.
    private var handingOver: Binding<SessionRoute?> {
        let (starter, tab) = (starter, hostTab)
        return Binding(
            get: { starter.startSheetHandOvers[tab].map { SessionRoute(id: $0) } },
            set: { if $0 == nil { starter.startSheetHandOvers[tab] = nil } }
        )
    }

    private var subject: StartSubject? {
        if draft.isUntargeted { return .untargeted(workbenchID: workbenchID) }
        return draft.targetID.map { .target($0) }
    }

    /// The target picker's rows: none, "No target", or a target.
    private enum TargetChoice: Hashable {
        case none
        case untargeted
        case target(Int64)
    }

    var body: some View {
        NavigationStack {
            TimelineView(.periodic(from: .now, by: 30)) { context in
                if let model = StartSessionFormModel(
                    workbenchID: workbenchID,
                    targetID: draft.targetID,
                    untargetedTask: draft.isUntargeted ? draft.brief : nil,
                    hasImages: images?.images.isEmpty == false || !keptUploads.isEmpty,
                    imagesUploaded: images?.canSend ?? true,
                    loadingPhotos: loadingPhotos,
                    snapshot: env.workbenchReplica.snapshot,
                    grant: env.workbenchReplica.snapshot.grant(for: env.linkedDevice?.deviceID),
                    attempt: subject.flatMap(starter.attempt),
                    inFlight: starter.inFlight,
                    now: context.date,
                    startsTurnedOn: env.deviceSettings.startSessions,
                    runner: runner
                ) {
                    content(model, now: context.date)
                } else {
                    ContentUnavailableView(
                        "Workbench not found",
                        systemImage: "hammer",
                        description: Text("It was removed on your tower.")
                    )
                }
            }
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(watchmanProgress(now: .now, place: .screen) == nil ? "Cancel" : "Close") { leave() }
                }
            }
            .alert("Couldn't send", isPresented: Binding(get: { shownError != nil }, set: { if !$0 { clearError() } })) {
                Button("OK", role: .cancel) {}
            } message: {
                Text(shownError ?? "")
            }
            .sheet(item: handingOver) { route in
                HandOverKeptSheet(model: env.watchmanSessions.model(sessionID: route.id)) { handingOver.wrappedValue = nil }
            }
        }
        .onAppear {
            sent.appear()
            starter.sheet(sheetID, shows: subject, actionID: retried)
            if images == nil { images = env.activeSession.stagedImages(workbenchID: workbenchID) }
            if watchman == nil { watchman = env.watchmanStartForms.make(workbenchID: workbenchID, targetID: draft.targetID) }
            // The rows are read before the form is told to draft: a kept start fills it.
            watchman?.holdsDrafts = !showsWatchman
            follow(env.workbenchReplica.snapshot.pending)
            updateShown()
        }
        .onChange(of: env.workbenchReplica.snapshot.pending) { _, rows in follow(rows) }
        // Chosen, or the tower lifted what blocked it.
        .onChange(of: showsWatchman) { updateShown() }
        // The project's settings came after the sheet opened.
        .onChange(of: watchman?.form == nil) { updateShown() }
        .onChange(of: subject) { starter.sheet(sheetID, shows: subject, actionID: retried) }
        .onChange(of: retried) { starter.sheet(sheetID, shows: subject, actionID: retried) }
        .onChange(of: sessionToOpen) { _, id in if let id { openStarted(id) } }
        .onChange(of: scenePhase) { _, phase in
            if phase == .background { sent.enteredBackground() }
        }
        .onChange(of: draft.targetID) { retarget() }
        .onChange(of: draft.brief) { _, text in watchman?.textChanged(text) }
        // Cancelled, swiped away or done: the images go with the draft.
        .onDisappear {
            guard !camera else { return }
            sent.leave()
            images?.clear()
            watchman?.close()
            if let done = watchmanProgress(now: .now, place: .screen), done.isSeen { starter.forgetWatchmanStart(actionID: done.actionID) }
            starter.sheetClosed(sheetID, on: hostTab)
        }
    }

    private var title: String {
        guard watchmanProgress(now: .now, place: .screen) != nil, let id = draft.targetID,
              let target = env.workbenchReplica.snapshot.targets.first(where: { $0.id == id })
        else { return WatchmanPhoneText.newSession }
        return target.text
    }

    private var shownError: String? { sendError ?? starter.watchmanSendError }

    private func clearError() {
        sendError = nil
        starter.watchmanSendError = nil
    }

    @ViewBuilder
    private func content(_ model: StartSessionFormModel, now: Date) -> some View {
        if let progress = watchmanProgress(now: now, place: .screen) {
            watchmanScreen(progress, model)
        } else if let progress = model.progress {
            progressView(progress, model)
        } else {
            form(model, now: now)
        }
    }

    // MARK: - Form

    private func form(_ model: StartSessionFormModel, now: Date) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                if let kept = watchmanProgress(now: now, place: .panel) { keptPanel(kept, model) }
                SheetField(label: "Target") {
                    if fixedTargetID != nil {
                        Text(model.targetLabel ?? "").lineLimit(2)
                    } else {
                        Picker("Target", selection: targetBinding(model)) {
                            Text("Choose a target").tag(TargetChoice.none)
                            Text(SessionStartText.noTarget).tag(TargetChoice.untargeted)
                            ForEach(model.targetOptions) { Text($0.label).tag(TargetChoice.target($0.id)) }
                        }
                        .labelsHidden()
                        .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
                if let intent = model.targetIntent {
                    Text(intent)
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .lineLimit(3)
                        .padding(.horizontal, Spacing.small)
                        .accessibilityLabel("Intent: \(intent)")
                }
                if model.subject != nil { runnerFields(model) }
                if model.isUntargeted {
                    briefField(model.runner == .watchman ? WatchmanPhoneText.task : SessionStartText.taskLabel, model)
                } else if model.target != nil {
                    briefField("Brief the session gets", model)
                    if let caption = model.briefCaption {
                        Text(caption).font(TypeScale.meta).foregroundStyle(.secondary).padding(.horizontal, Spacing.small)
                    }
                }
                if model.runner == .watchman, model.subject != nil, let watchman {
                    WatchmanStartFields(model: watchman, task: draft.brief)
                }
                optionsCard(model)
                if let existing = model.existing {
                    SectionHeader("This target has a session")
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        Text(existing.title).font(TypeScale.rowTitle)
                        Text(existing.caption).font(TypeScale.meta).foregroundStyle(.secondary)
                    }
                    .accessibilityElement(children: .combine)
                    .card()
                }
            }
            .padding(Spacing.large)
        }
        .background(Color(.systemBackground))
        .safeAreaInset(edge: .bottom, spacing: 0) { formButtons(model) }
    }

    /// The task or brief box: from a phone allowed to type, its images above the text and the photo and camera buttons
    /// on its bottom edge (phone images mockup 5); read-only otherwise.
    @ViewBuilder
    private func briefField(_ label: String, _ model: StartSessionFormModel) -> some View {
        if model.grant.typingAllowed, let images {
            SheetField(label: label) {
                VStack(alignment: .leading, spacing: Spacing.small) {
                    WorkbenchImageStrip(images: images)
                    PastingTextField(
                        text: $draft.brief, placeholder: label, lineLimit: 3...8, minHeight: PhoneMetrics.minTouch * 3,
                        onPasteImages: paste)
                    Divider()
                    ImageAddMenu(
                        remaining: images.remaining, allowsFiles: false, asButtons: true, cameraShown: $camera, loading: $loadingPhotos
                    ) { images.add($0) }
                    .frame(maxWidth: .infinity, alignment: .trailing)
                }
            }
            if let note = images.refusal ?? images.limitMessage {
                Text(note).font(TypeScale.meta).foregroundStyle(.secondary).padding(.horizontal, Spacing.small)
            }
        } else {
            SheetField(label: label) {
                TextEditor(text: $draft.brief)
                    .frame(minHeight: PhoneMetrics.minTouch * 3)
                    .scrollContentBackground(.hidden)
                    .disabled(true)
                    .foregroundStyle(.secondary)
                    .accessibilityLabel(label)
            }
        }
    }

    /// Workbench and agent as plain label rows (fixed facts, not inputs —
    /// #1790), and the two switches, on one card (mockup 12).
    private func optionsCard(_ model: StartSessionFormModel) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            SettingsRow(title: "Workbench") { Text(model.workbenchName).lineLimit(1) }
            CardRowDivider()
            SettingsRow(title: "Agent") { Text(model.agent) }
                .accessibilityHint("The only agent in this version")
            // The tower opens no window for a session it hands over, and Watchman approves the plan or passes it on:
            // there is nothing to choose.
            if model.subject != nil, model.runner == .me {
                if let bringForward = model.bringForwardTitle {
                    CardRowDivider()
                    SettingsRow(title: bringForward) {
                        Toggle("", isOn: $draft.bringForward).toggleStyle(SmallSwitchStyle())
                    }
                }
                CardRowDivider()
                SettingsRow(title: "Plan first, then ask me") {
                    Toggle("", isOn: $draft.planFirst).toggleStyle(SmallSwitchStyle())
                }
            }
        }
        .card(.plain, padding: EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium))
    }

    private func targetBinding(_ model: StartSessionFormModel) -> Binding<TargetChoice> {
        Binding(
            get: {
                if draft.isUntargeted { return .untargeted }
                return draft.targetID.map(TargetChoice.target) ?? .none
            },
            set: { choice in
                switch choice {
                case .untargeted:
                    draft.pickUntargeted()
                case let .target(id):
                    if let target = env.workbenchReplica.snapshot.targets.first(where: { $0.id == id }) {
                        draft.pick(target)
                    } else {
                        draft.clearPick()
                    }
                case .none:
                    draft.clearPick()
                }
            }
        )
    }

    @ViewBuilder
    private func formButtons(_ model: StartSessionFormModel) -> some View {
        if model.runner == .watchman, model.subject != nil {
            watchmanStartBar(model)
        } else if model.existing == nil, model.startCaption == nil {
            PrimaryActionBar(primary: BarAction(title: "Start session", isEnabled: model.canStart) { start(.new, model) })
        } else {
            pairedButtons(model)
        }
    }

    private func pairedButtons(_ model: StartSessionFormModel) -> some View {
        BottomActionBar {
            VStack(spacing: Spacing.regular) {
                if let caption = model.startCaption {
                    Text(caption).font(TypeScale.meta).foregroundStyle(.secondary).textSelection(.enabled)
                }
                if let existing = model.existing {
                    Button("Open it") { openIt(model) }
                        .buttonStyle(ProminentActionStyle())
                        .disabled(!existing.isLive && !model.canStart)
                        .accessibilityHint(Self.openItHint(existing))
                    secondaryButton("Start a new one") { start(.new, model) }
                        .disabled(!model.canStart)
                } else {
                    Button { start(.new, model) } label: {
                        Label("Start session", systemImage: "play.fill")
                    }
                    .buttonStyle(ProminentActionStyle())
                    .disabled(!model.canStart)
                }
            }
        }
    }

    /// The secondary button of a bar's pair.
    private func secondaryButton(_ title: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title).frame(maxWidth: .infinity)
        }
        .buttonStyle(SecondaryActionStyle())
    }

    // MARK: - Progress

    private func progressView(_ progress: StartProgressModel, _ model: StartSessionFormModel) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                SectionHeader(model.progressHeader)
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(progress.steps) { step in
                        StepRow(state: Self.stepState(step.state), text: step.title)
                            .accessibilityElement(children: .combine)
                            .accessibilityValue(Self.stepValue(step.state))
                    }
                    if let waiting = progress.waitingLine {
                        Label(waiting, systemImage: "clock")
                            .font(TypeScale.meta)
                            .foregroundStyle(.secondary)
                            .padding(.vertical, Spacing.regular)
                    }
                    if let failure = progress.failure {
                        Text(failure)
                            .font(.subheadline)
                            .foregroundStyle(PhoneTone.red.color)
                            .padding(.vertical, Spacing.regular)
                    }
                    if let notice = progress.notice {
                        Text(notice)
                            .font(.subheadline)
                            .foregroundStyle(.secondary)
                            .padding(.vertical, Spacing.regular)
                    }
                    if progress.isEnded {
                        Text(SessionStartText.ended)
                            .font(.subheadline)
                            .foregroundStyle(.secondary)
                            .padding(.vertical, Spacing.regular)
                    }
                }
                .card()
                if progress.failure == nil && !progress.isEnded && progress.notice == nil {
                    Text(SessionStartText.leaveHint)
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, Spacing.small)
                }
            }
            .padding(Spacing.large)
        }
        .background(Color(.systemBackground))
        .safeAreaInset(edge: .bottom, spacing: 0) { progressButtons(progress, model) }
    }

    fileprivate static func openItHint(_ existing: StartSessionFormModel.ExistingSession) -> String {
        existing.isLive ? "Opens the running session" : "Resumes the session on the tower"
    }

    private static func stepValue(_ state: StartProgressModel.Step.State) -> String {
        switch state {
        case .done: "Done"
        case .current: "In progress"
        case .waiting: "Not confirmed"
        case .todo: "Not yet"
        }
    }

    private static func stepState(_ state: StartProgressModel.Step.State) -> StepRow.State {
        switch state {
        case .done: .done
        case .current: .current
        case .waiting: .waiting
        case .todo: .todo
        }
    }

    private func progressButtons(_ progress: StartProgressModel, _ model: StartSessionFormModel) -> some View {
        BottomActionBar {
            VStack(spacing: Spacing.regular) {
                if let row = progress.failedRow {
                    Button("Try again") { retry(row) }
                        .buttonStyle(ProminentActionStyle())
                        .disabled(!model.canRetry)
                    secondaryButton("Dismiss") { clear(model) }
                } else if progress.isEnded {
                    Button("Start a new one") {
                        clear(model)
                        // An untargeted start whose task is empty goes back to the form instead.
                        if model.canStart { start(.new, model) }
                    }
                    .buttonStyle(ProminentActionStyle())
                    .disabled(!model.canStartAnother)
                    secondaryButton("Dismiss") { clear(model) }
                } else {
                    Button(SessionStartText.openSession) {
                        if let id = progress.openSessionID {
                            clear(model)
                            dismiss()
                            onOpenSession(id)
                        }
                    }
                    .buttonStyle(ProminentActionStyle())
                    .disabled(progress.openSessionID == nil)
                    // Done always ends the sheet's hold on the start; a save the
                    // Mac has not answered yet still shows from its overlay row.
                    secondaryButton("Done") {
                        clear(model)
                        leave()
                    }
                }
            }
        }
    }

    // MARK: - Actions

    private func paste(_ pasted: [Data]) { images?.add(.pasted(pasted)) }

    private func openIt(_ model: StartSessionFormModel) {
        switch model.openIt {
        case let .show(sessionID)?:
            dismiss()
            onOpenSession(sessionID)
        case .resume?:
            start(.openExisting, model)
        case nil:
            break
        }
    }

    private func start(_ mode: SessionStartParams.Mode, _ model: StartSessionFormModel) {
        let params = draft.params(workbenchID: model.workbenchID, mode: mode, grant: model.grant, uploadIDs: images?.uploadIDs ?? [])
        switch model.subject {
        case let .target(id)?:
            run(.target(id)) { try await starter.start(targetID: id, params: params) }
        case let .untargeted(workbenchID)?:
            run(.untargeted(workbenchID: workbenchID)) { try await starter.startUntargeted(params: params) }
        case nil:
            break
        }
    }

    private func retry(_ row: PendingAction) {
        run(StartSubject(start: row.action)) { try await starter.retry(row) }
    }

    /// The owner leaves: a record that lands while the sheet goes opens nothing.
    private func leave() {
        sent.leave()
        dismiss()
    }

    /// The session of the start this sheet sent, once it is there to open.
    private var sessionToOpen: Int64? {
        guard let subject else { return nil }
        return sent.sessionToOpen(on: subject, attempt: starter.attempt(subject), snapshot: env.workbenchReplica.snapshot)
    }

    /// The one place the sheet opens a session by itself. Unlike the Open session button, which waits for a live
    /// record, it may come before the launch is over: the starter keeps the start until it is (`openedEarly`).
    private func openStarted(_ sessionID: Int64) {
        if let subject {
            do {
                try starter.openedEarly(subject, snapshot: env.workbenchReplica.snapshot, timed: sent.timesOpen(on: subject))
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
        open(sessionID)
    }

    private func clear(_ model: StartSessionFormModel) { clear(model.subject) }

    private func clear(_ subject: StartSubject?) {
        guard let subject else { return }
        do {
            try starter.clear(subject)
        } catch {
            sendError = BoardWriteText.sendError(error)
        }
    }

    /// Sends a start on `subject`; the sheet follows it to its session.
    private func run(_ subject: StartSubject?, _ work: @escaping @MainActor () async throws -> Bool) {
        // Now, not after the send: the app may leave while it is being queued.
        if let subject { sent.tapped(on: subject) }
        Task {
            do {
                if try await work(), let subject { sent.sent(starter.attempt(subject)?.actionID, on: subject) }
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }
}

// MARK: - Watchman (#3675)

private extension StartSessionSheet {
    /// The Watchman start this sheet shows in `place`; an ordinary start on its way comes before it.
    func watchmanProgress(now: Date, place: WatchmanStartProgress.Place) -> WatchmanStartProgress? {
        guard let progress = currentWatchman(now: now),
              progress.place(followed: followed, forWatchman: openedForWatchman, startsAnew: startsAnew) == place
        else { return nil }
        guard place == .screen, let subject else { return progress }
        let ordinary = StartProgressModel.of(
            subject, attempt: starter.attempt(subject), snapshot: env.workbenchReplica.snapshot, now: now)
        return progress.comesBefore(ordinary) ? progress : nil
    }

    func currentWatchman(now: Date) -> WatchmanStartProgress? {
        guard let subject else { return nil }
        let ended = starter.watchmanAttempts.values.first { $0.actionID == retried }
        return WatchmanStartProgress.of(
            subject, attempt: starter.watchmanAttempts[subject] ?? ended, snapshot: env.workbenchReplica.snapshot, now: now)
    }

    /// Watchman is chosen and nothing blocks it: the runner the form resolves (`StartSessionFormModel.runner`).
    var showsWatchman: Bool {
        let snapshot = env.workbenchReplica.snapshot
        return runner == .watchman && WatchmanStartBlock.of(
            targetID: draft.targetID, snapshot: snapshot, grant: snapshot.grant(for: env.linkedDevice?.deviceID),
            startsTurnedOn: env.deviceSettings.startSessions) == nil
    }

    /// The form drafts for Watchman only while its fields are on the sheet.
    func updateShown() {
        watchman?.holdsDrafts = !showsWatchman
        watchman?.show()
    }

    /// The images of an earlier start that fills this form, unless this sheet sent it: then its own images say.
    var keptUploads: [String] { followed == nil && showsWatchman ? watchman?.kept?.uploadIDs ?? [] : [] }

    /// The outbox changed: a draft may have failed, or the tower refused the start before it ran anything.
    func follow(_ rows: [PendingAction]) {
        watchman?.receive(rows: rows)
        guard let progress = currentWatchman(now: .now), progress.phase == .notStarted, let row = progress.row, let watchman else { return }
        guard watchman.refused(row) else { return }
        for id in watchman.refusedUploads { images?.remove(id: id) }
        if followed == nil, let brief = progress.params.brief { draft.brief = brief }
        if followed == progress.actionID { runner = .watchman }
    }

    func retarget() {
        watchman?.pick(targetID: draft.targetID)
        (followed, startsAnew, retried) = (nil, false, nil)
        watchman?.holdsDrafts = !showsWatchman
        follow(env.workbenchReplica.snapshot.pending)
        updateShown()
    }

    @ViewBuilder
    func runnerFields(_ model: StartSessionFormModel) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(WatchmanPhoneText.whoRuns)
                .font(TypeScale.meta)
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.small)
            SessionRunnerPicker(runner: model.runner, isWatchmanOn: model.watchmanBlock == nil) { runner = $0 }
        }
        if let block = model.watchmanBlock {
            Text(block.text).font(TypeScale.meta).foregroundStyle(.secondary).padding(.horizontal, Spacing.small)
            if let session = block.workingSession {
                let snapshot = env.workbenchReplica.snapshot
                WatchmanWorkingPanel(
                    title: snapshot.session(session)?.title ?? "#\(session)",
                    goal: snapshot.watchmanSessions.first { $0.sessionID == session }?.goal
                ) { open(session) }
            }
        }
    }

    func watchmanStartBar(_ model: StartSessionFormModel) -> some View {
        let hasTask = draft.hasTask || images?.images.isEmpty == false || !keptUploads.isEmpty
        return BottomActionBar {
            VStack(spacing: Spacing.regular) {
                if let caption = watchman?.startCaption(hasTask: hasTask) {
                    Text(caption).font(TypeScale.meta).foregroundStyle(.secondary)
                }
                WatchmanActionButton(title: WatchmanPhoneText.startWithWatchman) { startWatchman(model) }
                    .disabled(!model.canStart || watchman?.canStart(hasTask: hasTask) != true)
                    .accessibilityIdentifier("start.watchman")
                if let existing = model.existing {
                    secondaryButton("Open it") { openIt(model) }
                        .disabled(!existing.isLive && !model.canStart)
                        .accessibilityHint(Self.openItHint(existing))
                }
            }
        }
    }

    func startWatchman(_ model: StartSessionFormModel) {
        guard let subject = model.subject, let watchman else { return }
        // The same rules as an ordinary start's: a target's brief goes only when edited.
        let own = draft.params(workbenchID: model.workbenchID, mode: .new, grant: model.grant, uploadIDs: images?.uploadIDs ?? [])
        let uploads = own.uploadIDs ?? keptUploads
        guard let params = watchman.params(brief: own.brief, uploadIDs: uploads) else { return }
        Task {
            await starter.startWatchman(subject, params: params)
            guard let sent = starter.watchmanAttempts[subject], sent.outcome == nil else { return }
            (followed, startsAnew) = (sent.actionID, false)
        }
    }

    func watchmanScreen(_ progress: WatchmanStartProgress, _ model: StartSessionFormModel) -> some View {
        ScrollView {
            WatchmanStartSteps(progress: progress).padding(Spacing.large)
        }
        .background(Color(.systemBackground))
        .safeAreaInset(edge: .bottom, spacing: 0) {
            BottomActionBar { watchmanButtons(progress, model) }
        }
    }

    /// A kept start over a usable form.
    func keptPanel(_ progress: WatchmanStartProgress, _ model: StartSessionFormModel) -> some View {
        WatchmanPanel {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                WatchmanStartSteps(progress: progress)
                watchmanButtons(progress, model)
            }
        }
    }

    func watchmanButtons(_ progress: WatchmanStartProgress, _ model: StartSessionFormModel) -> some View {
        WatchmanStartButtons(
            progress: progress,
            actions: WatchmanStartActions(
                retry: { retryWatchman(progress) },
                openSession: open,
                showSessions: {
                    dismiss()
                    env.navigation.showSessions(workbenchID: workbenchID)
                },
                dismiss: { Task { await starter.dismissWatchmanStart(actionID: progress.actionID) } }
            ),
            canRetry: progress.retry == .newStart
                ? model.watchmanBlock == nil
                : progress.sessionID.map { env.watchmanSessions.model(sessionID: $0).canHandOverKept } ?? false
        )
    }

    /// Try again never sends a second start: the same hand-over, the filled sheet, or — the session is over — the form.
    func retryWatchman(_ progress: WatchmanStartProgress) {
        switch progress.retry {
        case .newStart?:
            if followed == nil, let brief = progress.params.brief { draft.brief = brief }
            watchman?.fill(from: progress.params)
            (runner, startsAnew) = (.watchman, true)
            updateShown()
        case .filledSheet?, .handOver?:
            // The kept start's retry lives on the starter, where its tests drive it (final review F2).
            retried = progress.actionID
            starter.retryKept(progress, sessions: env.watchmanSessions, on: hostTab)
        case nil:
            break
        }
    }

    func open(_ session: Int64) {
        dismiss()
        onOpenSession(session)
    }
}

/// The hand-over sheet over the start sheet; it goes when the model closes its form.
private struct HandOverKeptSheet: View {
    let model: WatchmanSessionViewModel
    let done: () -> Void

    var body: some View {
        Group {
            if let form = model.form { WatchmanGoalSheet(model: model, form: form, sessionID: model.sessionID) }
        }
        .onChange(of: model.form == nil, initial: true) { _, isClosed in if isClosed { done() } }
        .onDisappear { model.closeForm() }
    }
}
