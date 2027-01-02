import SwiftUI
import WatchtowerCore

/// A module that is not set up, the same everywhere: what it does, Try and
/// Remove (quiet start spec §2.1). `compact` is a row on Home and in the
/// Inbox, `stacked` the same row with its buttons under the text, for a panel
/// too narrow for them beside it, `full` the module's tab. Remove, its dialog
/// and its reason are inside, so a screen only places it.
struct ModuleNotSetUpView: View {
    enum Size { case compact, stacked, full }

    let row: ModuleRow
    let store: ModuleStateStore
    let size: Size
    /// Shown above the name in the full size.
    var icon: String?
    /// The reason of a failed press takes the note's place, so the row grows
    /// by one line at most (Home's folded card).
    var hasRoomForOneNote = false
    /// How many lines the sentence of a compact row may take; nil: all it needs.
    var sentenceLines: Int? = 2

    static let closedLine = SidebarHiddenReason.policy.text

    var body: some View {
        Group {
            switch size {
            case .compact: compact
            case .stacked: stacked
            case .full: full
            }
        }
    }

    private var compact: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(row.name).font(.callout.weight(.medium))
                Text(row.sentence).font(.caption).foregroundStyle(.secondary).lineLimit(sentenceLines)
                notes
            }
            Spacer(minLength: Spacing.regular)
            buttons
        }
        .controlSize(.small)
    }

    private var stacked: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(row.name).font(.callout.weight(.medium))
            Text(row.sentence).font(.caption).foregroundStyle(.secondary)
            notes
            HStack(spacing: Spacing.regular) { buttons }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .controlSize(.small)
    }

    private var full: some View {
        VStack(spacing: Spacing.medium) {
            if let icon {
                Image(systemName: icon).font(.largeTitle).foregroundStyle(.secondary)
            }
            Text(row.name).font(.headline)
            Text(row.sentence)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .frame(maxWidth: PaneWidth.narrowPage)
            notes.multilineTextAlignment(.center)
            HStack(spacing: Spacing.regular) { buttons }
        }
    }

    /// Why Try is absent, where it leads or what else it does, and why the last press did not land.
    @ViewBuilder private var notes: some View {
        let error = store.errors[row.id]
        if error == nil || !hasRoomForOneNote { note }
        if let error {
            Text(error).font(.caption).foregroundStyle(.red)
        }
    }

    @ViewBuilder private var note: some View {
        if store.presence(row.id) == .closedByOrganization {
            Label(Self.closedLine, systemImage: "lock.fill").font(.caption).foregroundStyle(.secondary)
        } else if store.tryModule(row.id) == .connectFullSlack {
            Text(FeatureReadiness.line(.needsFullSlack)).font(.caption).foregroundStyle(.secondary)
        } else if let note = store.tryNote(row.id) {
            Text(note).font(.caption).foregroundStyle(.secondary).lineLimit(1)
        }
    }

    @ViewBuilder private var buttons: some View {
        let isBusy = store.busy.contains(row.id)
        if isBusy { ProgressView().controlSize(.small) }
        if store.tryModule(row.id) != nil {
            if size == .full {
                tryButton.buttonStyle(.kitPrimary).disabled(isBusy)
            } else {
                tryButton.buttonStyle(.kitSecondary).disabled(isBusy)
            }
        }
        ModuleRemoveButton(row: row, store: store)
    }

    private var tryButton: some View {
        Button("Try") { Task { await store.runTry(row.id) } }
    }
}

/// Remove whole, its dialog included; the reason it did not land is in
/// `store.errors`, shown by the view around it.
struct ModuleRemoveButton: View {
    let row: ModuleRow
    let store: ModuleStateStore
    @State private var question: ModuleRemovalQuestion?

    var body: some View {
        Button("Remove") {
            Task { question = await Self.askOrRemove(row, store: store) }
        }
        .buttonStyle(.kitQuiet)
        .disabled(store.busy.contains(row.id))
        .moduleRemovalDialog($question) { question, withDependents in
            Task { _ = await store.remove(row.id, withDependents: withDependents, asked: question.asked) }
        }
    }

    /// Remove pressed: the question to ask, or nil when there was none and
    /// the module was removed at once (or its reason is in `store.errors`).
    static func askOrRemove(_ row: ModuleRow, store: ModuleStateStore) async -> ModuleRemovalQuestion? {
        switch await store.removalDependents(row.id) {
        case .none:
            _ = await store.remove(row.id, withDependents: false)
            return nil
        case let .ask(dependents, losesJiraComments):
            return ModuleRemovalQuestion(row: row, dependents: dependents, losesJiraComments: losesJiraComments)
        case .failed:
            return nil
        }
    }
}

/// Over what a tab still holds while its module is not set up or was removed
/// (module surfaces spec C128, C131). Nothing for any other tab or state. An
/// empty tab has the whole explanation instead (`TabEmptyState`).
struct TabModuleRow: View {
    let tab: SidebarDestination
    let modules: ModuleStateStore?

    var body: some View {
        if let modules, let row = ModuleTable.row(tab: tab.rawValue) {
            if modules.isRemoved(row.id) {
                ModuleRemovedView(row: row, store: modules, place: .tab)
            } else if [.notSetUp, .closedByOrganization].contains(modules.presence(row.id)) {
                ModuleNotSetUpView(row: row, store: modules, size: .compact)
                    .padding(Spacing.medium)
                    .card()
                    .padding(Spacing.medium)
            }
        }
    }
}

/// A removed module with Bring Back and the reason the last press did not
/// land: a card in the module's own tab, its name and sentence in Settings.
struct ModuleRemovedView: View {
    enum Place { case tab, settings }

    let row: ModuleRow
    let store: ModuleStateStore
    let place: Place

    var body: some View {
        switch place {
        case .tab: line.padding(Spacing.medium).card().padding(Spacing.medium)
        case .settings: line
        }
    }

    private var line: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                switch place {
                case .tab:
                    Text("You removed \(row.name).").font(.callout)
                case .settings:
                    Text(row.name)
                    Text(row.sentence).font(.caption).foregroundStyle(.secondary)
                }
                if let error = store.errors[row.id] {
                    Text(error).font(.caption).foregroundStyle(Tone.error)
                }
            }
            Spacer(minLength: Spacing.regular)
            Button("Bring Back") { Task { await store.bringBack(row.id) } }
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
    }
}
