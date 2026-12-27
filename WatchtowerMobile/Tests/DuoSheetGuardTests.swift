import Foundation
import XCTest

/// Every sheet and full-screen cover of the tabs' screens is classified (iPhone Duo spec §7, A3): one with typed text
/// opens on its tab's host (`TabSheetHost`, above the columns a fold builds again), one that only shows something
/// may stay on its screen, which a fold closes. A new presenter outside both fails here until it is classified.
final class DuoSheetGuardTests: XCTestCase {
    /// The display-only presenters left on their screens: the file and the view each one presents. No line numbers,
    /// so an edit above a presenter does not break the list.
    static let displayOnlyPresenters: [(file: String, presents: String)] = [
        ("Features/Inbox/InboxTuneSheet.swift", "ArtifactViewer"),
        ("Features/Now/NowSections.swift", "RelaySubscriptionSheet"),
        ("Features/Chats/ChatConversationView.swift", "ArtifactViewer"),
        ("Features/Chats/ChatConversationView.swift", "ChatSourcesList"),
        // The camera: a capture, no text to lose; a fold closes it as it closes the menu it came from.
        ("Features/Chats/ImageAddMenu.swift", "ChatCameraPicker"),
        ("Features/Workbench/WorkchatView.swift", "WorkchatAgentsSheet"),
        ("Features/Workbench/SessionChatView.swift", "WorkchatAgentsSheet"),
        // Not display-only: Watchman's goal form, over the start sheet. Its presenter is the start sheet, which the
        // host presents (`TabSheet.startSession`), so a fold builds neither again and the goal keeps its text; the
        // host has one sheet a tab, and moving the goal there would close the start it follows.
        ("Features/Workbench/StartSessionSheet.swift", "HandOverKeptSheet")
    ]

    private static let folders = [
        "Features/Inbox", "Features/Now", "Features/Usage", "Features/Chats", "Features/Asks", "Features/Workbench"
    ]

    private static let presenter = try? NSRegularExpression(pattern: #"\.(sheet|fullScreenCover)\(\s*(isPresented|item)\s*:"#)

    /// How far after a presenter its presented view's name is looked for.
    private static let reach = 500

    private var sources: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerMobile
            .appendingPathComponent("Sources")
    }

    func testEverySheetIsClassified() throws {
        let presenter = try XCTUnwrap(Self.presenter)
        var unused = Self.displayOnlyPresenters.map { "\($0.file): \($0.presents)" }
        for file in try swiftFiles() {
            let text = try String(contentsOf: sources.appendingPathComponent(file), encoding: .utf8)
            let source = text as NSString
            var listed = Self.displayOnlyPresenters.filter { $0.file == file }
            for match in presenter.matches(in: text, range: NSRange(location: 0, length: source.length)) {
                let after = source.substring(with: NSRange(
                    location: match.range.location, length: min(Self.reach, source.length - match.range.location)))
                let line = source.substring(to: match.range.location).filter { $0 == "\n" }.count + 1
                guard let index = listed.firstIndex(where: { after.contains($0.presents) }) else {
                    XCTFail("\(file):\(line): classify this sheet: text → TabSheetHost, display-only → displayOnlyPresenters")
                    continue
                }
                unused.removeAll { $0 == "\(file): \(listed[index].presents)" }
                listed.remove(at: index)
            }
        }
        XCTAssertEqual(unused, [], "displayOnlyPresenters names a sheet that is gone")
    }

    /// The host presents every typed sheet, and from one place: the tab's.
    func testTabSheetHostPresentsOnce() throws {
        let host = try String(contentsOf: sources.appendingPathComponent("App/TabSheetHost.swift"), encoding: .utf8)
        let presenter = try XCTUnwrap(Self.presenter)
        let count = presenter.numberOfMatches(in: host, range: NSRange(location: 0, length: (host as NSString).length))
        XCTAssertEqual(count, 1, "one .sheet(item:) for every typed sheet of a tab")
    }

    /// The Swift files of the tabs' screens, relative to `Sources`.
    private func swiftFiles() throws -> [String] {
        var files: [String] = []
        for folder in Self.folders {
            let root = sources.appendingPathComponent(folder)
            guard let walker = FileManager.default.enumerator(at: root, includingPropertiesForKeys: nil) else { continue }
            for case let url as URL in walker where url.pathExtension == "swift" {
                files.append(folder + "/" + String(url.path.dropFirst(root.path.count + 1)))
            }
        }
        XCTAssertFalse(files.isEmpty, "the tabs' sources are found")
        return files.sorted()
    }
}
