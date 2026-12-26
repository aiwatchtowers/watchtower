import ChatUI
import DesignKit
import SwiftUI
import WatchtowerCore

/// The Watchman section's calls of `WatchmanCenter` for its workbench: the
/// learning, the rules (the CLI) and the goal (the database). The view keeps
/// only the open draft and a refused goal Save's banner; the center keeps
/// the lines.
struct WatchmanEditActions {
    var startLearning: @MainActor () async -> Void = {}
    var runBacktest: @MainActor () async -> Void = {}
    var retry: @MainActor () async -> Void = {}
    var saveProfile: @MainActor (_ key: String, _ text: String) async -> Bool = { _, _ in false }
    var unpin: @MainActor (_ key: String) async -> Void = { _ in }
    var saveGoal: @MainActor (WatchmanGoalSave) async -> WatchmanGoalSaveResult = { _ in .failed }
    var reloadGoal: @MainActor (_ workbench: Int64) async -> Bool = { _ in false }
    var clearError: @MainActor (WatchmanEditSlot) -> Void = { _ in }
}

struct WatchmanErrorLine: View {
    let text: String

    var body: some View {
        Text(text).font(.caption).foregroundStyle(Tone.error).fixedSize(horizontal: false, vertical: true)
    }
}

// MARK: - Project goal

/// A failed goal read with **Retry**; nothing else reads it again while the
/// section stays open.
struct WatchmanGoalReadError: View {
    let message: String
    let workbench: Int64
    let editing: WatchmanEditingData
    let reload: @MainActor (_ workbench: Int64) async -> Bool

    var body: some View {
        HStack(spacing: Spacing.regular) {
            WatchmanErrorLine(text: WatchmanSettingsCopy.goalReadFailed(message))
            Button(WatchmanSettingsCopy.retry) { Task { _ = await reload(workbench) } }
                .buttonStyle(.kitSecondary)
                .disabled(editing.saving.contains(.goal(workbench: workbench)))
        }
    }
}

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

/// The goal's editor (#2707): the field pre-filled from the database,
/// **Save** and **Cancel**, a failed save's line; a Save that wrote nothing
/// shows its banner above the field (#2727 §6).
struct WatchmanGoalSection: View {
    let editing: WatchmanEditingData
    let save: @MainActor (WatchmanGoalSave) async -> WatchmanGoalSaveResult
    let reload: @MainActor (_ workbench: Int64) async -> Bool
    /// Saved (true) or cancelled.
    let onClose: @MainActor (_ saved: Bool) -> Void
    @State private var draft: WatchmanGoalDraft

    private typealias Copy = WatchmanSettingsCopy

    init(
        workbench: Int64,
        editing: WatchmanEditingData,
        save: @escaping @MainActor (WatchmanGoalSave) async -> WatchmanGoalSaveResult,
        reload: @escaping @MainActor (_ workbench: Int64) async -> Bool = { _ in false },
        onClose: @escaping @MainActor (_ saved: Bool) -> Void = { _ in },
        refusal: WatchmanGoalRefusal? = nil
    ) {
        (self.editing, self.save, self.reload, self.onClose) = (editing, save, reload, onClose)
        _draft = State(initialValue: WatchmanGoalDraft(workbench: workbench, refusal: refusal))
    }

