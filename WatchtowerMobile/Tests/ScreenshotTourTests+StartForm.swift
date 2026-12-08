import SwiftUI
import UIKit
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// The #2683 start form frames of the tour (mockup `docs/design/mockups/automation-start-form`, "iPhone — sheet"): the
/// sheet from the workbench's Automations and from an Inbox card's Run Now, with a field refused before send, and
/// with remembered values that fit (the prefill rule).
extension ScreenshotTourTests {
    /// `SHOTS_ONLY=start-form` runs `testTheStartFormShots` alone.
    static let onlyStartForm = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "start-form"

    /// The mockup's form: a required select, a note, a toggle and a bounded number.
    static let startFormFields = [
        StartFormField(key: "project", label: "Project", type: .select, options: ["ACME", "OPS"], defaultValue: .string("ACME"), required: true),
        StartFormField(key: "note", label: "Note", type: .textarea),
        StartFormField(key: "dry", label: "Only draft, do not send", type: .toggle, defaultValue: .bool(true)),
        StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90)
    ]

    func testTheStartFormShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"], Self.onlyStartForm else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=start-form")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, _) = try makeDemoRoot()
        let host = ScreenshotHost(directory: dir, env: root.env, linking: root.linking)

        let workbench = StartFormSheetModel(name: "Weekly project report", fields: Self.startFormFields)
        workbench.setText("Focus on the release blockers", for: "note")

        let inbox = StartFormSheetModel(name: "Weekly mail roundup", fields: [
            StartFormField(key: "folder", label: "Folder", type: .select, options: ["Inbox", "Team"], required: true),
            StartFormField(key: "limit", label: "Messages", type: .number, defaultValue: .number(20), min: 1, max: 200)
        ])

        let error = StartFormSheetModel(name: "Weekly project report", fields: Self.startFormFields)
        error.setNumberText("120", for: "days")

        let remembered: [String: StartFormValue] = ["project": .string("OPS"), "note": .string("Only the API"), "dry": .bool(false),
                                                    "days": .number(30), "gone": .string("dropped")]
        let prefilled = StartFormSheetModel(name: "Weekly project report", fields: Self.startFormFields,
                                            initial: StartFormPrefill.values(schema: Self.startFormFields, from: remembered))

        let frames: [(String, StartFormSheetModel)] = [
            ("start-form-workbench", workbench), ("start-form-inbox", inbox), ("start-form-error", error), ("start-form-prefilled", prefilled)
        ]
        for (name, model) in frames {
            try await host.capture(name, Color(.systemGroupedBackground).ignoresSafeArea().sheet(isPresented: .constant(true)) {
                StartFormSheet(model: model, host: .mac) { _ in }
            }, settle: .milliseconds(1_500))
        }
        let written = try FileManager.default.contentsOfDirectory(atPath: path).filter { $0.hasPrefix("start-form-") }
        XCTAssertEqual(written.count, 2 * frames.count)
    }
}
