import SwiftUI
import WatchtowerCore

/// **Compare…** in the page's side panel: main's text of a recipe beside this
/// Mac's, **Keep Mine** and **Take Main's**. Closing it changes nothing.
struct RecipeComparePanel: View {
    let model: RecipeCompareModel
    let name: String
    let mainBranch: String
    /// A press on this recipe is under way, from here or from its card.
    var isActing = false
    /// The ✕, and a choice Go took.
    let onClose: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
            content
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            footer
        }
        .task { await model.loadIfNeeded() }
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: Spacing.regular) {
                Text("\(name): two versions")
                    .font(.headline)
                    .textSelection(.enabled)
                Spacer()
                Button(action: onClose) {
                    Image(systemName: "xmark")
                }
                .buttonStyle(.kitIcon(isOn: false))
                .help("Close")
                .accessibilityLabel("Close")
            }
            .padding(.horizontal, Spacing.page)
            .padding(.vertical, Spacing.cozy)
            Divider()
            Text("Somebody else changed this recipe on \(mainBranch).")
                .font(.callout)
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.page)
                .padding(.vertical, Spacing.cozy)
        }
    }

    @ViewBuilder private var content: some View {
        switch model.state {
        case .loading:
            ProgressView()
                .controlSize(.small)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        case let .failed(message):
            VStack(alignment: .leading, spacing: Spacing.regular) {
                errorLine(message)
                loadAgain
            }
            .padding(.horizontal, Spacing.page)
        case let .ready(comparison):
            ScrollView {
                texts(RecipeCompareModel.columns(comparison, mainBranch: mainBranch))
            }
        }
    }

    /// The two sides between hairlines, one hairline between them.
    private func texts(_ columns: [RecipeCompareModel.Column]) -> some View {
        VStack(spacing: 0) {
            Divider()
            HStack(alignment: .top, spacing: 0) {
                ForEach(columns, id: \.title) { column in
                    if column.title != columns.first?.title { Divider() }
                    side(column)
                }
            }
            .fixedSize(horizontal: false, vertical: true)
            Divider()
        }
    }

    private func side(_ column: RecipeCompareModel.Column) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(column.title).font(.callout.weight(.semibold))
            if let lines = column.lines {
                AutomationDiffLines(lines: lines)
            } else {
                Text(RecipeCompareModel.Column.deletedText)
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
        }
        .padding(Spacing.cozy)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }

    @ViewBuilder private var footer: some View {
        if case .ready = model.state {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                if let error = model.error {
                    HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                        errorLine(error)
                        loadAgain.disabled(isBusy)
                    }
                }
                HStack(spacing: Spacing.regular) {
                    Spacer()
                    if isBusy { ProgressView().controlSize(.small) }
                    Button("Take \(mainBranch.prefix(1).uppercased() + mainBranch.dropFirst())'s") {
                        choose { await model.takeMain() }
                    }
                    .buttonStyle(.kitSecondary)
                    Button("Keep Mine") {
                        choose { await model.keepMine() }
                    }
                    .buttonStyle(.kitPrimary)
                }
                .disabled(isBusy)
            }
            .padding(Spacing.page)
        }
    }

    private var isBusy: Bool { isActing || model.isChoosing }

    private var loadAgain: some View {
        Button("Load Again") { Task { await model.load() } }
            .buttonStyle(.kitSecondary)
            .controlSize(.small)
    }

    private func errorLine(_ message: String) -> some View {
        Label(message, systemImage: "xmark.octagon")
            .font(.caption)
            .foregroundStyle(Tone.error)
            .fixedSize(horizontal: false, vertical: true)
            .textSelection(.enabled)
    }

    /// Not tied to the view: leaving the panel cancels nothing pressed.
    private func choose(_ press: @escaping @MainActor () async -> Bool) {
        Task {
            if await press() { onClose() }
        }
    }
}

/// The panel of one recipe on the Automations page: its model, kept while the
/// panel is up, and what the statuses say about the recipe meanwhile.
struct RecipeCompareHost: View {
    let pushCenter: AutomationPushCenter
    let path: String
    let onClose: () -> Void

    @State private var model: RecipeCompareModel

    private struct Answer: Equatable {
        let status: RecipeGitStatus?
        let isAnswer: Bool
    }

    init(pushCenter: AutomationPushCenter, path: String, onClose: @escaping () -> Void) {
        self.pushCenter = pushCenter
        self.path = path
        self.onClose = onClose
        _model = State(wrappedValue: RecipeCompareModel(
            read: { try await pushCenter.comparison(path) },
            resolve: { choice in
                if await pushCenter.resolve(path, choice) { return nil }
                return pushCenter.pressError(for: path) ?? AutomationPushCenter.choiceNotSaved
            }
        ))
    }

    private var answer: Answer {
        Answer(status: pushCenter.statuses[path], isAnswer: pushCenter.hasRead && !pushCenter.statusReadFailed)
    }

    var body: some View {
        let status = pushCenter.statuses[path]
        RecipeComparePanel(
            model: model,
            name: status?.displayName ?? ((path as NSString).lastPathComponent as NSString).deletingPathExtension,
            mainBranch: status.flatMap { $0.mainBranch.isEmpty ? nil : $0.mainBranch } ?? "main",
            isActing: pushCenter.acting.contains(path),
            onClose: onClose
        )
        .onChange(of: answer, initial: true) { _, now in
            Task { await model.follow(now.status, isAnswer: now.isAnswer) }
        }
        .onChange(of: model.isSettled, initial: true) { _, settled in
            if settled { onClose() }
        }
    }
}
