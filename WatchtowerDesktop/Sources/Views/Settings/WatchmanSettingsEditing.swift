import DesignKit
import SwiftUI
import WatchtowerCore

/// Settings → Watchman's edits (phase 2), each a `WatchmanCenter` call: the
/// profile and limit edits run the CLI, the Goal Save and Reload use the
/// database. The view keeps only the open draft (and a refused Goal Save's
/// banner); the center keeps the lines.
struct WatchmanEditActions {
    var saveProfile: @MainActor (_ workbench: Int64, _ key: String, _ text: String) async -> Bool = { _, _, _ in false }
    var saveGoal: @MainActor (WatchmanGoalSave) async -> WatchmanGoalSaveResult = { _ in .failed }
    var reloadGoal: @MainActor (_ workbench: Int64) async -> Bool = { _ in false }
    var unpin: @MainActor (_ workbench: Int64, _ key: String) async -> Void = { _, _ in }
    var addLimit: @MainActor (WatchmanLimitKind, _ pattern: String) async -> Bool = { _, _ in false }
    var removeLimit: @MainActor (_ id: Int64) async -> Void = { _ in }
    var clearError: @MainActor (WatchmanEditSlot) -> Void = { _ in }
}

/// The one editor open on the screen: a profile entry (a category's text or
/// the sleep window) or the add-limit form.
enum WatchmanSettingsDraft: Equatable {
    case entry(workbench: Int64, key: String, text: String)
    case limit(kind: WatchmanLimitKind, pattern: String)

    func isEntry(workbench: Int64, key: String) -> Bool {
        if case let .entry(open, openKey, _) = self { return open == workbench && openKey == key }
        return false
    }
}

/// The text of the open entry draft for `workbench`/`key`; nil while
/// another editor (or none) is open.
@MainActor
func entryDraftText(_ draft: Binding<WatchmanSettingsDraft?>, workbench: Int64, key: String) -> Binding<String>? {
    guard case let .entry(open, openKey, _)? = draft.wrappedValue, open == workbench, openKey == key else { return nil }
    return Binding(
        get: {
            if case let .entry(_, _, text)? = draft.wrappedValue { return text }
            return ""
        },
        set: { draft.wrappedValue = .entry(workbench: workbench, key: key, text: $0) }
    )
}

/// An entry's editor in place: the text, its error line, the pinned note,
/// **Save** / **Cancel**.
struct WatchmanInlineEditor: View {
    @Binding var text: String
    let multiline: Bool
    var placeholder = ""
    let note: String
    let error: String?
    let saving: Bool
    let onSave: () -> Void
    let onCancel: () -> Void

    private typealias Copy = WatchmanSettingsCopy

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if multiline {
                TextEditor(text: $text)
                    .disabled(saving)
                    .font(.callout)
                    .scrollContentBackground(.hidden)
                    .padding(Spacing.small)
                    .frame(minHeight: ListLayout.rowMinHeight * 4)
                    .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control))
            } else {
                TextField(placeholder, text: $text)
                    .textFieldStyle(.kit)
                    .font(.body.monospacedDigit())
                    .frame(width: ListLayout.textColumn)
                    .disabled(saving)
                    .onSubmit(onSave)
            }
            if let error { WatchmanErrorLine(text: error) }
            Text(note).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            HStack(spacing: Spacing.regular) {
                Button(Copy.save, action: onSave).buttonStyle(.kitSecondary).disabled(saving)
                Button(Copy.cancel, action: onCancel).buttonStyle(.kitQuiet)
                if saving { ProgressView().controlSize(.small) }
            }
        }
    }
}

struct WatchmanErrorLine: View {
    let text: String

    var body: some View {
        Text(text).font(.caption).foregroundStyle(Tone.error).fixedSize(horizontal: false, vertical: true)
    }
}

// MARK: - Project goal

/// The Goal field's text: the stored goal until the owner types, then his
/// draft — a goal read later never overwrites it. A successful save drops
/// the draft, so the field shows the goal as Go stored it (trimmed,
/// clipped); a failed save keeps it.
struct WatchmanGoalDraft: Equatable {
    /// The workbench the field was opened for: its Save goes there, even
    /// after the selection changes (#2727 §6).
    let workbench: Int64
    private(set) var edited: String?
    /// The stored goal when the owner started typing ("" for none): the
    /// Save's compare-and-set base, so a goal a merge or another save wrote
    /// meanwhile is never overwritten.
    private(set) var loaded: String?
    /// The last Save of this draft that wrote nothing: its banner shows above
    /// the field until a Save or Reload, and a fresh field starts without one.
    private(set) var refusal: WatchmanGoalRefusal?

