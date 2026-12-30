import SwiftUI
import GRDB
import WatchtowerCore
import WatchtowerInterface

/// The Inbox's Learned Rules (opened from the header's ⋯ in the reading
/// pane): the rules of the Inbox setup, then mutes and boosts, with an inline
/// add form for these two under the `+` — no sheet.
struct InboxLearnedRulesView: View {
    @State private(set) var vm: InboxLearnedRulesViewModel
    @State private var showAdd = false

    init(vm: InboxLearnedRulesViewModel) { _vm = State(initialValue: vm) }

    init(db: DatabasePool, tower: (any InboxSetupTower)? = nil, onInboxChange: @escaping () async -> Void = {}) {
        self.init(vm: InboxLearnedRulesViewModel(db: db, tower: tower, onInboxChange: onInboxChange))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Spacer()
                Button {
                    vm.addError = nil
                    showAdd = true
                } label: { Image(systemName: "plus") }
                    .buttonStyle(.kitIcon(isOn: showAdd))
                    .help("Add Rule")
                    .accessibilityLabel("Add Rule")
                    .disabled(showAdd)
            }
            .padding(.horizontal, Spacing.medium)
            if showAdd {
                // The form stays (its input kept, the reason shown in it) when
                // the rule wasn't saved; Cancel and Esc always close it — a save
                // still under way may land after.
                AddRuleSheet(error: vm.addError, onCancel: { showAdd = false }, onSave: { scope, weight, type in
                    if await vm.addRule(ruleType: type, scopeKey: scope, weight: weight) { showAdd = false }
                })
                .card()
                .padding(.horizontal, Spacing.medium)
                .padding(.vertical, Spacing.regular)
            }
            List {
                if let error = vm.errorMessage {
                    WriteErrorBanner(message: error) { vm.errorMessage = nil }
                }
                if vm.showsInbox { inboxSection }
                Section("Mutes (\(vm.mutes.count))") {
                    ForEach(vm.mutes) { r in ruleRow(r) }
                }
                Section("Boosts (\(vm.boosts.count))") {
                    ForEach(vm.boosts) { r in ruleRow(r) }
                }
            }
        }
        .task {
            await vm.load()
            await vm.loadInbox()
        }
    }

    @ViewBuilder private var inboxSection: some View {
        if let note = vm.inboxNote { InboxSetupNote(text: note).listRowSeparator(.hidden) }
        if let error = vm.inboxError {
            Section("Inbox") {
                HStack(spacing: Spacing.medium) {
                    InboxSetupNote(text: error)
                    Spacer(minLength: 0)
                    Button("Try Again") { Task { await vm.loadInbox() } }
                        .buttonStyle(.kitSecondary)
                        .disabled(vm.isReadingInbox)
                }
                .listRowSeparator(.hidden)
            }
        } else {
            Section("Inbox (\(vm.inboxRules.count))") {
                ForEach(vm.inboxRules, id: \.self) { inboxRow($0).listRowSeparator(.hidden) }
            }
        }
    }

    private func inboxRow(_ rule: InboxRule) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            Text(rule.action == "fold" ? "Folded" : "On top").fontWeight(.semibold)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(rule.label)
                if rule.unreadable { Text(InboxSetupCheckView.unreadableRule) }
            }
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            Button(role: .destructive) { Task { await vm.removeInboxRule(rule) } } label: { Image(systemName: "trash") }
                .buttonStyle(.plain)
                .disabled(vm.isRemovingInboxRule)
                .help("Remove")
                .accessibilityLabel("Remove, \(rule.label)")
        }
    }

    @ViewBuilder private func ruleRow(_ r: InboxLearnedRule) -> some View {
        HStack {
            Text(r.scopeKey).font(.system(.body, design: .monospaced))
            Spacer()
            Text(String(format: "%+.1f", r.weight)).foregroundStyle(r.weight < 0 ? .red : .green)
            Text(r.source).font(.caption).foregroundStyle(.secondary)
            Button(role: .destructive) { Task { await vm.remove(r) } } label: { Image(systemName: "trash") }
                .buttonStyle(.plain)
                .disabled(vm.pendingWrites.isPending(InboxLearnedRulesViewModel.key(r)))
        }
    }
}

/// The add-rule form, shown inline in Learned Rules (the name is historical).
struct AddRuleSheet: View {
    var error: String?
    var onCancel: () -> Void = {}
    var onSave: (_ scope: String, _ weight: Double, _ type: String) async -> Void
    @State private var scopeType = "sender"
    @State private var scopeValue = ""
    @State private var weight: Double = -0.8
    @State private var ruleType = "source_mute"
    /// The rule is being written (board #670): Save waits; the fields stay.
    @State private var saving = false

    var body: some View {
        Form {
            Picker("Scope type", selection: $scopeType) {
                Text("Sender").tag("sender")
                Text("Channel").tag("channel")
                Text("Jira label").tag("jira_label")
                Text("Trigger").tag("trigger")
            }
            TextField("Scope value", text: $scopeValue)
            Picker("Rule", selection: $ruleType) {
                Text("Mute").tag("source_mute")
                Text("Boost").tag("source_boost")
                Text("Downgrade class").tag("trigger_downgrade")
                Text("Boost trigger").tag("trigger_boost")
            }
            Slider(value: $weight, in: -1...1, step: 0.1) { Text(String(format: "Weight: %+.1f", weight)) }
            if let error {
                Label(error, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption)
                    .foregroundStyle(.red)
            }
            HStack {
                Button("Cancel", action: onCancel)
                    .keyboardShortcut(.cancelAction)
                Button("Save") {
                    saving = true
                    Task {
                        await onSave("\(scopeType):\(scopeValue)", weight, ruleType)
                        saving = false
                    }
                }
                .disabled(saving)
            }
        }.padding()
    }
}
