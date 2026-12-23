import SwiftUI
import WatchtowerCore

/// Settings → Features top section: the on/off manager for every registry
/// pillar (`internal/features/registry.go`), rendered from
/// `FeatureManagerService`. A toggle here only stages a change into
/// `service.pending` / `service.applyWithDependents` — the actual CLI calls
/// and the one daemon restart happen later, when the surrounding
/// `ConfigSaveBar`'s Save button runs `FeatureManagerService.apply(restart:)`
/// via its `extraSave` hook (`FeaturesSettings`).
struct FeatureManagerSection: View {
    let service: FeatureManagerService
    @State private var cascadeCandidate: CascadeCandidate?

    /// Features whose switch moved to a built-in automation's card
    /// (Automations → Built in, spec §5.4): Morning brief (C2), Track my
    /// threads, Idea finder and Reactions (C3). Not listed here.
    static let movedToBuiltins: Set<String> = ["briefing", "day-plan", "tracks", "ideas", "reaction-commands"]

    /// The rows listed under `parent` ("" = top level): every feature but the moved ones.
    static func listed(_ features: [FeatureInfo], parent: String = "") -> [FeatureInfo] {
        features.filter { $0.parent == parent && !movedToBuiltins.contains($0.id) }
    }

    private var topLevelFeatures: [FeatureInfo] {
        Self.listed(service.features)
    }

    var body: some View {
        Section("Features") {
            if service.features.isEmpty && service.loadError == nil {
                ProgressView("Loading features…")
            } else {
                ForEach(topLevelFeatures) { feature in
                    featureBlock(feature)
                }
            }
            if let error = service.loadError {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(.red)
            }
        }
        .disabled(service.isApplying)
        .onAppear {
            Task { await service.load() }
        }
        .confirmationDialog(
            "Disable \(cascadeCandidate?.feature.title ?? "")?",
            isPresented: Binding(
                get: { cascadeCandidate != nil },
                set: { if !$0 { cascadeCandidate = nil } }
            ),
            titleVisibility: .visible,
            presenting: cascadeCandidate
        ) { candidate in
            Button("Disable only \(candidate.feature.title)") {
                service.applyWithDependents.remove(candidate.feature.id)
                service.setPending(candidate.feature.id, enabled: false)
                cascadeCandidate = nil
            }
            Button(cascadeAndDependentsLabel(candidate)) {
                service.applyWithDependents.insert(candidate.feature.id)
                service.setPending(candidate.feature.id, enabled: false)
                cascadeCandidate = nil
            }
            Button("Cancel", role: .cancel) {
                cascadeCandidate = nil
            }
        } message: { candidate in
            Text(Self.cascadeMessage(featureID: candidate.feature.id, dependents: candidate.dependents))
        }
    }

    /// The cascade dialog's text. Disabling Slack Digests alone still stops
    /// the dependents the daemon runs only alongside it
    /// (`ReadinessFeature.runsOnlyWithDigests`, #575), so it says so.
    static func cascadeMessage(featureID: String, dependents: [FeatureDependents.Dependent]) -> String {
        let text = "This also affects: " + dependents.map(\.title).joined(separator: ", ")
        guard featureID == ReadinessFeature.digests.featureID else { return text }
        let digestBound = Set(ReadinessFeature.allCases.filter(\.runsOnlyWithDigests).compactMap(\.featureID))
        let stopping = dependents.filter { digestBound.contains($0.id) }.map(\.title)
        guard let last = stopping.last else { return text }
        let names = stopping.count > 1 ? stopping.dropLast().joined(separator: ", ") + " and " + last : last
        return text + "\n\(names) stop running too while Slack Digests is off."
    }

    private func cascadeAndDependentsLabel(_ candidate: CascadeCandidate) -> String {
        let count = candidate.dependents.count
        return "Disable \(candidate.feature.title) and \(count) dependent\(count == 1 ? "" : "s")"
    }

    // MARK: - Rows

    @ViewBuilder
    private func featureBlock(_ feature: FeatureInfo) -> some View {
        featureRow(feature, indent: 0)
        ForEach(children(of: feature.id)) { child in
            featureRow(child, indent: 20)
        }
        if !feature.subToggles.isEmpty {
            DisclosureGroup("Advanced") {
                ForEach(feature.subToggles, id: \.key) { sub in
                    subToggleRow(sub)
                }
            }
            .padding(.leading, 20)
        }
    }

