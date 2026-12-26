import SwiftUI
import WatchtowerCore

/// The Always-on host section of Settings → Mobile (AOH Phase 1 Task 29, UI
/// spec `docs/superpowers/specs/2026-12-13-aoh-phase1-ui-design.md` §2, approved mockups
/// `docs/design/mockups/aoh-phase1/`). Every line comes from `AlwaysOnHostModel`.
struct AlwaysOnHostSection: View {
    typealias Copy = AlwaysOnHostModel
    let model: AlwaysOnHostModel
    @Environment(\.openURL) private var openURL

    var body: some View {
        Group {
            switch model.state {
            case .hidden:
                EmptyView()
            case .loading:
                SettingsSection(title: Copy.sectionTitle) {
                    HStack(spacing: Spacing.regular) {
                        ProgressView().controlSize(.small)
                        Text(Copy.loadingText).foregroundStyle(.secondary)
                    }
                }
            case .error(let message):
                SettingsSection(title: Copy.sectionTitle) {
                    SettingRow(title: message) {
                        Button(Copy.retryTitle) { Task { await model.reload() } }.buttonStyle(.kitSecondary)
                    }
                }
            case .ready:
                ready
            }
        }
        .sheet(item: Binding(get: { model.link }, set: { if $0 == nil { Task { await model.linkDismissed() } } })) { sheet in
            AlwaysOnHostLinkSheet(model: sheet) { Task { await model.linkDismissed() } }
        }
        .confirmationDialog(
            Copy.removeQuestion(model.host?.name ?? Copy.defaultHostName),
            isPresented: Binding(get: { model.pendingRemove }, set: { model.pendingRemove = $0 }),
            titleVisibility: .visible
        ) {
            Button("Remove", role: .destructive) { Task { await model.remove() } }
            Button(Copy.cancelTitle, role: .cancel) {}
        } message: {
            Text(Copy.removeMessage)
        }
        .confirmationDialog(
            Copy.goneForGoodQuestion,
            isPresented: Binding(get: { model.pendingGoneForGood != nil }, set: { if !$0 { model.pendingGoneForGood = nil } }),
            titleVisibility: .visible,
            presenting: model.pendingGoneForGood
        ) { removed in
            Button("Delete", role: .destructive) { Task { await model.goneForGood(removed) } }
            Button(Copy.cancelTitle, role: .cancel) {}
        } message: { _ in
            Text(Copy.goneForGoodMessage)
        }
    }

    @ViewBuilder private var ready: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            SettingsSection(title: Copy.sectionTitle) {
                if model.showsEmpty {
                    emptyRow
                }
                if let host = model.host {
                    AlwaysOnHostRow(host: host, removal: model.removal, busy: model.busy) { openURL($0.url) }
                    if case .failed(let text) = model.removal {
                        SettingRow(title: text) {
                            Button(Copy.retryTitle) { Task { await model.remove() } }
                                .buttonStyle(.kitSecondary)
                                .disabled(model.busy)
                        }
                    }
                    if case .running(_, true) = model.removal {
                        Button(Copy.retryTitle) { Task { await model.remove() } }
                            .buttonStyle(.kitSecondary)
                            .disabled(model.busy)
                    }
                    if !host.mobileOff, model.removal == nil {
                        AlwaysOnHostAccounts(model: model)
                        AlwaysOnHostAIRow(host: host) { openURL(Copy.Guide.setUpAI.url) }
                    }
                }
                ForEach(model.removedHosts) { removed in
                    removedRow(removed)
                }
            }
            if model.showsEmpty {
                HStack(spacing: Spacing.regular) {
                    Button(Copy.linkHostTitle) { model.openLink() }.buttonStyle(.kitSecondary)
                    Button(Copy.Guide.setUpPi.title) { openURL(Copy.Guide.setUpPi.url) }.buttonStyle(.kitQuiet)
                }
            } else if model.host != nil, model.removal == nil {
                Button(Copy.removeTitle) { model.pendingRemove = true }
                    .buttonStyle(.kitDestructive)
                    .disabled(model.busy)
            }
        }
    }

    /// A removed host, with It Is Gone for Good's progress or failure (§2.7).
    @ViewBuilder private func removedRow(_ removed: AlwaysOnHostModel.RemovedHost) -> some View {
        let gone = model.goneForGood[removed.id]
        SettingRow(title: Copy.removedTitle(removed.name), caption: Copy.removedCaption) {
            if case .running = gone {
                HStack(spacing: Spacing.small) {
                    ProgressView().controlSize(.small)
                    Text(Copy.removingText).foregroundStyle(.secondary)
                }
            } else {
                Button(Copy.removeGoneForGoodTitle) { model.pendingGoneForGood = removed }
                    .buttonStyle(.kitDestructive)
                    .disabled(model.busy)
            }
        }
        switch gone {
        case .running(let lines, _):
            ForEach(lines, id: \.self) { Text($0).font(.caption).foregroundStyle(.secondary) }
        case .failed(let text):
            SettingRow(title: text) {
                Button(Copy.retryTitle) { Task { await model.goneForGood(removed) } }
                    .buttonStyle(.kitSecondary)
                    .disabled(model.busy)
            }
        case nil:
            EmptyView()
        }
    }

    @ViewBuilder private var emptyRow: some View {
        SettingRow(title: Copy.emptyTitle, caption: Copy.emptyCaption) { EmptyView() }
        if model.emptyMovesToRelay {
            Text(Copy.iCloudLine).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// The linked host: its name, kind, link date and version, its chip, and the
/// lines that explain it (spec §2.1, §2.2), or Removing… (§2.7).
struct AlwaysOnHostRow: View {
    typealias Copy = AlwaysOnHostModel
    let host: AlwaysOnHostModel.Host
    var removal: AlwaysOnHostModel.Removal?
    var busy = false
    var openGuide: (AlwaysOnHostModel.Guide) -> Void = { _ in }

    private var removingLines: [String] {
        if case .running(let lines, _) = removal { return lines }
        return []
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                    names
                    Spacer(minLength: Spacing.medium)
                    trailing
                }
                VStack(alignment: .leading, spacing: Spacing.small) {
                    names
                    HStack(spacing: Spacing.regular) { trailing }
                }
            }
            if !removingLines.isEmpty || (removal == nil && (host.line != nil || !host.reasons.isEmpty)) {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    if !removingLines.isEmpty {
                        ForEach(removingLines, id: \.self) { text in
                            Text(text).font(.caption).foregroundStyle(.secondary)
                        }
                    } else {
                        if let line = host.line {
                            Text(line).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                        }
                        ForEach(host.reasons, id: \.self) { reason in
                            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                                Text(reason.text)
                                    .font(.caption)
                                    .foregroundStyle(AlwaysOnHostTone.color(reason.tone))
                                    .fixedSize(horizontal: false, vertical: true)
                                if let guide = reason.guide {
                                    Button(guide.title) { openGuide(guide) }.buttonStyle(.kitQuiet).controlSize(.small)
                                }
                            }
                        }
                    }
                }
            }
        }
        .kitRow(isSelected: false)
    }

    private var names: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(host.name)
            if !host.detail.isEmpty {
                Text(host.detail).font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    @ViewBuilder private var trailing: some View {
        if removal != nil {
            if !removingLines.isEmpty {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.small)
                    Text(Copy.removingText).font(.caption).foregroundStyle(.secondary)
                }
            }
        } else {
            if busy { ProgressView().controlSize(.small) }
            let (text, color) = AlwaysOnHostTone.chip(host.chip)
            Chip(text: text, color: color)
        }
    }
}