    init(workbench: Int64, refusal: WatchmanGoalRefusal? = nil) {
        self.workbench = workbench
        self.refusal = refusal
    }

    func text(stored: String?) -> String { edited ?? stored ?? "" }

    /// The field's setter: only a real change becomes a draft.
    mutating func edit(_ text: String, stored: String?) {
        guard text != self.text(stored: stored) else { return }
        if edited == nil { loaded = stored ?? "" }
        edited = text
    }

    /// What Save writes: this draft's workbench, the text it loaded (the
    /// stored one while nothing is typed) and the field's text.
    func save(stored: String?) -> WatchmanGoalSave {
        WatchmanGoalSave(workbench: workbench, loaded: edited == nil ? stored ?? "" : loaded ?? "",
                         text: text(stored: stored))
    }

    /// What a Save came back with: saved resets the field, a refusal keeps
    /// the text under its banner, a failure keeps it under the error line.
    mutating func apply(_ result: WatchmanGoalSaveResult) {
        switch result {
        case .saved: reset()
        case let .refused(refusal): self.refusal = refusal
        case .failed: refusal = nil
        }
    }

    /// Saved, or reloaded: the field shows the stored goal again.
    mutating func reset() {
        edited = nil
        loaded = nil
        refusal = nil
    }
}

/// One workbench's project goal (#2707): the field pre-filled from the
/// database, **Save**, the saved-at line and a failed save's line; a Save
/// that wrote nothing shows its banner above the field (#2727 §6).
struct WatchmanGoalSection: View {
    let row: WatchmanWorkbenchStatus
    let several: Bool
    let editing: WatchmanEditingData
    let save: @MainActor (WatchmanGoalSave) async -> WatchmanGoalSaveResult
    let reload: @MainActor (_ workbench: Int64) async -> Bool
    @State private var draft: WatchmanGoalDraft

    private typealias Copy = WatchmanSettingsCopy

    init(
        row: WatchmanWorkbenchStatus,
        several: Bool,
        editing: WatchmanEditingData,
        save: @escaping @MainActor (WatchmanGoalSave) async -> WatchmanGoalSaveResult,
        reload: @escaping @MainActor (_ workbench: Int64) async -> Bool = { _ in false },
        refusal: WatchmanGoalRefusal? = nil
    ) {
        (self.row, self.several, self.editing) = (row, several, editing)
        (self.save, self.reload) = (save, reload)
        _draft = State(initialValue: WatchmanGoalDraft(workbench: row.workbench, refusal: refusal))
    }

    var body: some View {
        let workbench = draft.workbench
        let stored = editing.goals[workbench]
        let readError = editing.goalReadErrors[workbench]
        if stored != nil || readError != nil {
            let slot = WatchmanEditSlot.goal(workbench: workbench)
            let saving = editing.saving.contains(slot)
            SettingsSection(title: Copy.goalTitle(name: row.name, several: several), caption: Copy.goalCaption) {
                if let readError {
                    Text(Copy.goalReadFailed(readError))
                        .font(.caption)
                        .foregroundStyle(Tone.warning)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if stored != nil {
                    if let refusal = draft.refusal {
                        WriteErrorBanner(
                            message: refusal.message, onClose: nil,
                            action: refusal.offersReload ? WriteErrorBanner.Action(title: Copy.reload) { reloadGoal() } : nil
                        )
                    }
                    TextEditor(text: Binding(get: { draft.text(stored: stored) },
                                             set: { draft.edit($0, stored: stored) }))
                        .disabled(saving)
                        .font(.callout)
                        .scrollContentBackground(.hidden)
                        .padding(Spacing.small)
                        .frame(minHeight: ListLayout.rowMinHeight * 3)
                        .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control))
                    HStack(spacing: Spacing.regular) {
                        if let savedAt = editing.goalSavedAt[workbench] {
                            Text(Copy.goalSaved(savedAt)).font(.caption).foregroundStyle(.secondary)
                        }
                        Spacer(minLength: Spacing.regular)
                        if saving { ProgressView().controlSize(.small) }
                        Button(Copy.save) { saveDraft(stored) }
                            .buttonStyle(.kitSecondary)
                            .disabled(saving)
                    }
                    if let error = editing.errors[slot] { WatchmanErrorLine(text: error) }
                }
            }
        }
    }

    private func saveDraft(_ stored: String?) {
        let request = draft.save(stored: stored)
        Task {
            let result = await save(request)
            draft.apply(result)
        }
    }

    private func reloadGoal() {
        let before = draft
        Task {
            // The field is disabled while it reloads; still, only a draft
            // untouched since Reload was pressed is dropped.
            if await reload(before.workbench), draft == before { draft.reset() }
        }
    }
}