    private func children(of parentID: String) -> [FeatureInfo] {
        Self.listed(service.features, parent: parentID)
    }

    private func featureRow(_ feature: FeatureInfo, indent: CGFloat) -> some View {
        HStack(alignment: .top, spacing: 12) {
            VStack(alignment: .leading, spacing: 3) {
                Text(feature.title)
                Text(feature.description)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            Spacer()
            costBadge(feature.cost)
            if feature.core {
                Text("Core")
                    .font(.caption2)
                    .fontWeight(.medium)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, 8)
                    .padding(.vertical, 3)
                    .background(.quaternary, in: Capsule())
            } else {
                Toggle("", isOn: featureBinding(feature))
                    .labelsHidden()
                    .toggleStyle(.switch)
            }
        }
        .padding(.leading, indent)
    }

    private func subToggleRow(_ sub: FeatureSubToggle) -> some View {
        HStack(alignment: .top, spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text(sub.title)
                    .font(.subheadline)
                Text(sub.description)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }
            Spacer()
            Toggle("", isOn: subToggleBinding(sub))
                .labelsHidden()
                .toggleStyle(.switch)
        }
    }

    private func costBadge(_ cost: String) -> some View {
        Text(cost.capitalized)
            .font(.caption2)
            .foregroundStyle(costColor(cost))
            .padding(.horizontal, 6)
            .padding(.vertical, 2)
            .background(costColor(cost).opacity(0.12), in: Capsule())
    }

    private func costColor(_ cost: String) -> Color {
        switch cost {
        case "heavy": return .red
        case "medium": return .orange
        case "light": return .blue
        default: return .secondary
        }
    }

    // MARK: - Bindings

    /// The toggle's displayed state never optimistically flips on the OFF
    /// direction: `handleToggle` only stages a disable (directly, or via the
    /// cascade dialog) after `dependents(of:)` resolves, so a row with
    /// dependents stays visually ON until the owner actually confirms.
    private func featureBinding(_ feature: FeatureInfo) -> Binding<Bool> {
        Binding(
            get: { !service.disabledFeatureIDs.contains(feature.id) },
            set: { enabled in handleToggle(feature, enabled: enabled) }
        )
    }

    /// `applyWithDependents` is a standing "the owner already confirmed the
    /// cascade for this id" flag, so every path that does NOT go through
    /// that confirmation this time — re-enabling, or a direct disable with
    /// no dependents to confirm — must clear it. Otherwise a stale entry
    /// from an earlier "Disable X and dependents" choice silently survives
    /// a toggle-back-on-then-off-again and `apply()` appends
    /// `--with-dependents` to a disable the owner never actually confirmed
    /// this time (FEAT-04 spirit: consent must not outlive the decision it
    /// was given for).
    private func handleToggle(_ feature: FeatureInfo, enabled: Bool) {
        guard !enabled else {
            service.applyWithDependents.remove(feature.id)
            service.setPending(feature.id, enabled: true)
            return
        }
        Task {
            guard let dependents = await service.dependents(of: feature.id) else {
                // The preview call failed, so we do not know whether this
                // feature has dependents. Stage nothing and leave the row
                // switched on — the existing `loadError` row explains why.
                // Staging the disable here would silently skip a cascade
                // decision the owner never got to make (FEAT-04).
                return
            }
            if dependents.isEmpty {
                service.applyWithDependents.remove(feature.id)
                service.setPending(feature.id, enabled: false)
            } else {
                cascadeCandidate = CascadeCandidate(feature: feature, dependents: dependents)
            }
        }
    }

    private func subToggleBinding(_ sub: FeatureSubToggle) -> Binding<Bool> {
        Binding(
            get: { service.pending[sub.key] ?? sub.enabled },
            set: { service.setPending(sub.key, enabled: $0) }
        )
    }
}

// MARK: - CascadeCandidate

/// A feature the owner just toggled off that has currently-enabled
/// dependents — the input for the cascade-confirmation dialog (FEAT-04).
private struct CascadeCandidate: Identifiable {
    let feature: FeatureInfo
    let dependents: [FeatureDependents.Dependent]
    var id: String { feature.id }
}
