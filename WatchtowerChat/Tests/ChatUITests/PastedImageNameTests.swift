import Foundation
import XCTest
@testable import ChatUI

/// A pasted image's file name comes from its magic bytes (phone images spec §2).
final class PastedImageNameTests: XCTestCase {
    func testNamesFollowTheMagicBytes() {
        let cases: [(Data, String)] = [
            (Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0, 0]), "Pasted image.png"),
            (Data([0xFF, 0xD8, 0xFF, 0xE0, 0, 0]), "Pasted image.jpg"),
            (Data("GIF89a\0\0".utf8), "Pasted image.gif"),
            (Data("RIFF\0\0\0\0WEBPVP8 ".utf8), "Pasted image.webp"),
            (Data([0, 0, 0, 0x18]) + Data("ftypheic\0\0\0\0".utf8), "Pasted image.heic")
        ]
        for (data, name) in cases {
            XCTAssertEqual(PastedImageName.for(data), name)
        }
    }

    func testUnknownBytesArePNG() {
        XCTAssertEqual(PastedImageName.for(Data("hello".utf8)), "Pasted image.png")
        XCTAssertEqual(PastedImageName.for(Data()), "Pasted image.png")
    }
}
