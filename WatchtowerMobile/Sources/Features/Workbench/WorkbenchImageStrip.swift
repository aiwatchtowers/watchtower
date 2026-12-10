import SwiftUI

/// The staged images above a workbench text field (phone images mockup 4): a 64 pt thumbnail each with a ✕, a
/// spinner while it uploads, a red "!" on a failed one whose tap offers Retry or Remove. Nothing when empty.
struct WorkbenchImageStrip: View {
    let images: StagedImages

    static let retry = "Retry"
    static let remove = "Remove"

    @State private var failedShown: StagedImage?

    var body: some View {
        if !images.images.isEmpty {
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Spacing.compact) {
                    ForEach(Array(images.images.enumerated()), id: \.element.id) { index, image in
                        thumb(image, number: index + 1)
                    }
                }
                .padding(Spacing.compact)
            }
            .confirmationDialog(
                failedMessage, isPresented: dialogShown, titleVisibility: .visible, presenting: failedShown
            ) { image in
                Button(Self.retry) { images.retry(id: image.id) }
                Button(Self.remove, role: .destructive) { images.remove(id: image.id) }
            }
        }
    }

    private func thumb(_ image: StagedImage, number: Int) -> some View {
        picture(image)
            .frame(width: PhoneMetrics.stagedImage, height: PhoneMetrics.stagedImage)
            .clipShape(RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
            .overlay { if image.state == .uploading { uploadingCover } }
            .overlay(alignment: .topTrailing) {
                if !isFailed(image) {
                    badge("xmark", color: .gray, lift: -Spacing.small) { images.remove(id: image.id) }
                        .accessibilityLabel("Remove image \(number)")
                }
            }
            .overlay(alignment: .bottomTrailing) {
                if isFailed(image) {
                    badge("exclamationmark", color: .red, lift: Spacing.small) { failedShown = image }
                        .accessibilityLabel("Image \(number) failed to upload")
                        .accessibilityHint("Retry or remove")
                }
            }
            .accessibilityElement(children: .contain)
            .accessibilityLabel(label(image, number: number))
    }

    @ViewBuilder
    private func picture(_ image: StagedImage) -> some View {
        if let thumbnail = image.thumbnail {
            Image(uiImage: thumbnail)
                .resizable()
                .scaledToFill()
                .saturation(isFailed(image) ? PhoneOpacity.dimmed : 1)
        } else {
            Fill.selected
                .overlay { Image(systemName: "photo").foregroundStyle(.secondary) }
        }
    }

    private var uploadingCover: some View {
        RoundedRectangle(cornerRadius: Radius.container, style: .continuous)
            .fill(.white)
            .opacity(PhoneOpacity.busy)
            .overlay { ProgressView() }
    }

    private func badge(_ symbol: String, color: Color, lift: CGFloat, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Image(systemName: symbol)
                .font(.caption2.weight(.bold))
                .foregroundStyle(.white)
                .frame(width: PhoneMetrics.iconColumn, height: PhoneMetrics.iconColumn)
                .background(color, in: Circle())
                .overlay(Circle().stroke(.white, lineWidth: Stroke.selection))
        }
        .buttonStyle(.plain)
        .offset(x: Spacing.small, y: lift)
    }

    private func isFailed(_ image: StagedImage) -> Bool {
        if case .failed = image.state { true } else { false }
    }

    private func label(_ image: StagedImage, number: Int) -> String {
        switch image.state {
        case .uploading: "Image \(number), uploading"
        case .uploaded: "Image \(number)"
        case .failed: "Image \(number), failed"
        }
    }

    private var failedMessage: String {
        if case let .failed(message)? = failedShown?.state { message } else { "" }
    }

    private var dialogShown: Binding<Bool> {
        Binding(get: { failedShown != nil }, set: { if !$0 { failedShown = nil } })
    }
}
