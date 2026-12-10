import PhotosUI
import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// What the owner added to a field: photos from the library, a camera shot, files (the chat only) or pasted images.
enum ImagePick {
    case library([Data])
    case camera(Data)
    case files([URL])
    case pasted([Data])
}

/// The round + left of a text field (phone images mockups 3): a system menu with Photo Library (up to `remaining`),
/// Camera, and Files when `allowsFiles`; off when there is no room left.
struct ImageAddMenu: View {
    static let library = "Photo Library"
    static let camera = "Camera"
    static let files = "Files"
    static let label = "Add"
    /// The file types the Files picker offers: what the chat's limits can take.
    static let fileTypes: [UTType] = [.image, .pdf, .plainText, .text, .sourceCode, .json, .xml, .commaSeparatedText, .html, .data]

    let remaining: Int
    let allowsFiles: Bool
    let onPick: (ImagePick) -> Void
    /// Set while the camera covers the screen (the chat keeps its queued messages under the cover).
    let cameraShown: Binding<Bool>?

    @State private var showsLibrary = false
    @State private var showsCamera = false
    @State private var showsFiles = false
    @State private var photos: [PhotosPickerItem] = []

    init(remaining: Int, allowsFiles: Bool, cameraShown: Binding<Bool>? = nil, onPick: @escaping (ImagePick) -> Void) {
        self.remaining = remaining
        self.allowsFiles = allowsFiles
        self.cameraShown = cameraShown
        self.onPick = onPick
    }

    var isDisabled: Bool { remaining <= 0 }

    var body: some View {
        Menu {
            Button(Self.library, systemImage: "photo.on.rectangle") { showsLibrary = true }
            Button(Self.camera, systemImage: "camera") { camera.wrappedValue = true }
                .disabled(!UIImagePickerController.isSourceTypeAvailable(.camera))
            if allowsFiles {
                Button(Self.files, systemImage: "doc") { showsFiles = true }
            }
        } label: {
            Image(systemName: "plus")
                .font(.body.weight(.semibold))
                .foregroundStyle(.secondary)
                .frame(width: PhoneMetrics.addButton, height: PhoneMetrics.addButton)
                .background(Fill.rest, in: Circle())
        }
        .disabled(isDisabled)
        .accessibilityLabel(Self.label)
        .photosPicker(isPresented: $showsLibrary, selection: $photos, maxSelectionCount: max(remaining, 1), matching: .images)
        .onChange(of: photos) { _, items in load(items) }
        .fullScreenCover(isPresented: camera) {
            ChatCameraPicker { data in
                camera.wrappedValue = false
                if let data { onPick(.camera(data)) }
            }
            .ignoresSafeArea()
        }
        .fileImporter(isPresented: $showsFiles, allowedContentTypes: Self.fileTypes, allowsMultipleSelection: true) { result in
            if case let .success(urls) = result { onPick(.files(urls)) }
        }
    }

    private var camera: Binding<Bool> { cameraShown ?? $showsCamera }

    private func load(_ items: [PhotosPickerItem]) {
        guard !items.isEmpty else { return }
        photos = []
        Task {
            var images: [Data] = []
            for item in items {
                if let data = try? await item.loadTransferable(type: Data.self) { images.append(data) }
            }
            if !images.isEmpty { onPick(.library(images)) }
        }
    }
}
