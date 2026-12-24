import SwiftUI
import WatchtowerCore

struct ProfileSettings: View {
    @Environment(AppState.self) private var appState

    @State private var profile: UserProfile?
    @State private var allUsers: [User] = []
    @State private var allChannels: [Channel] = []
    @State private var isLoading = false
    @State private var isSaving = false
    @State private var errorMessage: String?
    @State private var showSaved = false

    // Editable fields
    @State private var role = ""
    @State private var team = ""
    @State private var manager = ""
    @State private var reports: [String] = []
    @State private var peers: [String] = []
    @State private var starredChannels: [String] = []
    @State private var starredPeople: [String] = []

    var body: some View {
        ScrollViewReader { proxy in
        Form {
            if isLoading {
                HStack {
                    Spacer()
                    ProgressView()
                    Spacer()
                }
            } else if let error = errorMessage {
                Section {
                    Text(error)
                        .foregroundStyle(.red)
                }
            } else {
                aboutSection
                teamSection
                starredSection
                // Skills sit with the rest of "how the AI works for me". They
                // write their own files on the spot — the Save bar below
                // covers the profile fields only, which the card's footer
                // states explicitly.
                SkillsSettingsSection()
                Section("Instructions") { InstructionsSettingsSection() }
                    .id(SettingsAnchor.instructions)
                AssistantToolsSettingsSection()
                ChatToolRulesSection()
                if let pool = appState.databaseManager?.dbPool { ChatBrowserSettingsSection(pool: pool) }
                if let copy = appState.assistantConnectors.copy {
                    AssistantConnectorsSection(
                        model: appState.assistantConnectors, copy: copy,
                        lockedOff: !appState.managedPolicy.policy.assistantConnectorsAllowed
                    )
                }

                onboardingSection
            }
        }
        .formStyle(.grouped)
        .onChange(of: appState.settingsAnchor, initial: true) {
            // Only this tab's anchor: another tab's waits for that tab.
            guard let anchor = appState.settingsAnchor, anchor == .instructions else { return }
            Task {
                // The sections appear after the profile loads.
                try? await Task.sleep(for: .milliseconds(250))
                withAnimation { proxy.scrollTo(anchor, anchor: .top) }
                appState.settingsAnchor = nil
            }
        }
        }
        .padding(.horizontal)
        .padding(.top, 4)
        .safeAreaInset(edge: .bottom) {
            VStack(spacing: 0) {
                Divider()
                HStack {
                    Spacer()
                    if showSaved {
                        Text("Saved")
                            .foregroundStyle(.green)
                            .transition(.opacity)
                    }
                    Button("Save") {
                        save()
                    }
                    .keyboardShortcut("s", modifiers: .command)
                    .buttonStyle(.borderedProminent)
                    .disabled(isSaving)
                }
                .padding(.horizontal)
                .padding(.vertical, 10)
            }
            .background(Color(nsColor: .windowBackgroundColor))
        }
        .onAppear { load() }
    }

    // MARK: - Sections

    @ViewBuilder
    private var aboutSection: some View {
        Section("About You") {
            TextField("Role", text: $role, prompt: Text("e.g. Engineering Manager, IC, Tech Lead"))
            TextField("Team", text: $team, prompt: Text("e.g. Platform, Backend, Mobile"))
        }
    }

    @ViewBuilder
    private var teamSection: some View {
        Section("Team") {
            // Manager (single user picker)
            HStack {
                Text("Manager")
                    .font(.headline)
                Spacer()
                Picker("", selection: $manager) {
                    Text("None").tag("")
                    ForEach(allUsers.filter { !$0.isBot }) { user in
                        Text(user.bestName).tag(user.id)
                    }
                }
                .frame(maxWidth: 200)
            }

            SlackUserPicker(title: "My Reports", allUsers: allUsers, selectedIDs: $reports)
            SlackUserPicker(title: "Key Peers", allUsers: allUsers, selectedIDs: $peers)
        }
    }

    @ViewBuilder
    private var starredSection: some View {
        Section("Starred (Extra Attention)") {
            ChannelPicker(title: "Starred Channels", allChannels: allChannels, selectedIDs: $starredChannels)
            SlackUserPicker(title: "Starred People", allUsers: allUsers, selectedIDs: $starredPeople)
        }
    }

    @ViewBuilder
    private var onboardingSection: some View {
        Section {
            Button(appState.isPreparingRerun ? "Reading your setup…" : "Run Setup Again") {
                Task { await appState.rerunOnboarding() }
            }
            .foregroundStyle(.secondary)
            .disabled(appState.needsOnboarding || appState.isPreparingRerun)
            if let rerunError = appState.rerunError {
                Text(rerunError).font(.caption).foregroundStyle(.red)
            }
        } footer: {
            Text("Go through setup again: your goals, sources and team. Your data and current settings stay.")
        }
    }

    // MARK: - Data Loading

    private func load() {
        guard let db = appState.databaseManager else { return }
        isLoading = true
        Task {
            do {
                let result: (UserProfile?, [User], [Channel]) = try await db.dbPool.read { dbConn in
                    let prof = try ProfileQueries.fetchCurrentProfile(dbConn)
                    let users = try UserQueries.fetchAll(dbConn)
                    let channels = try ChannelQueries.fetchAll(dbConn)
                    return (prof, users, channels)
                }
                allUsers = result.1
                allChannels = result.2
                if let prof = result.0 {
                    profile = prof
                    role = prof.role
                    team = prof.team
                    manager = prof.manager
                    reports = prof.decodedReports
                    peers = prof.decodedPeers
                    starredChannels = prof.decodedStarredChannels
                    starredPeople = prof.decodedStarredPeople
                }
                isLoading = false
            } catch {
                errorMessage = error.localizedDescription
                isLoading = false
            }
        }
    }

    // MARK: - Save

    private func save() {
        guard let db = appState.databaseManager else { return }

        isSaving = true
        let encoder = JSONEncoder()
        func encode(_ arr: [String]) -> String {
            (try? String(data: encoder.encode(arr), encoding: .utf8)) ?? "[]"
        }

        let updated = UserProfile(
            id: profile?.id ?? 0,
            slackUserID: "", // keyed to the resolved owner by upsertOwnerProfile
            role: role,
            team: team,
            responsibilities: profile?.responsibilities ?? "[]",
            reports: encode(reports),
            peers: encode(peers),
            manager: manager,
            starredChannels: encode(starredChannels),
            starredPeople: encode(starredPeople),
            painPoints: profile?.painPoints ?? "[]",
            trackFocus: profile?.trackFocus ?? "[]",
            onboardingDone: profile?.onboardingDone ?? false,
            customPromptContext: profile?.customPromptContext ?? ""
        )

        Task {
            do {
                try await db.dbPool.write { dbConn in
                    try ProfileQueries.upsertOwnerProfile(
                        dbConn, owner: OwnerQueries.resolve(dbConn), profile: updated
                    )
                }
                isSaving = false
                withAnimation { showSaved = true }
                try? await Task.sleep(for: .seconds(2))
                withAnimation { showSaved = false }
            } catch OwnerError.noOwner {
                errorMessage = OwnerError.noOwner.localizedDescription
                isSaving = false
            } catch {
                errorMessage = "Save failed: \(error.localizedDescription)"
                isSaving = false
            }
        }
    }

}
