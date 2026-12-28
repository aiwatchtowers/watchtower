import SwiftUI
import WatchtowerCore
import ChatUI

/// Where the card's recipe is, and the press on it.
struct RecipeGitCardState {
    var status: RecipeGitStatus?
    var isActing = false
    var error: String?
    /// Every button but **Edit** and **Review…**.
    var onPress: (RecipeGitStatus.Button) -> Void = { _ in }
}

/// The automation card (spec A5): the name with its scope and On/Off chips,
/// **Run Now**, **Edit** and **⋯** (Turn Off / Turn On, Dry Run, Delete…),
/// where its recipe is, the banners that wait for the owner (`RecipeGitBanner`),
/// the dry-run result, the description, **It may**, **Limits per run**, the
/// latest reports and **History**. The recipe itself is reached from **Edit**.
struct AutomationCardView: View {
    @Bindable var vm: AutomationsViewModel
    let item: AutomationListItem
    let actions: AutomationsTabActions
    let workbenchName: String?
    let now: Date
    var git = RecipeGitCardState()
    /// **Edit** and the banner's **Review…**: the editor on this automation.
    let onEdit: () -> Void

    /// The recipe as Delete… was pressed: it may change behind the dialog.
    @State private var pendingDelete: Automation?

    private var automation: Automation { item.automation }
    private var detail: AutomationDetail? { vm.details[automation.id] }
    private var buttons: AutomationCardPresentation.Buttons { AutomationCardPresentation.buttons(for: automation) }
    private var isBusy: Bool { vm.busy[automation.id] != nil }

    /// `show --json` is re-read when the recipe changes.
    private struct DetailKey: Hashable {
        let id: Int64
        let contentHash: String
        let approvalHash: String
        let confirmedHash: String
    }

