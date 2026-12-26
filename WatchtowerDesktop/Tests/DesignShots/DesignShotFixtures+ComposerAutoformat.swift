import AppKit
@testable import ChatUI
import ChatWire
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerChatText

/// The composer's autoformat states (#2833): a list being typed, chips over pasted texts and links, a chip's
/// popover and the over-limit attach. Synthetic data only.
@MainActor
extension ComposerShotFixtures {
    static func composerListItems() -> AnyView {
        field(text: "Before the release:\n- rerun the import job\n- check the schema diff\n  - only the failed rows\n- ",
              key: nil)
    }

    static func composerLinkChip() -> AnyView {
        let url = "https://example.com/acme/watchtower/pull/1169/files"
        var chips = ComposerChips()
        let log = (1...24).map { "row \($0) rejected: schema mismatch" }.joined(separator: "\n")
        _ = chips.add(.text(log))
        _ = chips.add(.link(url))
        return field(text: "Compare \(url) with the failures in \(log)", key: "shot.link", chips: chips)
    }

    static func composerPasteChipPopover() -> AnyView {
        let log = (1...240).map { "2026-12-12 10:\($0 % 60) import: row \($0) rejected: schema mismatch" }
            .joined(separator: "\n")
        let text = ComposerChipPopoverContent(kind: .text, number: 1, payload: log, expand: {}, remove: {},
                                              copy: {}, open: nil, attach: nil)
        let link = ComposerChipPopoverContent(kind: .link, number: 2,
                                              payload: "https://example.com/acme/watchtower/pull/1169/files",
                                              expand: {}, remove: {}, copy: nil, open: {}, attach: nil)
        return AnyView(VStack(alignment: .leading, spacing: Spacing.large) {
            ComposerChipPopover(content: text)
            ComposerChipPopover(content: link)
        }
        .padding(Spacing.medium)
        .macComposerStyle()
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .detailBackground())
    }

    static func composerOverLimit() -> AnyView {
        let dump = String(repeating: "acme export row; ", count: 2_000)
        var chips = ComposerChips()
        _ = chips.add(.text(dump))
        return field(text: "Why is this so slow? \(dump)", key: "shot.over-limit", chips: chips, files: true)
    }

    /// A Mac composer field over `text`, its chips (if any) already in the cache under `key`.
    private static func field(text: String, key: String?, chips: ComposerChips? = nil, files: Bool = false) -> AnyView {
        if let key, let chips { ComposerChipsCache.shared.store(chips, for: key) }
        var stored = text
        return AnyView(ChatComposerBar(input: ChatComposerField(
            text: Binding(get: { stored }, set: { stored = $0 }),
            isStreaming: false,
            config: ChatComposerFieldConfig(placeholder: "Ask about your work…", maxHeight: 160, chipsKey: key),
            onSend: {},
            onAttachFiles: files ? { _ in } : nil,
            onPasteData: files ? { _, _ in true } : nil
        ))
        .macComposerStyle()
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .padding(.vertical, Spacing.medium)
        .macChatStyle(hooks: ChatMacArtifactHooks())
        .detailBackground())
    }
}