enum AlwaysOnHostTone {
    static func color(_ tone: MobileSettingsModel.LineTone) -> Color {
        switch tone {
        case .neutral: .secondary
        case .warning: Tone.warning
        case .error: Tone.error
        }
    }

    static func chip(_ chip: AlwaysOnHostModel.Chip) -> (String, Color) {
        switch chip {
        case .standby: ("Standby", Tone.status("gray"))
        case .holding: ("Keeping things going", Tone.success)
        case .handback: ("Handing back…", Tone.warning)
        case .away: ("Away", Tone.warning)
        case .waiting: ("Waiting", Tone.warning)
        case .mobileOff: ("Mobile sync off", Tone.status("gray"))
        }
    }
}

/// "AI on the host" (spec §2.6): the route the host's heartbeat reports.
struct AlwaysOnHostAIRow: View {
    typealias Copy = AlwaysOnHostModel
    let host: AlwaysOnHostModel.Host
    var openGuide: () -> Void = {}

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            SettingRow(title: Copy.aiTitle, caption: host.aiCaption) {
                Button(Copy.Guide.setUpAI.title) { openGuide() }.buttonStyle(.kitQuiet)
            }
            if let warning = host.aiWarning {
                Text(warning).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
            }
        }
    }
}

/// "Accounts on the host" and "Quick Connections on the host" (spec §2.4, §2.5).
struct AlwaysOnHostAccounts: View {
    typealias Copy = AlwaysOnHostModel
    let model: AlwaysOnHostModel

    var body: some View {
        if let error = model.accountsError {
            Text(error).font(.caption).foregroundStyle(Tone.error)
        }
        if !model.accountRows.isEmpty {
            list(Copy.accountsTitle, model.accountRows)
        }
        if !model.connectionRows.isEmpty {
            list(Copy.connectionsTitle, model.connectionRows)
        }
    }

    private func list(_ title: String, _ rows: [AlwaysOnHostModel.Row]) -> some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            Text(title).font(.subheadline.weight(.semibold))
            if let notice = model.accountsNotice {
                Text(notice).font(.caption).foregroundStyle(Tone.warning)
            }
            ForEach(rows) { row in
                if model.signingIn == row.id {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        Text(row.title)
                        SignInWaitLine(line: Copy.waitingLine, hint: Copy.waitingHint, cancelTitle: Copy.cancelTitle) {
                            model.cancelSignIn()
                        }
                    }
                } else {
                    SettingRow(title: row.title, caption: row.caption, captionTone: captionTone(row.tone)) {
                        if let action = row.action {
                            Button(action) { Task { await model.signIn(row.id) } }
                                .buttonStyle(.kitSecondary)
                                .disabled(model.signInsOff)
                        }
                    }
                }
            }
        }
    }

    private func captionTone(_ tone: MobileSettingsModel.LineTone) -> Color? {
        tone == .neutral ? nil : AlwaysOnHostTone.color(tone)
    }
}