    /// A run that becomes the newest opens once (`expandNewestRun`).
    private struct NewestRunKey: Hashable {
        let id: Int64
        let newestRunID: Int64?
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                header
                banners
                dryRunResult
                if let error = vm.detailErrors[automation.id] {
                    Label(error, systemImage: "exclamationmark.triangle")
                        .font(.callout)
                        .foregroundStyle(.orange)
                        .textSelection(.enabled)
                }
                if !automation.parseError.isEmpty {
                    Text(automation.parseError)
                        .font(.callout.monospaced())
                        .foregroundStyle(.red)
                        .textSelection(.enabled)
                }
                if let description = detail?.description, !description.isEmpty {
                    MarkdownView(text: description)
                        .frame(maxWidth: 680, alignment: .leading)
                }
                HStack(alignment: .top, spacing: 14) {
                    permissionsBox
                    limitsBox
                }
                if automation.removedAt == nil {
                    AutomationKeysRow(automationID: automation.id)
                }
                reports
                AutomationRunHistoryView(
                    runs: vm.runs[automation.id] ?? [],
                    steps: vm.steps,
                    expanded: vm.expandedRuns,
                    canRun: buttons.runNow.enabled,
                    isBusy: isBusy,
                    now: now,
                    onToggle: { vm.toggleRun($0) },
                    onRerun: { runID in Task { await vm.rerun(automation.id, runID: runID) } },
                    onCancel: { runID in Task { await vm.cancel(runID: runID) } },
                    links: AutomationStepRow.Links(
                        openInbox: actions.onOpenInbox,
                        openSession: automation.projectID.flatMap { projectID in
                            actions.onOpenSession.map { open in { open(projectID, $0) } }
                        },
                        openAsk: automation.projectID.flatMap { projectID in
                            actions.onOpenAsk.map { open in { open(projectID, $0) } }
                        }
                    )
                )
            }
            .padding(.horizontal, 28)
            .padding(.vertical, 24)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .task(id: DetailKey(id: automation.id, contentHash: automation.contentHash,
                            approvalHash: automation.approvalHash, confirmedHash: automation.confirmedHash)) {
            await vm.loadDetail(automation.id)
        }
        .task(id: NewestRunKey(id: automation.id, newestRunID: vm.runs[automation.id]?.first?.id)) {
            vm.expandNewestRun(automation.id)
        }
        .confirmationDialog(
            "Delete “\((pendingDelete ?? automation).name)”?",
            isPresented: Binding(get: { pendingDelete != nil }, set: { if !$0 { pendingDelete = nil } }),
            presenting: pendingDelete
        ) { shown in
            Button("Delete", role: .destructive) {
                Task { await vm.delete(shown.id, contentHash: shown.contentHash) }
            }
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text("This removes the recipe file with its runs, state and outputs.")
        }
    }

    // MARK: - Header

    private var header: some View {
        HStack(alignment: .top, spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                    Text(automation.name.isEmpty ? automation.slug : automation.name)
                        .font(.title3.weight(.semibold))
                        .textSelection(.enabled)
                    Chip(text: scopeTitle, color: Color.accentColor)
                    Chip(text: automation.enabled ? "On" : "Off",
                         color: automation.enabled ? Tone.success : Color.secondary)
                }
                Text(AutomationTriggerText.sentence(kind: automation.triggerKind, specJSON: automation.triggerSpecJSON))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                if let line = RecipeGitPresentation.cardLine(git.status) {
                    Text(line)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: Spacing.medium)
            buttonRow
        }
    }

    private var scopeTitle: String {
        automation.scope == .personal ? AutomationListSections.personalTitle : (workbenchName ?? "Workbench")
    }

    private var buttonRow: some View {
        HStack(spacing: Spacing.regular) {
            if isBusy {
                ProgressView().controlSize(.small)
            }
            Button("Run Now") {
                let id = automation.id
                Task { await vm.runNow(id) }
            }
            .buttonStyle(.kitPrimary)
            .disabled(!buttons.runNow.enabled || isBusy)
            .help(buttons.runNow.help ?? "")

            Button("Edit") { onEdit() }
                .buttonStyle(.kitSecondary)

            Menu {
                Button(AutomationCardPresentation.toggleMenuTitle(enabled: automation.enabled)) {
                    let id = automation.id
                    let enable = !automation.enabled
                    Task { await vm.setEnabled(id, enable) }
                }
                Button("Dry Run") {
                    let id = automation.id
                    Task { await vm.dryRun(id) }
                }
                .disabled(!buttons.dryRun.enabled)
                Divider()
                Button("Delete…", role: .destructive) { pendingDelete = automation }
            } label: {
                Image(systemName: "ellipsis")
            }
            .menuStyle(.button)
            .buttonStyle(.kitIcon(isOn: false))
            .menuIndicator(.hidden)
            .fixedSize()
            .disabled(isBusy)
            .help("More actions")
            .accessibilityLabel("More actions")
        }
        .controlSize(.small)
    }

    // MARK: - Confirmation

    /// "Needs your confirmation", whose **Review…** opens the editor on the
    /// unchanged bytes and their hashed fields (AUTO-06), then what became of
    /// the recipe's push, with the last press's failure under it.
    @ViewBuilder private var banners: some View {
        let banners = RecipeGitPresentation.banners(automation, git.status)
        ForEach(banners, id: \.title) { banner in
            RecipeGitBanner(banner: banner, isActing: git.isActing && !banner.isConfirmation,
                            error: banner == banners.last ? git.error : nil, onPress: press)
        }
    }

    private func press(_ button: RecipeGitStatus.Button) {
        switch button {
        case .edit, .review: onEdit()
        case .compare, .restore, .projectSetup, .tryAgain: git.onPress(button)
        }
    }

    // MARK: - Dry run

    @ViewBuilder private var dryRunResult: some View {
        switch vm.dryRuns[automation.id] {
        case .running:
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text("Dry run…").foregroundStyle(.secondary)
            }
        case let .done(_, lines, tokens, status):
            VStack(alignment: .leading, spacing: 6) {
                Text("Dry run · nothing was written")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .textCase(.uppercase)
                if lines.isEmpty {
                    Text("No steps.").foregroundStyle(.secondary)
                }
                ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                    Text(line).textSelection(.enabled)
                }
                Text("\(AutomationCardPresentation.tokensText(tokens, estimated: false)) · \(status)")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .font(.callout)
            .padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.secondary.opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
        case let .failed(message):
            Label(message, systemImage: "xmark.octagon")
                .font(.callout)
                .foregroundStyle(.red)
                .textSelection(.enabled)
        case nil:
            EmptyView()
        }
    }

    // MARK: - Sections

    private var permissionsBox: some View {
        let lines = AutomationCardPresentation.permissionLines(
            permissions: automation.permissions, outputs: automation.outputs, widening: detail?.widening ?? []
        )
        return sectionBox("It may") {
            if lines.isEmpty {
                Text("Nothing beyond its own state").foregroundStyle(.secondary)
            }
            ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    Text(line.text)
                    if line.isNew {
                        Text("new since your confirmation")
                            .font(.caption.weight(.semibold))
                            .foregroundStyle(.orange)
                    }
                }
            }
        }
    }

    private var limitsBox: some View {
        sectionBox("Limits per run") {
            ForEach(AutomationCardPresentation.limitsLines(automation), id: \.self) { Text($0) }
        }
    }

    @ViewBuilder private var reports: some View {
        if let reports = vm.reports[automation.id], !reports.isEmpty {
            sectionBox("Latest reports") {
                ForEach(reports) { report in
                    DisclosureGroup {
                        MarkdownView(text: report.body)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    } label: {
                        HStack {
                            Text(report.title)
                            Spacer()
                            if let created = report.createdAt {
                                Text("\(AutomationCardPresentation.relative(now.timeIntervalSince(created))) ago")
                                    .foregroundStyle(.secondary)
                            }
                        }
                    }
                }
            }
        }
    }

    private func sectionBox(_ title: String, @ViewBuilder content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(title)
                .font(.caption.weight(.semibold))
                .foregroundStyle(.secondary)
                .textCase(.uppercase)
            content()
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 14)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 12))
        .overlay(RoundedRectangle(cornerRadius: 12).stroke(Color(nsColor: .separatorColor)))
    }
}
