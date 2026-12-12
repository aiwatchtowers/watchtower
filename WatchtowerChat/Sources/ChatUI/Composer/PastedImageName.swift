import ChatWire
import Foundation

/// The file name a pasted image gets, by its magic bytes: "Pasted image.png" / ".jpg" / ".gif" / ".webp" / ".heic";
/// anything else is named a PNG.
public enum PastedImageName {
    public static func `for`(_ data: Data) -> String {
        let head = [UInt8](data.prefix(16))
        if head.count >= 12, Array(head[4..<8]) == Array("ftyp".utf8),
           ["heic", "heix", "hevc", "hevx", "mif1", "msf1"].contains(String(bytes: head[8..<12], encoding: .ascii) ?? "") {
            return "Pasted image.heic"
        }
        guard case let .image(mime)? = ChatAttachmentLimits.classify(head: Data(head), fileName: "")?.0 else {
            return "Pasted image.png"
        }
        return "Pasted image." + ChatAttachmentLimits.Kind.image(mime: mime).fileExtension(fallbackName: "")
    }
}
