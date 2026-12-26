import XCTest
@testable import WatchtowerChatText

final class PasteClassifierTests: XCTestCase {
    private let png = "public.png"
    private let tiff = "public.tiff"
    private let pdf = "com.adobe.pdf"
    private let string = "public.utf8-plain-text"
    private let fileURL = "public.file-url"

    func testPlainTextInsertsAsBefore() {
        XCTAssertEqual(PasteClassifier.classify(types: [string], fileURLs: [], text: "hello"),
                       .insertText)
    }

    func testFinderCopyAttachesEveryFileIgnoringNamesAndIcon() {
        let urls = [URL(fileURLWithPath: "/tmp/a.png"), URL(fileURLWithPath: "/tmp/b dir")]
        XCTAssertEqual(PasteClassifier.classify(types: [fileURL, string, tiff], fileURLs: urls, text: "a.png\rb dir"),
                       .attachFiles(urls))
    }

    func testScreenshotPNGOrTIFFAttachesImage() {
        XCTAssertEqual(PasteClassifier.classify(types: [png], fileURLs: [], text: nil), .attachImage)
        XCTAssertEqual(PasteClassifier.classify(types: [tiff], fileURLs: [], text: nil), .attachImage)
        XCTAssertEqual(PasteClassifier.classify(types: ["public.jpeg"], fileURLs: [], text: nil), .attachImage)
    }

    func testTextWithImageKeepsTheText() {
        // A rich copy (a document, Slack, a spreadsheet) carries a picture of the same selection.
        XCTAssertEqual(PasteClassifier.classify(types: [string, tiff, pdf], fileURLs: [], text: "Q3 numbers"),
                       .insertText)
    }

    func testCopyImageWithItsLinkAttachesTheImage() {
        XCTAssertEqual(PasteClassifier.classify(types: [string, tiff], fileURLs: [],
                                                text: "https://example.com/pic.png"), .attachImage)
        XCTAssertEqual(PasteClassifier.classify(types: [string, png], fileURLs: [], text: "  \n"), .attachImage)
    }

    func testALinkAloneStaysText() {
        XCTAssertEqual(PasteClassifier.classify(types: [string], fileURLs: [], text: "https://example.com"),
                       .insertText)
    }

    func testPDFOnlyAttachesPDF() {
        XCTAssertEqual(PasteClassifier.classify(types: [pdf], fileURLs: [], text: nil), .attachPDF)
    }

    func testImageBeatsPDFRenderingOfTheSameSelection() {
        XCTAssertEqual(PasteClassifier.classify(types: [pdf, tiff], fileURLs: [], text: nil), .attachImage)
    }

    func testNothingUsableFallsBackToTheNormalPaste() {
        XCTAssertEqual(PasteClassifier.classify(types: ["public.rtf"], fileURLs: [], text: nil),
                       .insertText)
    }

    private func log(_ lines: Int) -> String {
        (1...lines).map { "line \($0)" }.joined(separator: "\n")
    }

    func testIsLongByLines() {
        XCTAssertTrue(PasteClassifier.isLong(log(15)))
        XCTAssertFalse(PasteClassifier.isLong(log(14)))
        XCTAssertFalse(PasteClassifier.isLong(log(14) + "\n"), "a closing line break adds no line")
    }

    func testIsLongByCharacters() {
        XCTAssertTrue(PasteClassifier.isLong(String(repeating: "a", count: 2_000)))
        XCTAssertFalse(PasteClassifier.isLong(String(repeating: "a", count: 1_999)))
    }

    func testTextClassifiesAsInsertText() {
        XCTAssertEqual(PasteClassifier.classify(types: [], fileURLs: [], text: log(400)), .insertText)
    }

    func testALinkBesideAPDFPastesAsTheLink() {
        XCTAssertEqual(PasteClassifier.classify(types: [string, pdf], fileURLs: [],
                                                text: "https://example.com/doc"), .insertText)
    }

    func testAnyImageTypeCounts() {
        XCTAssertEqual(PasteClassifier.classify(types: ["com.microsoft.bmp"], fileURLs: [], text: nil), .attachImage)
        XCTAssertEqual(PasteClassifier.classify(types: ["public.jpeg-2000"], fileURLs: [], text: nil), .attachImage)
        XCTAssertFalse(PasteClassifier.isImageType(pdf))
        XCTAssertFalse(PasteClassifier.isImageType(string))
    }
}