    var body: some View {
        let workbench = draft.workbench
        let stored = editing.goals[workbench]
        let slot = WatchmanEditSlot.goal(workbench: workbench)
        let saving = editing.saving.contains(slot)
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(Copy.goalCaption)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if let readError = editing.goalReadErrors[workbench] {
                WatchmanGoalReadError(message: readError, workbench: workbench, editing: editing) { _ in
                    await Self.reload($draft, stored: stored, with: reload)
                }
            }
            if stored != nil {
                if let refusal = draft.refusal {
                    WriteErrorBanner(
                        message: refusal.message, onClose: nil,
                        action: refusal.offersReload ? WriteErrorBanner.Action(title: Copy.reload) {
                            Task { _ = await Self.reload($draft, stored: stored, with: reload) }
                        } : nil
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
                if let error = editing.errors[slot] { WatchmanErrorLine(text: error) }
            }
            HStack(spacing: Spacing.regular) {
                if stored != nil {
                    Button(Copy.save) { ComposedText.commit { saveDraft(stored) } }.buttonStyle(.kitSecondary).disabled(saving)
                }
                Button(Copy.cancel) { onClose(false) }.buttonStyle(.kitQuiet).disabled(saving)
                if saving { ProgressView().controlSize(.small) }
            }
        }
    }

    private func saveDraft(_ stored: String?) {
        let request = draft.save(stored: stored)
        Task {
            let result = await save(request)
            draft.apply(result)
            if result == .saved { onClose(true) }
        }
    }

    /// Reload on the banner, and Retry of a failed read. With the banner
    /// shown, both drop the draft once the goal is read; a Retry without it
    /// (`stored` was never read, or nothing was refused) keeps the typed text.
    static func reload(
        _ draft: Binding<WatchmanGoalDraft>,
        stored: String?,
        with reload: @MainActor (_ workbench: Int64) async -> Bool
    ) async -> Bool {
        let before = draft.wrappedValue
        guard await reload(before.workbench) else { return false }
        // The field is disabled while it reloads; still, only a draft
        // untouched since the press is dropped.
        if stored != nil, before.refusal?.offersReload == true, draft.wrappedValue == before {
            draft.wrappedValue.reset()
        }
        return true
    }
}

// MARK: - Learned rules

/// The one rule editor open: a category and its text.
struct WatchmanRuleDraft: Equatable {
    let key: String
    var text: String
}

/// What Watchman learned on the workbench, a line per category: each with
/// **Edit**, and **Unpin** on a text the owner pinned.
struct WatchmanRulesRow: View {
    let workbench: Int64
    let editing: WatchmanEditingData
    let actions: WatchmanEditActions
    @Binding var draft: WatchmanRuleDraft?

    private typealias Copy = WatchmanSettingsCopy

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(WatchmanSetupCopy.rulesTitle).font(.body)
            if let readError = editing.profileReadErrors[workbench] {
                Text(Copy.profileReadFailed(readError))
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let profile = editing.profiles[workbench] {
                if profile.categories.isEmpty { small(Copy.profileEmpty) }
                ForEach(profile.categories, id: \.key) { entry($0) }
            } else if editing.isLoadingProfile(workbench) {
                HStack(spacing: Spacing.regular) {
                    ProgressView().controlSize(.small)
                    small(Copy.profileLoading)
                }
            }
        }
    }

    @ViewBuilder
    private func entry(_ entry: WatchmanProfileEntry) -> some View {
        let slot = WatchmanEditSlot.profile(workbench: workbench, key: entry.key)
        let saving = editing.saving.contains(slot)
        if draft?.key == entry.key {
            editor(entry.key, slot: slot, saving: saving)
        } else {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                HStack(spacing: Spacing.regular) {
                    small(WatchmanSetupCopy.rule(entry))
                    Spacer(minLength: Spacing.regular)
                    Button(Copy.edit) {
                        actions.clearError(slot)
                        draft = WatchmanRuleDraft(key: entry.key, text: entry.text)
                    }
                    .buttonStyle(.kitQuiet)
                    .disabled(saving)
                    .accessibilityLabel("\(Copy.edit) \(entry.key)")
                    if entry.pinned {
                        Button(Copy.unpin) { Task { await actions.unpin(entry.key) } }
                            .buttonStyle(.kitQuiet)
                            .disabled(saving)
                            .accessibilityLabel("\(Copy.unpin) \(entry.key)")
                    }
                }
                if let error = editing.errors[slot] { WatchmanErrorLine(text: error) }
            }
        }
    }

    private func editor(_ key: String, slot: WatchmanEditSlot, saving: Bool) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            TextEditor(text: Binding(get: { draft?.text ?? "" },
                                     set: { if draft?.key == key { draft?.text = $0 } }))
                .disabled(saving)
                .font(.callout)
                .scrollContentBackground(.hidden)
                .padding(Spacing.small)
                .frame(minHeight: ListLayout.rowMinHeight * 4)
                .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control))
            if let error = editing.errors[slot] { WatchmanErrorLine(text: error) }
            small(Copy.profilePinnedNote)
            HStack(spacing: Spacing.regular) {
                Button(Copy.save) { ComposedText.commit { save(key) } }.buttonStyle(.kitSecondary).disabled(saving)
                Button(Copy.cancel) {
                    actions.clearError(slot)
                    draft = nil
                }
                .buttonStyle(.kitQuiet)
                if saving { ProgressView().controlSize(.small) }
            }
        }
    }

    private func save(_ key: String) {
        guard let text = draft?.text else { return }
        Task {
            if await actions.saveProfile(key, text), draft?.key == key { draft = nil }
        }
    }

    private func small(_ text: String) -> some View {
        Text(text).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
    }
}
