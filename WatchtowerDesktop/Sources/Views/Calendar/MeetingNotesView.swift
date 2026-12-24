import SwiftUI
import WatchtowerCore

struct MeetingNotesView: View {
    let eventID: String
    @Environment(AppState.self) private var appState

    @State private var notes: [MeetingNote] = []
    @State private var newQuestionText = ""
    @State private var newNoteText = ""
    @State private var creatingTaskForID: Int64?
    @State private var errorMessage: String?
    /// A note, topic or action-item insert is in flight (`saveMeetingNote`).
    @State private var isSavingNote = false
    @State private var showExtractSheet = false
    @State private var recap: MeetingRecap?
    /// MEETPRIV-01/02: a recap a private recording owns shows here, but
    /// none of its AI actions does (`EventRecapGate`). Closed until loaded.
    @State private var recapGate = EventRecapGate(ownedByPrivateRecording: true)
    @State private var showRecapSheet = false

    var body: some View {
        VStack(alignment: .leading, spacing: 20) {
            if let error = errorMessage {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(.red)
                    .padding(.horizontal)
            }
            recapSection
            VStack(alignment: .leading, spacing: 0) { // the recordings bring their own gap
                TranscriptSectionView(
                    eventID: eventID,
                    hasRecap: recap != nil
                ) { loadNotes() }
                questionsSection
            }
            notesSection
        }
        .onAppear { loadNotes() }
        .sheet(isPresented: $showExtractSheet) {
            ExtractMeetingTopicsSheet(
                eventID: eventID,
                existingTopicSortOrderCeiling: questions.last?.sortOrder ?? -1,
                onCreated: { loadNotes() }
            )
        }
        .sheet(isPresented: $showRecapSheet) {
            GenerateRecapSheet(
                eventID: eventID,
                prefilledText: recapGate.prefilledText(recap),
                onCompleted: { loadNotes() }
            )
        }
    }

    // MARK: - Questions Section

