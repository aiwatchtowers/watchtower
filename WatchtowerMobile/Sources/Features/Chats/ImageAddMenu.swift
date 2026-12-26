import PhotosUI
import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// What the owner added to a field: photos from the library, a camera shot, files (the chat only) or pasted images.
enum ImagePick {
    /// `failed`: picked photos that did not load (one only in iCloud, offline).
    case library([Data], failed: Int = 0)
    case camera(Data)
    case files([URL])
    case pasted([Data])

    static let photosNotLoaded = "Some photos didn't load. Add them again."
}

/// The round + left of a text field (phone images mockups 3): a system menu with Photo Library (up to `remaining`),
/// Camera, and Files when `allowsFiles`; off when there is no room left or while picked photos load. `asButtons`: the sheets' separate photo and
/// camera buttons instead of the menu (mockup 6).
struct ImageAddMenu: View {
    static let library = "Photo Library"
    static let camera = "Camera"
    static let files = "Files"
    static let label = "Add"
    /// The file types the Files picker offers: what the chat's limits can take.
    static let fileTypes: [UTType] = [.image, .pdf, .plainText, .text, .sourceCode, .json, .xml, .commaSeparatedText, .html, .data]

    let remaining: Int
    let allowsFiles: Bool
    let asButtons: Bool
    let onPick: (ImagePick) -> Void
    /// Set while the camera covers the screen (the chat keeps its queued messages under the cover).
    let cameraShown: Binding<Bool>?
    /// Set from a library pick until its photos are loaded (a sheet holds its send meanwhile).
    let loading: Binding<Bool>?

    @State private var showsLibrary = false
    @State private var showsCamera = false
    @State private var showsFiles = false
    @State private var photos: [PhotosPickerItem] = []
    @State private var loadTask: Task<Void, Never>?

    init(
        remaining: Int,
        allowsFiles: Bool,
        asButtons: Bool = false,
        cameraShown: Binding<Bool>? = nil,
        loading: Binding<Bool>? = nil,
        onPick: @escaping (ImagePick) -> Void
    ) {
        self.remaining = remaining
        self.allowsFiles = allowsFiles
        self.asButtons = asButtons
        self.cameraShown = cameraShown
        self.loading = loading
        self.onPick = onPick
    }

    /// `loading` outlives this view: a composer rebuilt during a load must not start a second one over it.
    var isDisabled: Bool { remaining <= 0 || loading?.wrappedValue == true }

    var body: some View {
        Group {
            if asButtons {
                HStack(spacing: 0) {
                    libraryButton
                    cameraButton
                }
                .labelStyle(.iconOnly)
                .buttonStyle(.borderless)
            } else {
                menu
            }
        }
        .disabled(isDisabled || loadTask != nil)
        // A sheet's draft ends with it. A chat's outlives a screen pushed over it, so its photos still land there.
        .onDisappear { if asButtons { cancelLoad() } }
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
        .coversChat(while: showsLibrary || showsFiles)
    }

    private var libraryButton: some View {
        Button { showsLibrary = true } label: { label(Self.library, systemImage: "photo.on.rectangle") }
    }

    private var cameraButton: some View {
        Button { camera.wrappedValue = true } label: { label(Self.camera, systemImage: "camera") }
            .disabled(!UIImagePickerController.isSourceTypeAvailable(.camera))
    }

    /// A button's whole touch square takes the tap; a menu row sizes itself.
    @ViewBuilder
    private func label(_ title: String, systemImage: String) -> some View {
        if asButtons {
            Label(title, systemImage: systemImage)
                .frame(minWidth: PhoneMetrics.minTouch, minHeight: PhoneMetrics.minTouch)
                .contentShape(Rectangle())
        } else {
            Label(title, systemImage: systemImage)
        }
    }

    private var menu: some View {
        Menu {
            libraryButton
            cameraButton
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
        .accessibilityLabel(Self.label)
    }

    private var camera: Binding<Bool> { cameraShown ?? $showsCamera }

    private func load(_ items: [PhotosPickerItem]) {
        guard !items.isEmpty else { return }
        photos = []
        loading?.wrappedValue = true
        loadTask = Task {
            var images: [Data] = []
            for item in items {
                if let data = try? await item.loadTransferable(type: Data.self) { images.append(data) }
            }
            // The sheet is gone: `cancelLoad` already reset the state, and the photos have no draft to go to.
            guard !Task.isCancelled else { return }
            onPick(.library(images, failed: items.count - images.count))
            endLoad()
        }
    }

    private func cancelLoad() {
        guard let loadTask else { return }
        loadTask.cancel()
        endLoad()
    }

    private func endLoad() {
        loadTask = nil
        loading?.wrappedValue = false
    }
}
