import AppKit

/// Paints the frames a screenshot must not show grey, before the picture leaves the app.
enum BrowserScreenshotMask {
    /// What stands in a frame's place.
    static let grey = CGColor(srgbRed: 0.5, green: 0.5, blue: 0.5, alpha: 1)

    /// `frames` in the points of `viewport`, top left first; each grows to whole pixels
    /// of the picture. Nil when the picture or a rectangle cannot be read: then no
    /// picture goes out.
    static func paint(_ image: NSImage, frames: [CGRect], viewport: CGSize) -> NSImage? {
        guard viewport.width > 0, viewport.height > 0, viewport.width.isFinite, viewport.height.isFinite,
              let picture = image.cgImage(forProposedRect: nil, context: nil, hints: nil),
              let space = CGColorSpace(name: CGColorSpace.sRGB),
              let context = CGContext(
                  data: nil, width: picture.width, height: picture.height, bitsPerComponent: 8, bytesPerRow: 0, space: space,
                  bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
              ) else { return nil }
        let (width, height) = (CGFloat(picture.width), CGFloat(picture.height))
        let whole = CGRect(x: 0, y: 0, width: width, height: height)
        context.draw(picture, in: whole)
        context.setFillColor(grey)
        let (scaleX, scaleY) = (width / viewport.width, height / viewport.height)
        for frame in frames {
            guard [frame.minX, frame.minY, frame.maxX, frame.maxY].allSatisfy(\.isFinite) else { return nil }
            let left = (frame.minX * scaleX).rounded(.down)
            let right = (frame.maxX * scaleX).rounded(.up)
            let top = (frame.minY * scaleY).rounded(.down)
            let bottom = (frame.maxY * scaleY).rounded(.up)
            // The context counts from the bottom.
            let rect = CGRect(x: left, y: height - bottom, width: right - left, height: bottom - top).intersection(whole)
            if !rect.isNull { context.fill(rect) }
        }
        guard let painted = context.makeImage() else { return nil }
        return NSImage(cgImage: painted, size: image.size)
    }
}
