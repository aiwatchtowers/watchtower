// swift-tools-version:5.10
// Throwaway spike (board #3216): a WKWebView driven over stdin/stdout JSON lines.
import PackageDescription

let package = Package(
    name: "WKSpike",
    platforms: [.macOS(.v14)],
    targets: [.executableTarget(name: "WKSpike", path: "Sources")]
)
