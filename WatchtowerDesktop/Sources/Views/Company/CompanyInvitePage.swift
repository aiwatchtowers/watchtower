import AppKit
import SwiftUI
import WatchtowerCore

private typealias Model = CompanyInviteModel
private typealias Wizard = CompanySetupWizardModel

/// **Invite colleagues** (company connections fixes spec §1, #2184): a
/// page in the Connections detail area, opened from a company card. Go's
/// invitation in a read-only block with **Copy invitation** (the page's one
/// prominent action), the connect link and code with **Copy**, and the IT
/// profile with **Save…** — the values Publish showed, read again by
/// `company share`. The model lives on `AppState.companyInvite`.
struct CompanyInvitePage: View {
    let model: CompanyInviteModel
    /// **‹ Connections**.
    var back: () -> Void = {}
    @State private var profileProblem: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.large) {
            Button(action: back) { Label(Wizard.backToConnections, systemImage: "chevron.left") }
                .buttonStyle(.kitQuiet)
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(model.title).font(.title3.weight(.semibold))
                WizardCaption(model.caption)
            }
            switch model.state {
            case .loading:
                WizardBusy(text: Model.loadingLine)
            case .failed(let line):
                HStack(alignment: .top, spacing: Spacing.regular) {
                    WizardProblem(text: line)
                    // Without a company there is nothing to read again.
                    if !model.slug.isEmpty {
                        Button(Wizard.tryAgainTitle) { Task { await model.retry() } }.buttonStyle(.kitSecondary)
                    }
                }
            case .ready(let share):
                ready(share)
            }
        }
        .controlSize(.small)
        .frame(maxWidth: ReadableColumn.maxLineWidth, alignment: .leading)
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, alignment: .topLeading)
    }

    @ViewBuilder
    private func ready(_ share: CompanyShare) -> some View {
        CompanyInvitationBlock(text: share.invitation, prominent: true)
        VStack(alignment: .leading, spacing: Spacing.medium) {
            WizardValueRow(label: Wizard.linkLabel, value: share.link, button: Wizard.copyTitle) {
                WizardPasteboard.copy(share.link)
            }
            WizardValueRow(label: Wizard.codeLabel, value: share.code, button: Wizard.copyTitle) {
                WizardPasteboard.copy(share.code)
            }
            WizardValueRow(label: Wizard.profileLabel, value: model.profileFileName, button: Wizard.saveProfile) {
                Task {
                    await WizardProfileFile.save(fileName: model.profileFileName, problem: { profileProblem = $0 },
                                                 make: { await model.profile() })
                }
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        if let profileProblem { WizardProblem(text: profileProblem) }
        if let note = model.slackLinkNote { WizardCaption(note) }
    }
}

/// Go's invitation text (`company.Invitation`) in a read-only, selectable
/// block with **Copy invitation**: the Invite page's prominent action, a
/// secondary one on Publish (where **Connect this Mac** is prominent).
struct CompanyInvitationBlock: View {
    let text: String
    let prominent: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(Model.invitationLabel).font(.caption.weight(.semibold)).foregroundStyle(.secondary)
            Text(text)
                .font(.callout)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
                .padding(Spacing.medium)
                .frame(maxWidth: .infinity, alignment: .leading)
                .card()
            HStack {
                Spacer(minLength: 0)
                copyButton
            }
        }
    }

    @ViewBuilder
    private var copyButton: some View {
        let button = Button(Model.copyInvitation) { WizardPasteboard.copy(text) }
        if prominent {
            button.buttonStyle(.kitPrimary)
        } else {
            button.buttonStyle(.kitSecondary)
        }
    }
}
