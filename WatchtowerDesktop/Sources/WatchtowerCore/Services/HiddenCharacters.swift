import Foundation

/// Text an agent wrote, as the owner must see it before a yes: a browser script, a stopped command and its question.
package enum HiddenCharacters {
    /// The text with every character that hides itself or turns the text around
    /// shown by its number, `\u{202E}`; newlines and tabs stay, a Windows line end is a
    /// newline. Backslashes stay as written, but for a run of them right before `u{` or
    /// before a number: that run is doubled, so no text of it passes for a
    /// number. An odd count of backslashes before `u{` is then always a number.
    package static func visible(_ text: String) -> String {
        let scalars = Array(text.unicodeScalars)
        /// Whether the scalar at `index` is shown by its number.
        func isNumbered(_ index: Int) -> Bool {
            let scalar = scalars[index]
            if scalar == "\r" { return !(index + 1 < scalars.count && scalars[index + 1] == "\n") }
            return scalar != "\n" && scalar != "\t" && isHidden(scalar)
        }
        var shown = ""
        shown.unicodeScalars.reserveCapacity(scalars.count)
        var index = 0
        while index < scalars.count {
            let scalar = scalars[index]
            if scalar == "\\" {
                var end = index
                while end < scalars.count, scalars[end] == "\\" { end += 1 }
                let looksLikeANumber = end < scalars.count
                    && (isNumbered(end) || (scalars[end] == "u" && end + 1 < scalars.count && scalars[end + 1] == "{"))
                shown += String(repeating: "\\", count: (end - index) * (looksLikeANumber ? 2 : 1))
                index = end
                continue
            }
            if !isNumbered(index) {
                // A `\r` before `\n` goes: the `\n` makes the line end.
                if scalar != "\r" { shown.unicodeScalars.append(scalar) }
            } else {
                let hex = String(scalar.value, radix: 16, uppercase: true)
                shown += "\\u{" + String(repeating: "0", count: max(0, 4 - hex.count)) + hex + "}"
            }
            index += 1
        }
        return shown
    }

    private static func isHidden(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .control, .format, .lineSeparator, .paragraphSeparator, .privateUse, .surrogate, .unassigned: return true
        default: break
        }
        switch scalar.value {
        // Blank letters: Hangul fillers and the braille blank.
        case 0x115F, 0x1160, 0x3164, 0xFFA0, 0x2800: return true
        // The combining grapheme joiner, variation selectors and tags.
        case 0x034F, 0xFE00...0xFE0F, 0xE0100...0xE01EF, 0xE0000...0xE007F: return true
        default: return false
        }
    }
}
