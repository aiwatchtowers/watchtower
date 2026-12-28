import ChatUI
import Observation
import SwiftUI

/// The workchat composer's draft: the text and the images staged for the line (phone images spec §4). A line of text
/// alone leaves the composer once it is in the outbox. A line with images keeps its text and images until the Mac
/// applied or held it, and Send is off until then, whatever the owner types meanwhile. A refused one
/// (`upload_pending`, `outcome_unknown`…) is sent again as a new action with the same upload ids.
@MainActor
@Observable
final class WorkchatDraft {
    var text = ""
    /// The text as the composer's field binds it: a change through here is the reader's typing.
    var typedText: String {
        get { text }
        set {
            if newValue != text { edits += 1 }
            text = newValue
        }
    }
    /// The reader's typing in the field. Its own observable property: only `ChatEditsWatcher` reads it.
    private(set) var edits = 0
    /// Lines the reader sent from here.
    private(set) var ownSends = 0
    /// nil until the screen knows the session's workbench.
    private(set) var images: StagedImages?
    /// Photos picked from the library are still loading: not staged yet, so Send waits for them.
    var loadingPhotos = false
    /// The image line the Mac has not answered yet.
    private var sent: SentDraft?
    /// Action id → the images it was sent with: the thumbnails of its bubble.
    private(set) var sentImages: [String: [StagedImage]] = [:]

    private struct SentDraft {
        let id: String
        let text: String
        let uploadIDs: [String]
    }

    /// The draft is gone for good: `AppNavigation` keeps one per session until the hub changes (`resetStacks`), so a
    /// pop or a fold keeps the staged images; only a hub switch lets them go.
    deinit {
        guard let images = _images else { return }
        Task { @MainActor in images.close() }
    }

    func attach(_ images: StagedImages?) {
        if self.images == nil { self.images = images }
    }

    /// What the reader does in this composer, for the session's feed.
    var readerSignals: ChatReaderSignals {
        ChatReaderSignals(ownSends: ownSends) { self.edits }
    }

    var sentID: String? { sent?.id }

    var isWaiting: Bool { sent != nil }

    func send(sessionID: Int64, through inputs: SessionInputSender) async throws {
        guard !isWaiting, !loadingPhotos, images?.canSend ?? true else { return }
        let text = text
        let staged = images?.images ?? []
        let uploadIDs = images?.uploadIDs ?? []
        guard let id = try await inputs.sendLine(sessionID: sessionID, text: text, uploadIDs: uploadIDs) else { return }
        ownSends += 1
        if uploadIDs.isEmpty {
            if self.text == text { self.text = "" }
        } else {
            sentImages[id] = staged
            sent = SentDraft(id: id, text: text, uploadIDs: uploadIDs)
        }
    }

    /// The Mac applied the image line, or holds it (the composed line is the Mac's now): what was sent leaves the
    /// composer, what the owner changed since stays. It refused it: the draft stays and can be sent again.
    func settle(lines: [SessionInputModel.LineRow], deliveries: [String: SessionInputDelivery]) {
        guard let sent else { return }
        if deliveries[sent.id] == nil {
            let line = lines.first { $0.id == sent.id }
            switch line?.state {
            case .held?: break
            case .failed?:
                self.sent = nil
                return
            case .waiting?, nil: return
            }
        }
        if text == sent.text { text = "" }
        sent.uploadIDs.forEach { images?.remove(id: $0) }
        // Nothing is left: the last add's refusal goes too.
        if images?.images.isEmpty == true { images?.clear() }
        self.sent = nil
    }

    /// Drops the thumbnails of lines that have no bubble any more.
    func keepSentImages(of bubbles: [String]) {
        sentImages = sentImages.filter { $0.key == sentID || bubbles.contains($0.key) }
    }
}

/// The images of a line the phone sent, above its bubble.
struct SentImagesRow: View {
    let images: [StagedImage]

    var body: some View {
        if !images.isEmpty {
            HStack(spacing: Spacing.compact) {
                ForEach(images) { image in
                    Group {
                        if let thumbnail = image.thumbnail {
                            Image(uiImage: thumbnail).resizable().scaledToFill()
                        } else {
                            Fill.selected.overlay { Image(systemName: "photo").foregroundStyle(.secondary) }
                        }
                    }
                    .frame(width: PhoneMetrics.stagedImage, height: PhoneMetrics.stagedImage)
                    .clipShape(RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
                }
            }
            .frame(maxWidth: .infinity, alignment: .trailing)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(images.count == 1 ? "1 image" : "\(images.count) images")
        }
    }
}
