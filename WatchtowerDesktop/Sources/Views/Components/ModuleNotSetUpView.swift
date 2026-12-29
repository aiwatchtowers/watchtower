import SwiftUI
import WatchtowerCore

/// A module that is not set up, the same everywhere: what it does, Try and
/// Remove (quiet start spec §2.1). `compact` is a row on Home and in the
/// Inbox, `full` the module's tab. It owns Remove whole, its dialog and its
/// reason included, so a screen only places it.
struct ModuleNotSetUpView: View {
    enum Size { case compact, full }

    let row: ModuleRow
    let store: ModuleStateStore
    let size: Size
    /// Shown above the name in the full size.
    var icon: String?
    /// The tab's own button, in place of Try where Try would only lead to
    /// this tab's explanation (Workbench).
    var ownAction: (label: String, run: () -> Void)?
    @State private var question: ModuleRemovalQuestion?

    static let closedLine = SidebarHiddenReason.policy.text

    var body: some View {
        Group {
            switch size {
            case .compact: compact
            case .full: full
            }
        }
        .moduleRemovalDialog($question) { withDependents in
            Task { await Self.remove(row, store: store, withDependents: withDependents) }
        }
    }

    private var compact: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(row.name).font(.callout.weight(.medium))
                Text(row.sentence).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                notes
            }
            Spacer(minLength: Spacing.regular)
            buttons
        }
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

    /// Why Try is absent or where it leads, and why the last press did not land.
    @ViewBuilder private var notes: some View {
        if store.presence(row.id) == .closedByOrganization {
            Label(Self.closedLine, systemImage: "lock.fill").font(.caption).foregroundStyle(.secondary)
        } else if store.tryModule(row.id) == .connectFullSlack {
            Text(FeatureReadiness.line(.needsFullSlack)).font(.caption).foregroundStyle(.secondary)
        }
        if let error = store.errors[row.id] {
            Text(error).font(.caption).foregroundStyle(.red)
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
        Button("Remove") {
            Task { question = await Self.askOrRemove(row, store: store) }
        }
        .buttonStyle(.kitQuiet)
        .disabled(isBusy)
    }

    @ViewBuilder private var tryButton: some View {
        if let ownAction, store.tryModule(row.id) == .explain {
            Button(ownAction.label, action: ownAction.run)
        } else {
            Button("Try") { Task { await store.runTry(row.id) } }
        }
    }

    /// Remove pressed: the question to ask, or nil when there was none and
    /// the module was removed at once (or its reason is in `store.errors`).
    static func askOrRemove(_ row: ModuleRow, store: ModuleStateStore) async -> ModuleRemovalQuestion? {
        switch await store.removalDependents(row.id) {
        case .none:
            await remove(row, store: store, withDependents: false)
            return nil
        case let .ask(dependents, losesJiraComments):
            return ModuleRemovalQuestion(row: row, dependents: dependents, losesJiraComments: losesJiraComments)
        case .failed:
            return nil
        }
    }

    static func remove(_ row: ModuleRow, store: ModuleStateStore, withDependents: Bool) async {
        _ = await store.remove(row.id, withDependents: withDependents)
    }
}
