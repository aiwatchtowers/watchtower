import Foundation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Every word and button of the setup window, compared with
/// `docs/design/mockups/local-llm-setup/index.html`: its groups `ollama`,
/// `models` and `download`, then the states it does not have.
@MainActor
final class LocalModelSetupScreenTests: XCTestCase {
    private typealias State = LocalModelSetupStage.State

    /// A screen as plain lines: "!" warning, "+" success, "-" small, "~" after
    /// a spinner ("~~" in full size), "*" bold part; the foot's prominent button in [[ ]], a
    /// disabled one with "off".
    private func plain(_ screen: LocalModelSetupScreen) -> [String] {
        var out: [String] = []
        if let number = screen.number { out.append("Step \(number) of 3") }
        if let title = screen.title { out.append("# " + title) }
        out += screen.lines.map { line in
            switch line {
            case let .text(text, bold): bold.isEmpty ? text : "\(text) *\(bold)*"
            case .note(let text): "- " + text
            case .warning(let text): "! " + text
            case .success(let text): "+ " + text
            case let .waiting(text, small): (small ? "~ " : "~~ ") + text
            case .bar(let percent): "bar " + (percent.map(String.init) ?? "?")
            case .model(let card):
                "(\(card.isSelected ? "x" : " ")) \(card.name)\(card.isRecommended ? " <Recommended>" : "")\(card.isInstalled ? " <Installed>" : "")"
                    + "\(card.isEnabled ? "" : " off") | " + card.details.joined(separator: " | ")
            }
        }
        let foot = ([screen.leading].compactMap { $0 }.map { "left " + plain($0) }) + screen.buttons.map(plain)
        return out + [foot.joined(separator: " ")] + (screen.isBusy ? ["busy"] : [])
    }

    private func plain(_ button: LocalModelSetupScreen.Button) -> String {
        (button.isProminent ? "[[\(button.title)]]" : "[\(button.title)]") + (button.isEnabled ? "" : " off")
    }

    private func check(_ expected: [(State, [String])], line: UInt = #line) async {
        for (state, lines) in expected {
            let stage = LocalModelSetupStage()
            await stage.reach(state)
            XCTAssertEqual(plain(LocalModelSetupScreen(stage.setup)), lines, state.rawValue, line: line)
            stage.end()
        }
    }

    private static let muse = "Muse Glimmer 1.5"
    private static let looking = "~ Looking for Ollama"
    private static let museLines = " | The most accurate in our tests. Slower. | 19 GB download · 64 GB memory or more"
    private static let qwenCard = "( ) Qwen 4 35B | The fastest in our tests. Sometimes puts Chinese characters into answers. "
        + "| 36 GB download · 64 GB memory or more"
    private static func mac(_ memory: Int, _ free: Int) -> String {
        "- This Mac: \(memory) GB memory, \(free) GB free. For another model, add it in Ollama and choose it under Local model."
    }

    func testSheetTextsOllama() async {
        let looking = Self.looking
        await check([
            (.notFound, ["Step 1 of 3", "# Install Ollama",
                         "Ollama is a free app that runs AI models on this Mac. Download it from its site, install it and open it. "
                            + "Watchtower finds it by itself.",
                         looking, "[Cancel] [[Open ollama.com]]"]),
            (.notRunning, ["Step 1 of 3", "# Open Ollama", "Ollama is installed on this Mac but isn't running.", "[Cancel] [[Open Ollama]]"]),
            (.didNotStart, ["Step 1 of 3", "# Open Ollama", "! Ollama didn't start.",
                            "Open it from your Applications folder. If it shows a message, answer it there.", looking,
                            "[Cancel] [[Try Again]]"]),
            (.otherComputer, ["Step 1 of 3", "# Use Ollama on this Mac",
                              "The server address is http://192.0.2.10:11434, which is another computer. "
                                + "Ticked data may only go to a model on this Mac. *http://192.0.2.10:11434*",
                              "- The Ollama provider in AI settings uses the same address and changes with it.",
                              "[Cancel] [[Use This Mac]]"]),
            (.otherProgram, ["Step 1 of 3", "# Ollama doesn't answer", "! Another program answers at http://127.0.0.1:11434.",
                             "Quit that program, or enter Ollama's address under Local server.", "[Cancel] [[Check Again]]"]),
            (.serverSlow, ["Step 1 of 3", "# Ollama doesn't answer", "! Local server is slow to answer.", "[Cancel] [[Check Again]]"]),
            (.serverInvalid, ["Step 1 of 3", "# Ollama doesn't answer", "! Local server gives no valid answer.", "[Cancel] [[Check Again]]"]),
            (.forbidden, ["# Local AI is turned off by your organization", "Setup can't go on. Nothing was changed.", "[[Close]]"])
        ])
    }

