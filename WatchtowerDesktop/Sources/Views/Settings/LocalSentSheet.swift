import DesignKit
import SwiftUI
import WatchtowerCore

/// The question before **Send to Claude or Codex** is saved. Return and Escape
/// keep the data here.
struct LocalSendingQuestionSheet: View {
    private typealias Copy = LocalOnlyCopy
    private static let width: CGFloat = 470

    let model: LocalOnlySettingsModel
    let question: LocalOnlySettingsModel.SendingQuestion
    /// With macOS keyboard navigation on, a stray Space presses the focused
    /// button; the first one in the row is Allow Sending.
    @FocusState private var isKeepWaitingFocused: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.cozy) {
            Text(Copy.sendingTitle).font(.headline).accessibilityAddTraits(.isHeader)
            Text(question.text).fixedSize(horizontal: false, vertical: true)
            Text(Copy.sendingIsFinal)
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button(Copy.allowSending) { Task { await model.allowSending() } }
                    .buttonStyle(.kitSecondary)
                    .disabled(model.isSaving)
                Button(Copy.keepWaiting) { model.keepWaiting() }
                    .buttonStyle(.kitPrimary)
                    .keyboardShortcut(.defaultAction)
                    .focused($isKeepWaitingFocused)
            }
            .font(nil) // the button styles have their own
            .padding(.top, Spacing.compact)
        }
        .controlSize(.small)
        .font(.body)
        .padding(Spacing.large)
        .frame(width: Self.width)
        .defaultFocus($isKeepWaitingFocused, true)
        .background {
            Button("") { model.keepWaiting() }.keyboardShortcut(.cancelAction).hidden()
        }
    }
}

/// What was sent to Claude or Codex in the last 30 days.
struct LocalSentSheet: View {
    private typealias Copy = LocalOnlyCopy
    private static let width: CGFloat = 520
    private static let sourcesWidth: CGFloat = 136
    private static let providerWidth: CGFloat = 56

    let list: LocalSentList
    let close: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.cozy) {
            Text(Copy.sentTitle).font(.headline).accessibilityAddTraits(.isHeader)
            if list.isUnreadable {
                Text(Copy.sentUnreadable).foregroundStyle(Tone.warning)
            } else if let items = list.items {
                rows(items)
                Text(Copy.sentKept).font(.caption).foregroundStyle(.secondary)
            } else {
                ProgressView()
                    .controlSize(.small)
                    .accessibilityLabel(Copy.checking)
                    .frame(maxWidth: .infinity)
                    .padding(Spacing.page)
            }
            foot
        }
        .controlSize(.small)
        .font(.body)
        .padding(Spacing.large)
        .frame(width: Self.width)
        .background {
            Button("", action: close).keyboardShortcut(.cancelAction).hidden()
        }
        .task { await list.load() }
    }

    /// A long outage sends hundreds of calls, so the rows scroll.
    private func rows(_ items: [LocalSentList.Item]) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Spacing.regular) {
                ForEach(Array(items.enumerated()), id: \.offset) { row($0.element) }
            }
        }
        .frame(maxHeight: ListLayout.pickerListHeight)
        .fixedSize(horizontal: false, vertical: true)
    }

    private func row(_ item: LocalSentList.Item) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            Text(item.time)
                .foregroundStyle(.secondary)
                .monospacedDigit()
                .frame(width: ListLayout.dateColumn, alignment: .leading)
            Text(item.work).frame(maxWidth: .infinity, alignment: .leading)
            Text(item.sourceNames).frame(width: Self.sourcesWidth, alignment: .leading)
            Text(item.providerName).frame(width: Self.providerWidth, alignment: .leading)
        }
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityElement(children: .combine)
    }

    private var foot: some View {
        HStack(spacing: Spacing.regular) {
            Spacer()
            if list.isUnreadable {
                if list.isLoading { ProgressView().controlSize(.small).accessibilityLabel(Copy.checking) }
                Button(Copy.close, action: close).buttonStyle(.kitSecondary)
                Button(Copy.tryAgain) { Task { await list.load() } }
                    .buttonStyle(.kitPrimary)
                    .keyboardShortcut(.defaultAction)
                    .disabled(list.isLoading)
            } else {
                Button(Copy.close, action: close)
                    .buttonStyle(.kitPrimary)
                    .keyboardShortcut(.defaultAction)
            }
        }
        .font(nil)
        .padding(.top, Spacing.compact)
    }
}