    private var questionsSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 6) {
                Image(systemName: "checklist")
                    .foregroundStyle(.blue)
                Text("Discussion Topics")
                    .font(.headline)
                Spacer()
                Button {
                    showExtractSheet = true
                } label: {
                    Label("Paste and extract", systemImage: "sparkles")
                        .font(.caption)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
            }
            .padding(.top, 4)

            VStack(alignment: .leading, spacing: 6) {
                ForEach(questions) { note in
                    questionRow(note)
                }
            }

            addTopicRow
        }
    }

    private func questionRow(_ note: MeetingNote) -> some View {
        let accent: Color = note.isChecked ? .green : .blue
        return HStack(alignment: .top, spacing: 0) {
            Rectangle()
                .fill(accent)
                .frame(width: 3)

            HStack(alignment: .top, spacing: 8) {
                Button {
                    toggleChecked(note)
                } label: {
                    Image(systemName: note.isChecked ? "checkmark.circle.fill" : "circle")
                        .foregroundStyle(note.isChecked ? .green : .secondary)
                        .font(.callout)
                }
                .buttonStyle(.plain)
                .padding(.top, 1)

                Text(note.text)
                    .font(.callout)
                    .textSelection(.enabled)
                    .strikethrough(note.isChecked)
                    .foregroundStyle(note.isChecked ? .secondary : .primary)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)

                noteActions(note)
            }
            .padding(10)
        }
        .background(accent.opacity(0.05), in: RoundedRectangle(cornerRadius: 6))
    }

    private var addTopicRow: some View {
        HStack(spacing: 6) {
            Image(systemName: "plus.circle")
                .foregroundStyle(.secondary)
                .font(.caption)
            TextField("Add a topic...", text: $newQuestionText, axis: .vertical)
                .textFieldStyle(.plain)
                .font(.callout)
                .lineLimit(1...3)
                .onSubmit { addQuestion() }
        }
        .padding(.vertical, 4)
        .padding(.horizontal, 10)
        .background(
            Color.secondary.opacity(0.04),
            in: RoundedRectangle(cornerRadius: 6)
        )
    }

    // MARK: - Notes Section

    private var notesSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 6) {
                Image(systemName: "note.text")
                    .foregroundStyle(.blue)
                Text("Meeting Notes")
                    .font(.headline)
                Spacer()
                Button {
                    showRecapSheet = true
                } label: {
                    Label("Recap from text", systemImage: "sparkles")
                        .font(.caption)
                }
                .buttonStyle(.bordered)
                .controlSize(.small)
                // The CLI refuses to replace a private recording's recap too.
                .disabled(!recapGate.offersAIActions)
                .help(recapGate.offersAIActions ? "" : PrivateRecordingCopy.notSentToAI)
            }
            .padding(.top, 4)

            VStack(alignment: .leading, spacing: 6) {
                ForEach(freeformNotes) { note in
                    noteRow(note)
                }
            }

            addNoteRow
        }
    }

    private func noteRow(_ note: MeetingNote) -> some View {
        HStack(alignment: .top, spacing: 0) {
            Rectangle()
                .fill(Color.orange)
                .frame(width: 3)

            HStack(alignment: .top, spacing: 8) {
                Text(note.text)
                    .font(.callout)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)

                noteActions(note)
            }
            .padding(10)
        }
        .background(Color.orange.opacity(0.05), in: RoundedRectangle(cornerRadius: 6))
    }

    private var addNoteRow: some View {
        HStack(alignment: .top, spacing: 6) {
            Image(systemName: "plus.circle")
                .foregroundStyle(.secondary)
                .font(.caption)
                .padding(.top, 4)
            TextField("Add a note...", text: $newNoteText, axis: .vertical)
                .textFieldStyle(.plain)
                .font(.callout)
                .lineLimit(1...5)
                .onSubmit { addNote() }
        }
        .padding(.vertical, 4)
        .padding(.horizontal, 10)
        .background(
            Color.secondary.opacity(0.04),
            in: RoundedRectangle(cornerRadius: 6)
        )
    }

    // MARK: - Actions

    private func noteActions(_ note: MeetingNote) -> some View {
        HStack(spacing: 6) {
            if let taskID = note.taskID {
                Label("#\(taskID)", systemImage: "checkmark.circle.fill")
                    .labelStyle(.titleAndIcon)
                    .font(.caption2)
                    .foregroundStyle(.green)
            } else {
                Button {
                    createTask(from: note)
                } label: {
                    Image(systemName: creatingTaskForID == note.id ? "hourglass" : "checkmark.circle")
                        .font(.caption)
                        .foregroundStyle(.blue)
                }
                .buttonStyle(.plain)
                .disabled(creatingTaskForID == note.id)
                .help("Create task from this note")
            }

            Button {
                deleteNote(note)
            } label: {
                Image(systemName: "trash")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .buttonStyle(.plain)
            .help("Delete")
        }
    }

    // MARK: - Filtered Lists

    private var questions: [MeetingNote] {
        notes.filter { $0.type == .question }
    }

    private var freeformNotes: [MeetingNote] {
        notes.filter { $0.type == .note }
    }

    // MARK: - Recap Section

    @ViewBuilder
    private var recapSection: some View {
        if let recap, let content = recap.parsed {
            VStack(alignment: .leading, spacing: 10) {
                HStack(spacing: 6) {
                    Image(systemName: "sparkles")
                        .foregroundStyle(.purple)
                    Text("AI Recap")
                        .font(.headline)
                    Spacer()
                    if recapGate.offersAIActions {
                        Button {
                            showRecapSheet = true
                        } label: {
                            Label("Re-generate", systemImage: "arrow.triangle.2.circlepath")
                                .font(.caption)
                        }
                        .buttonStyle(.kitSecondary)
                        .controlSize(.small)
                    } else {
                        PrivateRecordingNotice()
                    }
                }

                if !content.summary.isEmpty {
                    Text(content.summary)
                        .font(.callout)
                        .textSelection(.enabled)
                }

                if !content.keyDecisions.isEmpty {
                    recapSubsection(title: "Decisions", items: content.keyDecisions)
                }

                if !content.actionItems.isEmpty {
                    actionItemsSubsection(items: content.actionItems)
                }

                if !content.openQuestions.isEmpty {
                    recapSubsection(title: "Open questions", items: content.openQuestions)
                }

                Text("Generated \(formattedTime(recap.updatedAt))")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }
            .padding(10)
            .background(Color.purple.opacity(0.05), in: RoundedRectangle(cornerRadius: 8))
        }
    }

    private func recapSubsection(title: String, items: [String]) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title)
                .font(.subheadline)
                .fontWeight(.medium)
            ForEach(Array(items.enumerated()), id: \.offset) { _, text in
                HStack(alignment: .top, spacing: 6) {
                    Text("•").foregroundStyle(.secondary)
                    Text(text)
                        .font(.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
        }
    }

    private func actionItemsSubsection(items: [String]) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("Action items")
                .font(.subheadline)
                .fontWeight(.medium)
            ForEach(Array(items.enumerated()), id: \.offset) { _, text in
                HStack(alignment: .top, spacing: 6) {
                    Text("•").foregroundStyle(.secondary)
                    Text(text)
                        .font(.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)

                    if !recapGate.offersAIActions {
                        EmptyView()
                    } else if freeformNotes.contains(where: { $0.text == text }) {
                        Label("Added", systemImage: "checkmark")
                            .labelStyle(.titleAndIcon)
                            .font(.caption2)
                            .foregroundStyle(.green)
                    } else {
                        Button {
                            addActionItemToNotes(text)
                        } label: {
                            Label("+ to notes", systemImage: "plus")
                                .font(.caption2)
                        }
                        .buttonStyle(.borderless)
                        .disabled(isSavingNote)
                    }
                }
            }
        }
    }

    private func formattedTime(_ iso: String) -> String {
        let f = ISO8601DateFormatter()
        guard let date = f.date(from: iso) else { return iso }
        let rel = RelativeDateTimeFormatter()
        rel.unitsStyle = .abbreviated
        return rel.localizedString(for: date, relativeTo: Date())
    }

    // Every write below runs off the main thread (`await dbPool.write`): a
    // database busy with the daemon never freezes the meeting pane, and the
    // list reloads once the write lands.

    private func addActionItemToNotes(_ text: String) {
        guard recapGate.offersAIActions, let db = appState.databaseManager else { return }
        let nextSort = (freeformNotes.last?.sortOrder ?? -1) + 1
        Task {
            // Checked again now: the recording may have turned private since
            // the page loaded, and "+ to notes" has no CLI backstop.
            let gate = await EventRecapGate.current(db.dbPool, eventID: eventID)
            recapGate = gate
            guard gate.offersAIActions else { return }
            guard await saveMeetingNote(asQuestion: false, text: text, sortOrder: nextSort, once: true) else { return }
            loadNotes()
        }
    }

    // MARK: - Data Operations

    private func loadNotes() {
        guard let db = appState.databaseManager else { return }
        do {
            notes = try db.dbPool.read { dbConn in
                try MeetingNoteQueries.fetchForEvent(dbConn, eventID: eventID)
            }
            recap = try? db.dbPool.read { dbConn in
                try MeetingRecapQueries.fetch(dbConn, eventID: eventID)
            }
            // A failed read keeps the gate closed: no AI action on a recap
            // whose owner could not be checked.
            recapGate = (try? db.dbPool.read { dbConn in
                try EventRecapGate.load(dbConn, eventID: eventID)
            }) ?? EventRecapGate(ownedByPrivateRecording: true)
        } catch {
            // Silent: table may not exist yet on older DB schema versions
        }
    }

    private func addQuestion() {
        let trimmed = newQuestionText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        let submittedDraft = newQuestionText
        let sortOrder = (questions.last?.sortOrder ?? -1) + 1
        // The text stays in the field until the row exists: a failed write
        // loses nothing, and text entered meanwhile is never wiped.
        Task {
            guard await saveMeetingNote(asQuestion: true, text: trimmed, sortOrder: sortOrder) else { return }
            if newQuestionText == submittedDraft { newQuestionText = "" }
            loadNotes()
        }
    }

    private func addNote() {
        let trimmed = newNoteText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        let submittedDraft = newNoteText
        let sortOrder = (freeformNotes.last?.sortOrder ?? -1) + 1
        // As in `addQuestion`: cleared only once the row exists.
        Task {
            guard await saveMeetingNote(asQuestion: false, text: trimmed, sortOrder: sortOrder) else { return }
            if newNoteText == submittedDraft { newNoteText = "" }
            loadNotes()
        }
    }

    /// One pending insert at a time (`isSavingNote`): a second Enter while
    /// the first waits adds nothing twice, and the next sort order is read
    /// only after the previous row is on the list. True once the row exists;
    /// the caller then updates the screen. `once` adds nothing when the event has
    /// a note with this text: a second quick click, or a page that is behind.
    private func saveMeetingNote(asQuestion: Bool, text: String, sortOrder: Int, once: Bool = false) async -> Bool {
        guard !isSavingNote, let db = appState.databaseManager else { return false }
        let eventID = eventID
        isSavingNote = true
        defer { isSavingNote = false }
        do {
            try await db.dbPool.write { dbConn in
                let type: MeetingNote.NoteType = asQuestion ? .question : .note
                if once, try MeetingNoteQueries.fetchForEvent(dbConn, eventID: eventID)
                    .contains(where: { $0.type == type && $0.text == text }) { return }
                _ = try MeetingNoteQueries.create(
                    dbConn, eventID: eventID, type: type, text: text, sortOrder: sortOrder)
            }
            return true
        } catch {
            errorMessage = error.localizedDescription
            return false
        }
    }

    private func toggleChecked(_ note: MeetingNote) {
        guard let id = note.id else { return }
        guard let db = appState.databaseManager else { return }
        Task {
            do {
                try await db.dbPool.write { dbConn in
                    try MeetingNoteQueries.toggleChecked(dbConn, id: id)
                }
                loadNotes()
            } catch {
                // A note deleted elsewhere leaves the list instead of failing again.
                if error is RowNotFoundError { loadNotes() }
                errorMessage = error.localizedDescription
            }
        }
    }

    private func deleteNote(_ note: MeetingNote) {
        guard let id = note.id else { return }
        guard let db = appState.databaseManager else { return }
        Task {
            do {
                try await db.dbPool.write { dbConn in
                    try MeetingNoteQueries.delete(dbConn, id: id)
                }
                loadNotes()
            } catch {
                errorMessage = error.localizedDescription
            }
        }
    }

    private func createTask(from note: MeetingNote) {
        guard let noteID = note.id, creatingTaskForID != noteID else { return }
        guard let db = appState.databaseManager else { return }
        let text = note.text

        creatingTaskForID = noteID
        Task {
            defer { creatingTaskForID = nil }
            do {
                try await db.dbPool.write { dbConn in
                    let today = TargetQueries.todayDateString()
                    let id = try TargetQueries.create(
                        dbConn,
                        text: text,
                        level: "day",
                        periodStart: today,
                        periodEnd: today,
                        sourceType: "manual",
                        sourceID: "meeting_note:\(noteID)"
                    )
                    try MeetingNoteQueries.setTaskID(dbConn, noteID: noteID, taskID: Int64(id))
                }
                loadNotes()
            } catch {
                if error is RowNotFoundError { loadNotes() }
                errorMessage = error.localizedDescription
            }
        }
    }
}
