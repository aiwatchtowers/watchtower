import ChatUI
import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// The New target sheet's state (phone images spec §6). Without images Add is done once the create is queued, and a
/// refusal shows on the board. With images it waits for the tower's answer: `applied` drops them, a refusal or an
/// unknown outcome keeps the whole draft, so the next Add is a new action that names the same uploads.
@MainActor
@Observable
final class NewBoardTargetForm {
    /// The tower's answer to the create sent last.
    enum Echo: Equatable {
        case applied
        case failed(String)
    }

    var draft: NewBoardTargetDraft
    var sendError: String?
    let images: StagedImages
    /// Photos picked from the library are still loading: not staged yet, so Add waits for them.
    var loadingPhotos = false
    /// From Add until the create is queued, and with images until its answer.
    private(set) var sending = false
    /// Nothing left to wait for: the sheet closes.
    private(set) var isDone = false

    /// The create with images that waits for its answer, then the refused one the next Add replaces.
    private var waitingID: String?
    @ObservationIgnored private var failedID: String?
    @ObservationIgnored private let writer: BoardWriter

    init(writer: BoardWriter, images: StagedImages, parentID: Int64?) {
        self.writer = writer
        self.images = images
        draft = NewBoardTargetDraft(workbenchID: images.workbenchID, parentID: parentID)
    }

    var canAdd: Bool { draft.canCreate && images.canSend && !loadingPhotos && !sending }

    /// The line under the fields: what Add does, then what the create waits for.
    func note(heartbeat: HeartbeatPayload?, now: Date) -> String {
        guard sending else { return "Your tower adds it to the board as todo." }
        return MacStatus(heartbeat: heartbeat, now: now).isOnline ? BoardWriteText.sending : BoardWriteText.waitingForMac
    }

    func add() async {
        guard canAdd else { return }
        sending = true
        draft.uploadIDs = images.uploadIDs
        let id = UUID().uuidString
        do {
            guard try await writer.create(draft, id: id, replacing: failedID) else {
                sending = false
                return
            }
            failedID = nil
            if draft.uploadIDs.isEmpty {
                sending = false
                isDone = true
            } else {
                waitingID = id
            }
        } catch {
            sending = false
            sendError = BoardWriteText.sendError(error)
        }
    }

    /// The answer to the create it waits for; nil while there is none. An applied row leaves `pending` before its
    /// echo reaches the writer, so a missing row says nothing.
    func echo(in pending: [PendingAction]) -> Echo? {
        guard let waitingID else { return nil }
        if writer.appliedCreates.contains(waitingID) { return .applied }
        guard let row = pending.first(where: { $0.id == waitingID && $0.state == .failed }) else { return nil }
        return .failed(row.failureText(fallback: BoardWriteText.genericFailure))
    }

    func settle(_ echo: Echo) {
        sending = false
        switch echo {
        case .applied:
            images.clear()
            isDone = true
        case let .failed(message):
            failedID = waitingID
            sendError = message
        }
        waitingID = nil
    }
}

/// New target on the board (spec §6.3): title (required), intent with up to
/// four images (pasted, from the library or the camera; phone images mockup
/// 6), priority (Medium by default) and a parent among this workbench's live
/// targets. Add sends `board_target_create` and closes, with images once the
/// Mac answered; the target appears when the Mac has added it.
struct NewBoardTargetSheet: View {
    let replica: WorkbenchReplicaModel
    @State private var form: NewBoardTargetForm
    @State private var camera = false
    @Environment(\.dismiss) private var dismiss

    /// `images`: a fresh set for the workbench the target goes to.
    init(replica: WorkbenchReplicaModel, writer: BoardWriter, images: StagedImages, parentID: Int64? = nil) {
        self.replica = replica
        _form = State(initialValue: NewBoardTargetForm(writer: writer, images: images, parentID: parentID))
    }

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.medium) {
                    SheetField(label: "Title") {
                        TextField("Title", text: $form.draft.title, axis: .vertical)
                            .lineLimit(2...4)
                            .accessibilityLabel("Title")
                    }
                    SheetField(label: "Intent (optional)") {
                        VStack(alignment: .leading, spacing: Spacing.small) {
                            WorkbenchImageStrip(images: form.images)
                            PastingTextField(
                                text: $form.draft.intent, placeholder: "Intent (optional)", lineLimit: 3...8,
                                minHeight: PhoneMetrics.minTouch * 2, onPasteImages: paste)
                            Divider()
                            ImageAddMenu(
                                remaining: form.images.remaining, allowsFiles: false, asButtons: true, cameraShown: $camera,
                                loading: $form.loadingPhotos
                            ) { form.images.add($0) }
                            .frame(maxWidth: .infinity, alignment: .trailing)
                        }
                    }
                    if let note = form.images.refusal ?? form.images.limitMessage {
                        Text(note)
                            .font(TypeScale.meta)
                            .foregroundStyle(.secondary)
                            .padding(.horizontal, Spacing.small)
                    }
                    VStack(alignment: .leading, spacing: 0) {
                        SettingsRow(title: "Priority") {
                            Picker("Priority", selection: $form.draft.priority) {
                                ForEach(WorkbenchTargetPriority.knownValues, id: \.self) {
                                    Text(BoardRowModel.priorityName($0)).tag($0)
                                }
                            }
                            .labelsHidden()
                        }
                        CardRowDivider()
                        SettingsRow(title: "Parent") {
                            Picker("Parent", selection: $form.draft.parentID) {
                                Text("None").tag(Int64?.none)
                                ForEach(NewBoardTargetDraft.parentOptions(workbenchID: form.draft.workbenchID, snapshot: replica.snapshot)) {
                                    Text($0.label).lineLimit(1).tag(Int64?.some($0.id))
                                }
                            }
                            .labelsHidden()
                        }
                    }
                    .card(.plain, padding: EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium))
                    TimelineView(.periodic(from: .now, by: 30)) { timeline in
                        Text(form.note(heartbeat: replica.snapshot.heartbeat, now: timeline.date))
                            .font(TypeScale.meta)
                            .foregroundStyle(.secondary)
                            .padding(.horizontal, Spacing.small)
                    }
                }
                .padding(Spacing.large)
                .disabled(form.sending)
            }
            .background(Color(.systemBackground))
            .safeAreaInset(edge: .bottom, spacing: 0) {
                PrimaryActionBar(primary: BarAction(title: "Add the target", isEnabled: form.canAdd) { Task { await form.add() } })
            }
            .navigationTitle("New target")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    // Once Add queued the create, leaving does not take it back.
                    Button(form.sending ? "Close" : "Cancel") { dismiss() }
                }
            }
            .alert("Couldn't send", isPresented: Binding(get: { form.sendError != nil }, set: { if !$0 { form.sendError = nil } })) {
                Button("OK", role: .cancel) {}
            } message: {
                Text(form.sendError ?? "")
            }
        }
        .onChange(of: form.echo(in: replica.snapshot.pending)) { _, echo in
            if let echo { form.settle(echo) }
        }
        .onChange(of: form.isDone) { if form.isDone { dismiss() } }
        // Cancelled or swiped away: the images go with the draft. The camera's full-screen cover only hides the sheet.
        .onDisappear { if !camera { form.images.clear() } }
    }

    private func paste(_ images: [Data]) { form.images.add(.pasted(images)) }
}