// MARK: - What Watchman learned

/// One learned workbench's category texts: each with **Edit**, and
/// **Unpin** on a text the owner pinned.
struct WatchmanProfileSection: View {
    let row: WatchmanWorkbenchStatus
    let several: Bool
    let editing: WatchmanEditingData
    let actions: WatchmanEditActions
    @Binding var draft: WatchmanSettingsDraft?

    private typealias Copy = WatchmanSettingsCopy

    var body: some View {
        SettingsSection(title: Copy.profileTitle(name: row.name, several: several), caption: Copy.profileCaption) {
            if let readError = editing.profileReadErrors[row.workbench] {
                Text(Copy.profileReadFailed(readError))
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let profile = editing.profiles[row.workbench] {
                if profile.categories.isEmpty {
                    Text(Copy.profileEmpty).font(.callout).foregroundStyle(.secondary)
                }
                ForEach(profile.categories, id: \.key) { entry($0) }
            } else if editing.isLoadingProfile(row.workbench) {
                HStack(spacing: Spacing.regular) {
                    ProgressView().controlSize(.small)
                    Text(Copy.profileLoading).font(.callout).foregroundStyle(.secondary)
                }
            }
        }
    }

    private func entry(_ entry: WatchmanProfileEntry) -> some View {
        let slot = WatchmanEditSlot.profile(workbench: row.workbench, key: entry.key)
        let saving = editing.saving.contains(slot)
        let text = entryDraftText($draft, workbench: row.workbench, key: entry.key)
        return VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.regular) {
                Text(entry.key).font(.callout.weight(.semibold))
                OutlineTag(text: entry.pinned ? Copy.profilePinned : Copy.profileLearned(entry.updatedAt))
                Spacer(minLength: Spacing.regular)
                if text == nil {
                    Button(Copy.edit) {
                        actions.clearError(slot)
                        draft = .entry(workbench: row.workbench, key: entry.key, text: entry.text)
                    }
                    .buttonStyle(.kitSecondary)
                    .disabled(saving)
                    if entry.pinned {
                        Button(Copy.unpin) { Task { await actions.unpin(row.workbench, entry.key) } }
                            .buttonStyle(.kitQuiet)
                            .disabled(saving)
                    }
                }
            }
            .frame(minHeight: ListLayout.rowMinHeight)
            if let text {
                WatchmanInlineEditor(
                    text: text, multiline: true, note: Copy.profilePinnedNote, error: editing.errors[slot],
                    saving: saving,
                    onSave: { save(entry.key, text.wrappedValue) },
                    onCancel: {
                        actions.clearError(slot)
                        draft = nil
                    }
                )
            } else {
                ForEach(Array(entry.lines.enumerated()), id: \.offset) { _, line in
                    HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                        Text(Copy.bullet).foregroundStyle(.secondary)
                        Text(line).fixedSize(horizontal: false, vertical: true)
                    }
                    .font(.callout)
                }
                if let error = editing.errors[slot] { WatchmanErrorLine(text: error) }
            }
        }
        .padding(.bottom, Spacing.small)
    }

    private func save(_ key: String, _ text: String) {
        let workbench = row.workbench
        Task {
            if await actions.saveProfile(workbench, key, text), draft?.isEntry(workbench: workbench, key: key) == true {
                draft = nil
            }
        }
    }
}

// MARK: - Your hard limits

