import Foundation

/// What the setup window shows for a step of `LocalModelSetup`: every word and
/// button of it. The view only draws it.
package struct LocalModelSetupScreen: Equatable, Sendable {
    package enum Line: Equatable, Sendable {
        /// `bold`: the part of the text in bold type.
        case text(String, bold: String = "")
        case note(String)
        case warning(String)
        case success(String)
        /// After a spinner.
        case waiting(String, small: Bool = true)
        /// Nil: the size is not known yet.
        case bar(percent: Int?)
        case model(ModelCard)
    }

    package struct ModelCard: Equatable, Sendable {
        package let tag: String
        package let name: String
        package let isRecommended: Bool
        package let isInstalled: Bool
        package let details: [String]
        package let isSelected: Bool
        package let isEnabled: Bool
    }

    package enum Action: Equatable, Sendable {
        /// Close leaves everything as it is; Cancel puts it away.
        case close, cancel
        case openSite, openOllama, useThisMac
        case retry, download, chooseAnotherModel, cancelDownload
    }

    package struct Button: Equatable, Sendable {
        package let title: String
        package let action: Action
        package var isProminent = false
        package var isEnabled = true
    }

    /// Nil for a screen outside the three steps.
    package private(set) var number: Int?
    /// Nil until the first answer: only a spinner.
    package private(set) var title: String?
    package private(set) var lines: [Line] = []
    /// On its own at the left.
    package private(set) var leading: Button?
    package private(set) var buttons: [Button] = []
    /// An answer is awaited: only leaving can be pressed.
    package private(set) var isBusy = false
    /// Escape puts nothing away, whatever the buttons say: Settings goes on
    /// showing what is left. Only a test that runs it cancels.
    package private(set) var escape = Action.close

    package var step: String? { number.map { "Step \($0) of 3" } }
    package static let recommended = "Recommended"
    package static let installed = "Installed"
    /// Only VoiceOver says it: the bar's name.
    package static let download = "Download"

    @MainActor
    package init(_ setup: LocalModelSetup) {
        guard let step = setup.step else { return }
        switch step {
        case .notFound, .notRunning, .didNotStart, .otherComputer, .otherProgram, .noValidAnswer:
            number = 1
            showOllama(step, setup)
        case .choose, .updateOllama, .downloading, .stopped, .offline, .failed, .cancelFailed:
            number = 2
            showModel(step, setup)
        case .testing, .testFailed, .saveFailed, .ready:
            number = 3
            showTest(step, setup)
        case .tooLittleMemory, .forbidden, .settingsUnread:
            showEnd(step, setup)
        }
        guard setup.isLooking || setup.isSaving || setup.isCancelling else { return }
        isBusy = true
        leading?.isEnabled = false
        // A save is not cut off, so there is nothing to cancel then.
        if setup.isSaving { escape = .close }
        let leaving: [Action] = setup.isSaving ? [.close] : [.close, .cancel]
        for index in buttons.indices where !leaving.contains(buttons[index].action) { buttons[index].isEnabled = false }
    }

    private static let cancel = Button(title: LocalOnlyCopy.cancel, action: .cancel)
    private static let close = Button(title: "Close", action: .close, isProminent: true)
    private static let tryAgain = main("Try Again", .retry)
    private static let checkAgain = main("Check Again", .retry)
    private static let openSite = main("Open ollama.com", .openSite)
    private static let anotherModel = Button(title: "Choose Another Model", action: .chooseAnotherModel)
    private static let looking = Line.waiting("Looking for Ollama")

    private static func main(_ title: String, _ action: Action) -> Button {
        Button(title: title, action: action, isProminent: true)
    }

    /// The CLI's reasons come without a full stop, or with one.
    private static func sentence(_ text: String) -> String {
        guard let last = text.last, !".!?".contains(last) else { return text }
        return text + "."
    }

    // MARK: Outside the steps

    @MainActor
    private mutating func showEnd(_ step: LocalModelSetup.Step, _ setup: LocalModelSetup) {
        buttons = [Self.close]
        switch step {
        case .tooLittleMemory:
            let least = setup.list?.models.map(\.minMemoryGB).min() ?? 0
            title = "No tested model fits this Mac"
            lines = [
                .text("The models that passed our tests need \(least) GB of memory or more. This Mac has \(setup.list?.memoryGB ?? 0) GB."),
                .text("You can still add a smaller model in Ollama yourself and choose it under Local model. The ones we tried missed too much.")
            ]
        case .settingsUnread(let text):
            title = LocalOnlyCopy.settingsUnreadTitle
            lines = [.text(Self.sentence(text))]
            buttons = [Self.cancel, Self.checkAgain]
        default:
            title = "Local AI is turned off by your organization"
            lines = [.text("Setup can't go on. Nothing was changed.")]
        }
    }

    // MARK: Step 1

    @MainActor
    private mutating func showOllama(_ step: LocalModelSetup.Step, _ setup: LocalModelSetup) {
        switch step {
        case .notRunning:
            title = "Open Ollama"
            lines = [.text("Ollama is installed on this Mac but isn't running.")]
            var open = Self.main("Open Ollama", .openOllama)
            if setup.isOpeningOllama {
                lines.append(Self.looking)
                open.isEnabled = false
            }
            buttons = [Self.cancel, open]
        case .didNotStart:
            title = "Open Ollama"
            lines = [
                .warning("Ollama didn't start."),
                .text("Open it from your Applications folder. If it shows a message, answer it there."),
                Self.looking
            ]
            buttons = [Self.cancel, Self.tryAgain]
        case .otherComputer:
            let server = setup.list?.server ?? ""
            title = "Use Ollama on this Mac"
            lines = [
                .text("The server address is \(server), which is another computer. Ticked data may only go to a model on this Mac.", bold: server),
                .note("The Ollama provider in AI settings uses the same address and changes with it.")
            ]
            buttons = [Self.cancel, Self.main("Use This Mac", .useThisMac)]
        case .otherProgram(let server):
            title = LocalOnlyCopy.otherProgramTitle
            lines = [.warning(LocalOnlyCopy.otherProgram(at: server)), .text(LocalOnlyCopy.otherProgramFix)]
            buttons = [Self.cancel, Self.checkAgain]
        case .noValidAnswer(let text):
            title = LocalOnlyCopy.otherProgramTitle
            lines = [.warning(Self.sentence(text))]
            buttons = [Self.cancel, Self.checkAgain]
        default:
            title = "Install Ollama"
            lines = [
                .text("Ollama is a free app that runs AI models on this Mac. Download it from its site, install it and open it. "
                    + "Watchtower finds it by itself."),
                Self.looking
            ]
            buttons = [Self.cancel, Self.openSite]
        }
    }

    // MARK: Step 2

    @MainActor
    private mutating func showModel(_ step: LocalModelSetup.Step, _ setup: LocalModelSetup) {
        let name = setup.chosen?.name ?? ""
        leading = Self.anotherModel
        switch step {
        case .updateOllama:
            title = "Update Ollama"
            lines = [
                .text("\(name) needs Ollama \(setup.chosenModel?.minOllama ?? "") or newer. This Mac has \(setup.list?.version ?? "")."),
                .text("Install the new version from the site. Watchtower goes on when it is running."),
                .waiting("Waiting for the new version")
            ]
            buttons = [Self.cancel, Self.openSite]
        case .downloading:
            title = "Downloading \(name)"
            lines = Self.bar(setup.progress) + [.text("You can close this window. The download goes on while Watchtower is open.")]
            leading = Button(title: "Cancel Download", action: .cancelDownload)
            buttons = [Self.close]
        case .stopped:
            title = "Download stopped"
            lines = Self.bar(setup.progress)
                + [.text("The download stopped before it finished. Continue goes on where it was.")]
            buttons = [Self.cancel, Self.main("Continue", .retry)]
        case .offline:
            title = "Download stopped"
            lines = Self.bar(setup.progress) + [.warning("There is no internet connection."), .text("What is already downloaded is kept.")]
            buttons = [Self.cancel, Self.tryAgain]
        case let .failed(text, fromOllama):
            title = "Download failed"
            lines = fromOllama
                ? [.warning("Ollama couldn't download \(name)."), .note("Ollama's message: \(text)")]
                : [.warning(Self.sentence(text))]
            buttons = [Self.cancel, Self.tryAgain]
        case .cancelFailed(let text):
            title = LocalOnlyCopy.cancelFailedTitle
            lines = [.warning(Self.sentence(text))]
            leading = nil
            // Not Cancel: Settings goes on showing it.
            buttons = [Button(title: Self.close.title, action: .close), Self.tryAgain]
        default:
            leading = nil
            showList(setup)
        }
    }

    @MainActor
    private mutating func showList(_ setup: LocalModelSetup) {
        title = LocalOnlyCopy.chooseModel
        guard let list = setup.list else { return }
        lines = list.models.map { model in
            .model(ModelCard(
                tag: model.tag, name: model.name, isRecommended: model.recommended, isInstalled: model.installed,
                details: [
                    model.fitsMemory ? model.line : "Needs more memory than this Mac has.",
                    "\(model.downloadGB) GB download · \(model.minMemoryGB) GB memory or more"
                ],
                isSelected: model.tag == setup.chosen?.tag, isEnabled: model.fitsMemory
            ))
        }
        guard let chosen = setup.chosenModel else {
            buttons = [Self.cancel]
            return
        }
        var start = Self.main(chosen.installed ? "Use This Model" : "Download \(chosen.downloadGB) GB", .download)
        if chosen.installed || chosen.fitsDisk {
            lines.append(.note("This Mac: \(list.memoryGB) GB memory, \(list.freeGB) GB free. "
                + "For another model, add it in Ollama and choose it under Local model."))
            buttons = [Self.cancel, start]
        } else {
            start.isEnabled = false
            lines.append(.warning("\(chosen.name) needs \(chosen.needsFreeGB) GB of free space, and this Mac has \(list.freeGB) GB. "
                + "Free some space, then check again."))
            buttons = [Self.cancel, Button(title: Self.checkAgain.title, action: .retry), start]
        }
    }

    private static func bar(_ progress: LocalModelSetup.Progress?) -> [Line] {
        guard let progress else { return [.bar(percent: nil)] }
        let gigabyte = 1_000_000_000.0
        var text = String(format: "%.1f of %.0f GB", Double(min(progress.done, progress.total)) / gigabyte, Double(progress.total) / gigabyte)
        if let minutes = progress.minutesLeft { text += " · about \(minutes) \(minutes == 1 ? "minute" : "minutes") left" }
        return [.bar(percent: progress.percent), .note(text)]
    }

    // MARK: Step 3

    @MainActor
    private mutating func showTest(_ step: LocalModelSetup.Step, _ setup: LocalModelSetup) {
        let name = setup.chosen?.name ?? ""
        switch step {
        case .testing:
            title = "Testing \(name)"
            lines = [.waiting("Asking the model a short made-up question. The first start can take a few minutes.", small: false)]
            buttons = [Self.cancel]
            escape = .cancel
        case let .testFailed(reason, text):
            buttons = [Self.cancel, Self.tryAgain]
            showFailedTest(reason, text, name)
        case .saveFailed(let text):
            // Use This Mac saves too, in step 1.
            if setup.isServerRefused { number = 1 }
            title = LocalOnlyCopy.notSaved
            lines = text.isEmpty ? [] : [.warning(text)]
            buttons = [Self.cancel, Self.tryAgain]
        default:
            title = "\(name) is ready"
            lines = [
                .success("The model answered and is now your local model."),
                .text("Nothing else changes until you turn on \(LocalOnlyCopy.mainSwitch) and tick what stays here.", bold: LocalOnlyCopy.mainSwitch),
                .note(LocalOnlyCopy.cacheNote)
            ]
            buttons = [Self.main("Done", .close)]
        }
    }

    private mutating func showFailedTest(_ reason: LocalModelSetup.TestReason, _ text: String, _ name: String) {
        title = "\(name) doesn't work yet"
        leading = Self.anotherModel
        switch reason {
        case .onBattery:
            title = "Connect this Mac to power"
            leading = nil
            lines = [.text("Watchtower is set not to use the local model on battery power, so the test waits. Connect power, then try again.")]
        case .busy:
            title = LocalOnlyCopy.testBusyTitle
            leading = nil
            lines = [.text(LocalOnlyCopy.testBusy)]
        case .lockFile:
            title = LocalOnlyCopy.testBusyTitle
            leading = nil
            lines = [.warning(Self.sentence(text))]
        case .contextTooSmall:
            lines = [
                .warning(Self.sentence(text)),
                .text("In Ollama's settings, move the context length to 32k or more, then try again.")
            ]
        case .timedOut:
            lines = [
                .warning("The model didn't answer in time."),
                .text("Quit apps that use a lot of memory and try again, or choose another model. Your settings were not changed.")
            ]
        case .other:
            lines = [.warning(Self.sentence(text))]
        }
    }
}

extension LocalModelSetup.Row {
    package var text: String {
        switch self {
        case .downloading(let percent): "Downloading · \(percent)%"
        case .stopped: "Download stopped"
        case .failed: "Download failed"
        case .cancelFailed: LocalOnlyCopy.cancelFailedRow
        case .testing: "Testing…"
        case .testFailed: "Test failed"
        case .saveFailed: LocalOnlyCopy.notSaved
        }
    }

    package var isWorking: Bool {
        switch self {
        case .downloading, .testing: true
        default: false
        }
    }
}
