import SwiftUI
import WatchtowerCore

/// Sheet for connecting a new email source, presented from the Settings →
/// Email Accounts section. Three provider cards:
///  - Gmail: the multi-account `AddGoogleAccountView` sheet on a flavored build;
///    else Connections → Google (`AppState.connectGmail`, D11) — no Gmail logic here.
///  - Outlook: OAuth via `EmailAccountsViewModel.connectOutlook`, same loopback-
///    browser flow shape as Gmail but multi-account.
///  - IMAP: a host/port/credentials form; the password is written to the
///    `imap add` subprocess's stdin, never passed as a flag.
struct AddEmailAccountView: View {
    @Environment(AppState.self) private var appState
    @Environment(\.dismiss) private var dismiss

    private var vm: EmailAccountsViewModel? { appState.emailAccountsViewModel }

    @State private var showAddGoogleAccountSheet = false

    // MARK: - IMAP form state

    @State private var host = ""
    @State private var portText = "993"
    @State private var security: IMAPSecurity = .ssl
    @State private var username = ""
    @State private var password = ""
    @State private var folder = "INBOX"
    /// Port, security and folder sit under "Advanced" (#574): their defaults
    /// fit almost every mailbox, so the form asks only for what it cannot know.
    @State private var showIMAPAdvanced = false
    @State private var isConnectingIMAP = false
    @State private var imapError: String?

    // MARK: - Setup assistant state

    @State private var showAssistant = false
    @State private var setupChatVM: EmailSetupChatViewModel?
    @State private var showAssistantFilledNote = false
    @State private var assistantFilledNoteToken = 0

    enum IMAPSecurity: String, CaseIterable, Identifiable {
        case ssl, starttls, none

        var id: String { rawValue }

        var displayLabel: String {
            switch self {
            case .ssl: return "SSL"
            case .starttls: return "STARTTLS"
            case .none: return "None"
            }
        }
    }

    private var port: Int? { Int(portText) }

    /// Security "none" to a remote host: the CLI refuses it, so the sheet does.
    private var noneRefused: Bool { CleartextRefusal.refusesNoTLS(host: host) }

    /// An Advanced value that blocks Connect (a port that is not a number,
    /// "None" to a remote host) keeps the section open, so the reason shows.
    private var imapAdvancedNeedsAttention: Bool {
        port == nil || (security == .none && noneRefused)
    }

    /// Port, security and folder, folded under "Advanced" (#574).
    private var imapAdvanced: some View {
        DisclosureGroup(
            "Advanced: port, security, folder",
            isExpanded: Binding(
                get: { showIMAPAdvanced || imapAdvancedNeedsAttention },
                set: { showIMAPAdvanced = $0 }
            )
        ) {
            VStack(alignment: .leading, spacing: 8) {
                imapPortAndSecurity
                TextField("Folder", text: $folder, prompt: Text("INBOX"))
                    .textFieldStyle(.roundedBorder)
            }
            .padding(.top, 4)
        }
    }

    /// Port, security, and the inline refusal of "None" to a remote host.
    @ViewBuilder
    private var imapPortAndSecurity: some View {
        HStack {
            TextField("Port", text: $portText, prompt: Text("993"))
                .textFieldStyle(.roundedBorder)
                .frame(width: 80)

            Picker("", selection: $security) {
                ForEach(IMAPSecurity.allCases) { option in
                    Text(option.displayLabel).tag(option)
                        .disabled(option == .none && noneRefused)
                }
            }
            .labelsHidden()
            .pickerStyle(.segmented)
        }

        if security == .none && noneRefused {
            Text(CleartextRefusal.imapCaption)
                .font(.caption)
                .foregroundStyle(.red)
        }
    }

    private var canConnectIMAP: Bool {
        !(security == .none && noneRefused)
            && !host.trimmingCharacters(in: .whitespaces).isEmpty
            && !username.trimmingCharacters(in: .whitespaces).isEmpty
            && !password.isEmpty
            && port != nil
    }