    func testSheetTextsModels() async {
        let head = ["Step 2 of 3", "# Choose a model"]
        let muse = "(x) Muse Glimmer 1.5 <Recommended>" + Self.museLines
        await check([
            (.choose, head + [muse, Self.qwenCard, Self.mac(64, 412), "[Cancel] [[Download 19 GB]]"]),
            (.oneFits, head + [
                muse, "( ) Qwen 4 35B off | Needs more memory than this Mac has. | 36 GB download · 128 GB memory or more",
                Self.mac(64, 180), "[Cancel] [[Download 19 GB]]"
            ]),
            (.tooLittleMemory, [
                "# No tested model fits this Mac", "The models that passed our tests need 64 GB of memory or more. This Mac has 32 GB.",
                "You can still add a smaller model in Ollama yourself and choose it under Local model. The ones we tried missed too much.",
                "[[Close]]"
            ]),
            (.littleDisk, head + [
                muse, Self.qwenCard,
                "! Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 12 GB. Free some space, then check again.",
                "[Cancel] [Check Again] [[Download 19 GB]] off"
            ]),
            (.installed, head + [
                "(x) Muse Glimmer 1.5 <Recommended> <Installed>" + Self.museLines, Self.qwenCard, Self.mac(64, 393), "[Cancel] [[Use This Model]]"
            ]),
            (.updateOllama, [
                "Step 2 of 3", "# Update Ollama", "Muse Glimmer 1.5 needs Ollama 0.40.25 or newer. This Mac has 0.40.10.",
                "Install the new version from the site. Watchtower goes on when it is running.", "~ Waiting for the new version",
                "left [Choose Another Model] [Cancel] [[Open ollama.com]]"
            ])
        ])
    }

    func testSheetTextsDownload() async {
        let another = "left [Choose Another Model] [Cancel] "
        let size = "- 8.2 of 19 GB"
        await check([
            (.downloading, ["Step 2 of 3", "# Downloading \(Self.muse)", "bar 43", size + " · about 6 minutes left",
                            "You can close this window. The download goes on while Watchtower is open.", "left [Cancel Download] [[Close]]"]),
            (.stopped, ["Step 2 of 3", "# Download stopped", "bar 43", size,
                        "The download stopped before it finished. Continue goes on where it was.",
                        another + "[[Continue]]"]),
            (.offline, ["Step 2 of 3", "# Download stopped", "bar 43", size, "! There is no internet connection.",
                        "What is already downloaded is kept.", another + "[[Try Again]]"]),
            (.failed, ["Step 2 of 3", "# Download failed", "! Ollama couldn't download Muse Glimmer 1.5.",
                       "- Ollama's message: write error: no space left on device", another + "[[Try Again]]"])
        ])
    }

    func testSheetTextsTest() async {
        let another = "left [Choose Another Model] [Cancel] "
        let notYet = ["Step 3 of 3", "# Muse Glimmer 1.5 doesn't work yet"]
        await check([
            (.testing, ["Step 3 of 3", "# Testing \(Self.muse)",
                        "~~ Asking the model a short made-up question. The first start can take a few minutes.", "[Cancel]"]),
            (.timedOut, notYet + ["! The model didn't answer in time.",
                                  "Quit apps that use a lot of memory and try again, or choose another model. Your settings were not changed.",
                                  another + "[[Try Again]]"]),
            (.onBattery, ["Step 3 of 3", "# Connect this Mac to power",
                          "Watchtower is set not to use the local model on battery power, so the test waits. Connect power, then try again.",
                          "[Cancel] [[Try Again]]"]),
            (.contextTooSmall, notYet + ["! Local model's context is too small.",
                                         "In Ollama's settings, move the context length to 32k or more, then try again.", another + "[[Try Again]]"]),
            (.testFailed, notYet + ["! Local server isn't running.", another + "[[Try Again]]"]),
            (.saveFailed, ["Step 3 of 3", "# Couldn't save this setting.", "! " + LocalModelSetupStage.changed, "[Cancel] [[Try Again]]"]),
            (.ready, ["Step 3 of 3", "# Muse Glimmer 1.5 is ready", "+ The model answered and is now your local model.",
                      "Nothing else changes until you turn on Process selected data on this Mac only and tick what stays here. "
                        + "*Process selected data on this Mac only*",
                      "- Ollama may keep working data from the texts it processes in its own cache on this Mac, usually for 24 hours. "
                        + "To turn that off, set OLLAMA_KV_CACHE_DISK_SIZE=0 before Ollama starts.",
                      "[[Done]]"])
        ])
    }