/// The owner's limits with **Remove** (confirmed), **Add a Limit…** and its
/// form, then the built-in rows on one read-only line.
struct WatchmanLimitsSection: View {
    let editing: WatchmanEditingData
    let actions: WatchmanEditActions
    @Binding var draft: WatchmanSettingsDraft?
    /// The owner's row whose **Remove** waits for confirmation.
    @State private var removing: WatchmanLimitRow?

    private typealias Copy = WatchmanSettingsCopy

    var body: some View {
        let rows = editing.limits?.rows ?? []
        let saving = editing.saving.contains(.limits)
        SettingsSection(title: Copy.limitsTitle, caption: Copy.limitsCaption) {
            if let readError = editing.limitsReadError {
                Text(Copy.limitsReadFailed(readError))
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .fixedSize(horizontal: false, vertical: true)
            }
            ForEach(rows.filter { !$0.isBuiltin }, id: \.removableID) { ownerRow($0, saving: saving) }
            if case let .limit(kind, pattern)? = draft {
                form(kind: kind, pattern: pattern, saving: saving)
            } else {
                if let error = editing.errors[.limits] { WatchmanErrorLine(text: error) }
                Button(Copy.addLimit) {
                    actions.clearError(.limits)
                    draft = .limit(kind: .command, pattern: "")
                }
                .buttonStyle(.kitSecondary)
                .disabled(editing.limits == nil)
            }
            if let builtin = editing.limits?.builtin, !builtin.isEmpty {
                HStack(spacing: Spacing.regular) {
                    Image(systemName: "lock").foregroundStyle(.secondary)
                    Text(Copy.builtinSummary(builtin)).font(.caption).foregroundStyle(.secondary)
                }
                .help(Copy.builtinHelp(builtin))
                .padding(.top, Spacing.small)
            }
        }
        .confirmationDialog(
            removing.map { Copy.removeConfirmTitle($0.text) } ?? "",
            isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }),
            presenting: removing
        ) { row in
            Button(Copy.remove, role: .destructive) {
                if let id = row.removableID { Task { await actions.removeLimit(id) } }
            }
            Button(Copy.cancel, role: .cancel) {}
        } message: { _ in
            Text(Copy.removeConfirmMessage)
        }
    }

    private func ownerRow(_ row: WatchmanLimitRow, saving: Bool) -> some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "hand.raised").foregroundStyle(.secondary)
            Text(row.text).font(.callout.monospaced())
            if let kind = row.kind { OutlineTag(text: Copy.limitKind(kind)) }
            Spacer(minLength: Spacing.regular)
            if row.removableID != nil {
                Button(Copy.remove) { removing = row }
                    .buttonStyle(.kitQuiet)
                    .disabled(saving)
            }
        }
        .frame(minHeight: ListLayout.rowMinHeight)
    }

    private func form(kind: WatchmanLimitKind, pattern: String, saving: Bool) -> some View {
        let kindBinding = Binding(
            get: { kind },
            set: { draft = .limit(kind: $0, pattern: pattern) }
        )
        let patternBinding = Binding(
            get: { pattern },
            set: { draft = .limit(kind: kind, pattern: $0) }
        )
        return VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.regular) {
                KitSegmentedPicker(
                    title: Copy.limitKindTitle, selection: kindBinding,
                    segments: WatchmanLimitKind.allCases.map { KitSegment(value: $0, title: Copy.limitKind($0)) }
                )
                TextField(Copy.limitPlaceholder(kind), text: patternBinding)
                    .textFieldStyle(.kit)
                    .font(.body.monospaced())
                    .onSubmit { add(kind, pattern) }
            }
            .disabled(saving)
            Text(Copy.limitHint(kind)).font(.caption).foregroundStyle(.secondary)
            if let error = editing.errors[.limits] { WatchmanErrorLine(text: error) }
            HStack(spacing: Spacing.regular) {
                Button(Copy.add) { add(kind, pattern) }.buttonStyle(.kitSecondary).disabled(saving)
                Button(Copy.cancel) {
                    actions.clearError(.limits)
                    draft = nil
                }
                .buttonStyle(.kitQuiet)
                if saving { ProgressView().controlSize(.small) }
            }
        }
        .padding(.vertical, Spacing.small)
    }

    private func add(_ kind: WatchmanLimitKind, _ pattern: String) {
        Task {
            if await actions.addLimit(kind, pattern), case .limit? = draft { draft = nil }
        }
    }
}