    var body: some View {
        HStack(alignment: .top, spacing: 0) {
            VStack(alignment: .leading, spacing: 16) {
                HStack {
                    Text("Add Email Account")
                        .font(.title2)
                        .fontWeight(.bold)
                    Spacer()
                    Button("Close") { dismiss() }
                        .buttonStyle(.plain)
                }

                ScrollView {
                    VStack(alignment: .leading, spacing: 20) {
                        gmailCard
                        outlookCard
                        imapCard
                    }
                    .padding(.bottom, 8)
                }
            }
            .frame(width: 440)

            if showAssistant, let chatVM = setupChatVM {
                Divider()
                    .padding(.leading, 16)
                SetupAssistantPanel(chatVM: chatVM, placeholder: "e.g. \"my mail is on Yahoo\"", dictationTargetID: "chat.setup.email") {
                    withAnimation(.easeInOut(duration: 0.2)) { showAssistant = false }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .padding(20)
        .frame(width: showAssistant ? 860 : 480, height: 640)
    }

    // MARK: - Gmail card

    private var gmailCard: some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Image(systemName: "envelope.fill")
                    Text("Gmail")
                        .font(.headline)
                    Spacer()
                }
                Text(CompanyConnectionsPresentation.gmailCardLine(offersGmail: appState.sharedGoogleOffersGmail,
                                                                  locks: appState.companyLocks))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)

                Button(CompanyConnectionsPresentation.connectGmail) {
                    connectGmail()
                }
                .buttonStyle(.borderedProminent)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(4)
        }
        .sheet(isPresented: $showAddGoogleAccountSheet) {
            AddGoogleAccountView()
                .environment(appState)
        }
    }

    /// A flavored build's client asks for Gmail itself: the Add Google
    /// Account sheet. The public build's shared app cannot (D11): this sheet
    /// closes and the Google detail opens, on the own Google project page or
    /// at the company's Google row (`AppState.connectGmail`).
    private func connectGmail() {
        if appState.sharedGoogleOffersGmail {
            showAddGoogleAccountSheet = true
        } else {
            dismiss()
            Task { await appState.connectGmail() }
        }
    }

    // MARK: - Outlook card

    private var outlookCard: some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Image(systemName: "envelope.badge.fill")
                    Text("Outlook")
                        .font(.headline)
                    Spacer()
                }
                Text("Microsoft OAuth — supports multiple Outlook accounts.")
                    .font(.caption)
                    .foregroundStyle(.secondary)

                if vm?.isRunning == true {
                    HStack {
                        ProgressView().controlSize(.small)
                        Text("Connecting...")
                        Spacer()
                        Button("Cancel") { vm?.cancelConnect() }
                    }
                } else {
                    Button("Connect Outlook") {
                        vm?.connectOutlook()
                    }
                    .buttonStyle(.borderedProminent)
                }

                if let err = vm?.error {
                    Text(err)
                        .font(.caption)
                        .foregroundStyle(.red)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(4)
        }
    }

    // MARK: - IMAP card

    private var imapCard: some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Image(systemName: "server.rack")
                    Text("IMAP")
                        .font(.headline)
                    Spacer()
                    Button {
                        toggleAssistant()
                    } label: {
                        Label("Help me set this up", systemImage: "sparkles")
                            .font(.caption)
                    }
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .help("Chat with an assistant that fills in these settings for you")
                }
                Text("Any IMAP mailbox — its server, your username and password.")
                    .font(.caption)
                    .foregroundStyle(.secondary)

                TextField("Host", text: $host, prompt: Text("imap.example.com"))
                    .textFieldStyle(.roundedBorder)

                TextField("Username", text: $username, prompt: Text("you@example.com"))
                    .textFieldStyle(.roundedBorder)

                SecureField("Password", text: $password)
                    .textFieldStyle(.roundedBorder)

                imapAdvanced

                HStack {
                    if isConnectingIMAP {
                        ProgressView().controlSize(.small)
                        Text("Connecting...")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button("Test and Connect") {
                        connectIMAP()
                    }
                    .buttonStyle(.borderedProminent)
                    .disabled(!canConnectIMAP || isConnectingIMAP)
                }

                if showAssistantFilledNote {
                    Label("Assistant filled in the settings", systemImage: "sparkles")
                        .font(.caption)
                        .foregroundStyle(Color.accentColor)
                        .transition(.opacity)
                }

                if let err = imapError {
                    Text(err)
                        .font(.caption)
                        .foregroundStyle(.red)
                        .textSelection(.enabled)
                    if !showAssistant {
                        Button {
                            askAssistantAboutError(err)
                        } label: {
                            Label("Ask the assistant about this error", systemImage: "sparkles")
                                .font(.caption)
                        }
                        .buttonStyle(.link)
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(4)
        }
    }

    // MARK: - Setup assistant wiring

    /// What the assistant is allowed to see. PRIVACY: `ImapFormSnapshot` has
    /// no password slot — only `hasPassword` — so the SecureField's value can
    /// never reach a prompt from here.
    private func formSnapshot() -> ImapFormSnapshot {
        ImapFormSnapshot(
            host: host,
            portText: portText,
            security: security.rawValue,
            username: username,
            folder: folder,
            hasPassword: !password.isEmpty,
            lastConnectionError: imapError
        )
    }

    private func toggleAssistant() {
        if showAssistant {
            withAnimation(.easeInOut(duration: 0.2)) { showAssistant = false }
        } else {
            openAssistant()
        }
    }

    private func openAssistant() {
        if setupChatVM == nil {
            let vm = EmailSetupChatViewModel(gate: appState.embeddedChatCenter.gate)
            vm.onApplySettings = { patch in applyAssistantSettings(patch) }
            // Snapshot only — never the credential fields' values.
            vm.snapshotProvider = { formSnapshot() }
            setupChatVM = vm
        }
        setupChatVM?.seedGreetingIfNeeded()
        withAnimation(.easeInOut(duration: 0.2)) { showAssistant = true }
    }

    /// Writes an assistant patch into the form fields. The patch type has no
    /// password field, so the SecureField stays 100% manual.
    private func applyAssistantSettings(_ patch: ImapSettingsPatch) {
        if let value = patch.host { host = value }
        if let value = patch.port { portText = String(value) }
        if let value = patch.security, let parsed = IMAPSecurity(rawValue: value) { security = parsed }
        if let value = patch.username { username = value }
        if let value = patch.folder { folder = value }
        // A filled value off the defaults shows where it went.
        if portText != "993" || security != .ssl || folder != "INBOX" { showIMAPAdvanced = true }

        assistantFilledNoteToken += 1
        let token = assistantFilledNoteToken
        withAnimation { showAssistantFilledNote = true }
        Task {
            try? await Task.sleep(for: .seconds(4))
            if token == assistantFilledNoteToken {
                withAnimation { showAssistantFilledNote = false }
            }
        }
    }

    private func askAssistantAboutError(_ error: String) {
        openAssistant()
        setupChatVM?.sendConnectionError(error, pressed: true)
    }

    private func connectIMAP() {
        guard let port, let vm else { return }
        isConnectingIMAP = true
        imapError = nil
        let hostValue = host.trimmingCharacters(in: .whitespaces)
        let usernameValue = username.trimmingCharacters(in: .whitespaces)
        let folderValue = folder.trimmingCharacters(in: .whitespaces)
        let passwordValue = password
        Task {
            let success = await vm.addImapAccount(
                host: hostValue,
                port: port,
                username: usernameValue,
                password: passwordValue,
                folder: folderValue.isEmpty ? "INBOX" : folderValue,
                security: security.rawValue
            )
            isConnectingIMAP = false
            if success {
                dismiss()
            } else {
                imapError = vm.error
                // A wrong port, security or folder is a common cause: show them.
                showIMAPAdvanced = true
                // With the assistant open, hand it the failure right away so
                // it can explain the error in plain words (snapshot only —
                // never the password value).
                if showAssistant, let err = imapError, let chatVM = setupChatVM {
                    chatVM.sendConnectionError(err, pressed: false)
                }
            }
        }
    }
}