    func testSheetTextsTheMockupLacks() async {
        await check([
            (.first, [""]),
            (.settingsUnread, ["# Setup can't go on", "Watchtower's settings can't be read. Open config.yaml and correct it.",
                               "[Cancel] [[Check Again]]"]),
            (.busy, ["Step 3 of 3", "# The model wasn't tested", "The local model is busy with other work. Try again in a few minutes.",
                     "[Cancel] [[Try Again]]"]),
            (.lockFile, ["Step 3 of 3", "# The model wasn't tested", "! Watchtower can't open the local model's lock file.",
                         "[Cancel] [[Try Again]]"]),
            (.cancelFailed, ["Step 2 of 3", "# The download may still be running", "! The download couldn't be cancelled.",
                             "[Close] [[Try Again]]"]),
            (.failedOwnWords, ["Step 2 of 3", "# Download failed", "! The download isn't moving.",
                               "left [Choose Another Model] [Cancel] [[Try Again]]"]),
            (.lastMinute, ["Step 2 of 3", "# Downloading \(Self.muse)", "bar 99", "- 18.9 of 19 GB · about 1 minute left",
                           "You can close this window. The download goes on while Watchtower is open.", "left [Cancel Download] [[Close]]"]),
            (.saveFailedNoReason, ["Step 3 of 3", "# Couldn't save this setting.", "[Cancel] [[Try Again]]"]),
            (.serverNotSaved, ["Step 1 of 3", "# Couldn't save this setting.", "! " + LocalModelSetupStage.changed, "[Cancel] [[Try Again]]"])
        ])
    }

    /// A save is not cut off, so Cancel could not keep its word.
    func testCancelIsOffWhileSaving() async {
        await check([
            (.saving, ["Step 3 of 3", "# Testing \(Self.muse)",
                       "~~ Asking the model a short made-up question. The first start can take a few minutes.", "[Cancel] off", "busy"])
        ])
    }

    /// While an answer is awaited only leaving can be pressed.
    func testAButtonIsPressedOnce() async {
        await check([
            (.opening, ["Step 1 of 3", "# Open Ollama", "Ollama is installed on this Mac but isn't running.", Self.looking,
                        "[Cancel] [[Open Ollama]] off"]),
            (.checkingAgain, ["Step 1 of 3", "# Ollama doesn't answer", "! Local server is slow to answer.", "[Cancel] [[Check Again]] off", "busy"]),
            (.sizeUnknown, ["Step 2 of 3", "# Downloading \(Self.muse)", "bar ?",
                            "You can close this window. The download goes on while Watchtower is open.", "left [Cancel Download] [[Close]]"]),
            (.cancelling, ["Step 2 of 3", "# Downloading \(Self.muse)", "bar 43", "- 8.2 of 19 GB · about 6 minutes left",
                           "You can close this window. The download goes on while Watchtower is open.",
                           "left [Cancel Download] off [[Close]]", "busy"])
        ])
    }

    /// Escape puts nothing away: it only ends a test that runs.
    func testEscapeOnlyClosesExceptOnATest() async {
        for state in State.allCases {
            let stage = LocalModelSetupStage()
            await stage.reach(state)
            let screen = LocalModelSetupScreen(stage.setup)
            XCTAssertEqual(screen.escape, state == .testing ? .cancel : .close, state.rawValue)
            let leaves = screen.buttons.filter { $0.action == .cancel || $0.action == .close }
            XCTAssertEqual(leaves.count, state == .first ? 0 : 1, state.rawValue)
            XCTAssertLessThanOrEqual(screen.buttons.filter(\.isProminent).count, 1, state.rawValue)
            stage.end()
        }
    }

    func testRowTexts() {
        let rows: [LocalModelSetup.Row] = [
            .downloading(percent: 43), .stopped, .failed, .testing, .testFailed, .saveFailed, .cancelFailed
        ]
        XCTAssertEqual(rows.map(\.text), [
            "Downloading · 43%", "Download stopped", "Download failed", "Testing…", "Test failed", "Couldn't save this setting.",
            "Download not cancelled"
        ])
        XCTAssertEqual(rows.map(\.isWorking), [true, false, false, true, false, false, false])
    }
}
