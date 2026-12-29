import Observation

/// The panels of the app's agent browsers, one for each session or chat, so that a
/// panel is as it was when the owner comes back to the page. No host (another app
/// serves the workspace): no panels.
@MainActor
@Observable
final class BrowserPanelCenter {
    var host: BrowserHost? {
        didSet { if host !== oldValue { models = [:] } }
    }

    @ObservationIgnored private var models: [BrowserKey: BrowserPanelModel] = [:]

    init(host: BrowserHost? = nil) { self.host = host }

    /// The panel of `key` if there is one; never makes one, so a reader that only looks leaves no browser behind.
    func existingModel(for key: BrowserKey) -> BrowserPanelModel? { host == nil ? nil : models[key] }

    /// `opening`: how a session's panel opens by itself; nil leaves what the model has.
    /// None for a connect run that is over; the one it had goes with it.
    func model(for key: BrowserKey, opening: (@MainActor () -> BrowserPanelModel.Opening)? = nil) -> BrowserPanelModel? {
        guard let host else { return nil }
        if let run = key.connectRun, host.isConnectRunOver(run) { return nil }
        if let model = models[key] {
            if let opening { model.opening = opening }
            return model
        }
        let model = BrowserPanelModel(key: key, host: host, opening: opening)
        model.onRunOver = { [weak self] in self?.models[key] = nil }
        models[key] = model
        return model
    }
}
