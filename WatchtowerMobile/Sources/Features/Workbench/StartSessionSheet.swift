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
/// Sent to your tower → Starting <agent> → Open session. The progress lives in `SessionStarter`, so the sheet can be
/// left and reopened. The images of the brief (phone images mockup 5) are the sheet's own: a target switch and a sent
/// start keep them (Start a new one sends them again), leaving the sheet drops them.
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

    init(workbenchID: Int64, target: WorkbenchTarget?, fixed: Bool, onOpenSession: @escaping (Int64) -> Void) {
        self.workbenchID = workbenchID
        fixedTargetID = fixed ? target?.id : nil
        self.onOpenSession = onOpenSession
        // The header's New session is New Session on the Mac: no target.
        _draft = State(initialValue: StartSessionDraft(target: target, untargeted: !fixed && target == nil))
    }

    private var starter: SessionStarter { env.sessionStarts }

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
                    hasImages: images?.images.isEmpty == false,
                    imagesUploaded: images?.canSend ?? true,
                    loadingPhotos: loadingPhotos,
                    snapshot: env.workbenchReplica.snapshot,
                    grant: env.workbenchReplica.snapshot.grant(for: env.linkedDevice?.deviceID),
                    attempt: subject.flatMap(starter.attempt),
                    inFlight: starter.inFlight,
                    now: context.date,
                    startsTurnedOn: env.deviceSettings.startSessions
                ) {
                    content(model)
                } else {
                    ContentUnavailableView(
                        "Workbench not found",
                        systemImage: "hammer",
                        description: Text("It was removed on your tower.")
                    )
                }
            }
            .navigationTitle(SessionStartText.sheetTitle)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                }
            }
            .alert("Couldn't send", isPresented: Binding(get: { sendError != nil }, set: { if !$0 { sendError = nil } })) {
                Button("OK", role: .cancel) {}
            } message: {
                Text(sendError ?? "")
            }
        }
        .onAppear {
            if images == nil { images = env.activeSession.stagedImages(workbenchID: workbenchID) }
        }
        // Cancelled, swiped away or done: the images go with the draft.
        .onDisappear { if !camera { images?.clear() } }
    }

    @ViewBuilder
    private func content(_ model: StartSessionFormModel) -> some View {
        if let progress = model.progress {
            progressView(progress, model)
        } else {
            form(model)
        }
    }

    // MARK: - Form

    private func form(_ model: StartSessionFormModel) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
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
                if model.isUntargeted {
                    briefField(SessionStartText.taskLabel, model)
                } else if model.target != nil {
                    briefField("Brief the session gets", model)
                    if let caption = model.briefCaption {
                        Text(caption).font(TypeScale.meta).foregroundStyle(.secondary).padding(.horizontal, Spacing.small)
                    }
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
            if model.subject != nil {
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
        if model.existing == nil, model.startCaption == nil {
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
                        .accessibilityHint(existing.isLive ? "Opens the running session" : "Resumes the session on the tower")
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
                        dismiss()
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
            run { try await starter.start(targetID: id, params: params) }
        case .untargeted?:
            run { try await starter.startUntargeted(params: params) }
        case nil:
            break
        }
    }

    private func retry(_ row: PendingAction) {
        run { try await starter.retry(row) }
    }

    private func clear(_ model: StartSessionFormModel) {
        guard let subject = model.subject else { return }
        do {
            try starter.clear(subject)
        } catch {
            sendError = BoardWriteText.sendError(error)
        }
    }

    private func run(_ work: @escaping @MainActor () async throws -> Bool) {
        Task {
            do {
                _ = try await work()
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }
}
