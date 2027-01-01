import Foundation
import WatchtowerKit
import WatchtowerSync

/// The start sheet's editable fields. The brief is the target's work-on
/// prompt; it goes on the wire only from a phone allowed to type, and only
/// when edited (an unedited, possibly clipped prompt would replace the
/// Mac's full one).
///
/// Without a target (#1189) the brief is the owner's task description: it
/// starts empty and always goes on the wire. Images go with either start,
/// from a phone allowed to type.
struct StartSessionDraft: Equatable {
    static let briefLimit = 4_000

    var targetID: Int64?
    /// "No target — describe the task".
    private(set) var isUntargeted = false
    /// The work-on prompt the brief was filled from.
    private(set) var prefill = ""
    var brief = "" {
        didSet {
            if brief.count > Self.briefLimit { brief = String(brief.prefix(Self.briefLimit)) }
        }
    }
    /// "Bring the window forward on the Mac": off.
    var bringForward = false
    /// "Plan first, then ask me": on.
    var planFirst = true

    /// `untargeted`: a start with no target (the Workbench header's New
    /// session opens on it, as New Session on the Mac).
    init(target: WorkbenchTarget?, untargeted: Bool = false) {
        targetID = target?.id
        prefill = target?.workOnPrompt ?? ""
        brief = prefill
        isUntargeted = target == nil && untargeted
    }

    /// A newly picked target: the brief is its work-on prompt again.
    mutating func pick(_ target: WorkbenchTarget) {
        isUntargeted = false
        targetID = target.id
        prefill = target.workOnPrompt
        brief = prefill
    }

    /// "No target": the brief becomes the task, kept when it was already one.
    mutating func pickUntargeted() {
        guard !isUntargeted else { return }
        isUntargeted = true
        targetID = nil
        prefill = ""
        brief = ""
    }

    /// Neither a target nor "No target".
    mutating func clearPick() {
        isUntargeted = false
        targetID = nil
        prefill = ""
        brief = ""
    }

    /// A task description that can be sent (not just whitespace).
    var hasTask: Bool {
        !brief.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// `uploadIDs`: the sheet's images on the hub.
    func params(
        workbenchID: Int64, mode: SessionStartParams.Mode, grant: StartGrant, uploadIDs: [String] = []
    ) -> SessionStartParams {
        let edited = brief.trimmingCharacters(in: .whitespacesAndNewlines)
        let sendsBrief = isUntargeted || (grant.typingAllowed && !edited.isEmpty && brief != prefill)
        return SessionStartParams(
            workbenchID: workbenchID, mode: mode, planFirst: planFirst, bringForward: bringForward,
            brief: sendsBrief ? brief : nil,
            uploadIDs: grant.typingAllowed && !uploadIDs.isEmpty ? uploadIDs : nil,
            early: true
        )
    }
}

/// The start sheet (spec §6.5, §13 B6) for one workbench: the target (fixed
/// from a target's detail, picked from the Workbench header), the agent,
/// the brief, the two toggles, an existing session's Open it / Start a new
/// one, and the start's progress once one was sent.
struct StartSessionFormModel {
    struct TargetOption: Equatable, Identifiable {
        let id: Int64
        let label: String
    }

    /// A session already on the target: "Open it" opens a live one on the
    /// phone and resumes a stopped one on the Mac.
    struct ExistingSession: Equatable {
        let id: Int64
        let title: String
        let caption: String
        let isLive: Bool
    }

    let workbenchID: Int64
    let workbenchName: String
    let target: WorkbenchTarget?
    /// A start with no target (#1189).
    let isUntargeted: Bool
    /// "#415 Archive Closed Targets Now".
    let targetLabel: String?
    /// The picked target's intent, shown read-only under it (#1790); nil
    /// when it has none. The agent reads it from the target itself, so it
    /// never goes on the wire as the brief.
    let targetIntent: String?
    /// The live targets the header's New session can start, in board order.
    let targetOptions: [TargetOption]
    /// The agent Start runs (`SessionStartText.agentName`).
    let agent: String
    let grant: StartGrant
    /// The line under a target's brief: why it cannot be edited here, that
    /// an edit replaces the Mac's full prompt, or that Start needs no typing.
    let briefCaption: String?
    let existing: ExistingSession?
    let progress: StartProgressModel?
    /// Start (and Open it) can send: every image is on the hub, and a start without a target has its task
    /// (text or images) and the typing grant.
    let canStart: Bool
    /// Try again can send. The refused row carries its own params, so the task text never gates it;
    /// a target's start needs the live target, a start without one the typing grant (the hub
    /// refuses it otherwise) (#2550).
    let canRetry: Bool
    /// Start a new one is on: it starts when the draft allows, and an untargeted start with no task
    /// yet returns to the form instead.
    let canStartAnother: Bool
    /// Why starting is off: the phone's own toggle, then the Mac's grant,
    /// then a missing target (or task); nil when it is on.
    let startCaption: String?
    /// "Bring the window forward on the Mac" for a Mac tower; nil for a server, which has no window (#1783).
    let bringForwardTitle: String?
    /// Why Watchman cannot be chosen (#3675); nil when it can.
    let watchmanBlock: WatchmanStartBlock?
    /// Who the form starts the session for: the owner, unless Watchman is picked and can be.
    let runner: SessionRunner

    /// What the start is on; nil while neither a target nor "No target" is
    /// picked.
    var subject: StartSubject? {
        if isUntargeted { return .untargeted(workbenchID: workbenchID) }
        return target.map { .target($0.id) }
    }

    /// `untargetedTask`: the task of a start with no target; nil for a
    /// target's start. `hasImages`, `imagesUploaded`: the sheet's images;
    /// `loadingPhotos`: picked photos not staged yet, so Start waits for them.
    /// Neither holds a phone not allowed to type (its images are not sent).
    init?(
        workbenchID: Int64,
        targetID: Int64?,
        untargetedTask: String? = nil,
        hasImages: Bool = false,
        imagesUploaded: Bool = true,
        loadingPhotos: Bool = false,
        snapshot: WorkbenchReplicaSnapshot,
        grant: DeviceGrant?,
        attempt: StartAttempt?,
        inFlight: Set<String>,
        now: Date,
        startsTurnedOn: Bool = true,
        runner: SessionRunner = .me
    ) {
        guard let workbench = snapshot.workbench(workbenchID) else { return nil }
        self.workbenchID = workbenchID
        workbenchName = workbench.name
        agent = SessionStartText.agentName(workbench)
        let isUntargeted = untargetedTask != nil
        self.isUntargeted = isUntargeted
        let target = isUntargeted ? nil : targetID.flatMap { id in snapshot.targets.first { $0.id == id && $0.workbenchID == workbenchID } }
        self.target = target
        targetLabel = target.map { "#\($0.id) \($0.text)" }
        targetIntent = target.map { $0.intent.trimmingCharacters(in: .whitespacesAndNewlines) }.flatMap { $0.isEmpty ? nil : $0 }
        targetOptions = NewBoardTargetDraft.parentOptions(workbenchID: workbenchID, snapshot: snapshot)
            .map { TargetOption(id: $0.id, label: $0.label) }
        let block = WatchmanStartBlock.of(targetID: target?.id, snapshot: snapshot, grant: grant, startsTurnedOn: startsTurnedOn)
        watchmanBlock = block
        self.runner = block == nil ? runner : .me
        let host = TowerHost(snapshot.heartbeat, device: grant?.deviceID)
        let grantProblem = grant == nil ? snapshot.grantProblem : nil
        let grant = StartGrant(grant)
        self.grant = grant
        if !grant.typingAllowed {
            briefCaption = SessionStartText.briefReadOnly
        } else {
            briefCaption = target.map { $0.workOnPromptClipped == true ? SessionStartText.clippedBrief : SessionStartText.briefReady }
        }
        // The session Watchman has shows on its own panel.
        existing = block?.workingSession != nil ? nil : target.flatMap { Self.existingSession(of: $0, in: snapshot, now: now) }
        let subject: StartSubject? = isUntargeted ? .untargeted(workbenchID: workbenchID) : target.map { .target($0.id) }
        progress = subject.flatMap { StartProgressModel.of($0, attempt: attempt, snapshot: snapshot, now: now) }
        let sending = subject.map { inFlight.contains(SessionStarter.startKey($0)) } ?? false
        let hasTask = hasImages || untargetedTask.map { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty } ?? false
        let ready = isUntargeted ? hasTask && grant.typingAllowed : target.map { !$0.archived } == true
        let mayStart = startsTurnedOn && grant.startSessionsAllowed && !sending
        canStart = ready && mayStart && ((imagesUploaded && !loadingPhotos) || !grant.typingAllowed)
        canRetry = mayStart && (isUntargeted ? grant.typingAllowed : ready)
        canStartAnother = canStart || (isUntargeted && canRetry)
        bringForwardTitle = host.bringForwardTitle
        startCaption = if !startsTurnedOn {
            SessionStartText.turnedOff
        } else if !grant.startSessionsAllowed {
            grantProblem.map { $0.text(snapshot.heartbeat?.macName ?? "") } ?? SessionStartText.notAllowed(host)
        } else if isUntargeted, !hasTask {
            SessionStartText.describeTask
        } else if !isUntargeted, target == nil {
            SessionStartText.chooseTarget
        } else {
            nil
        }
    }

    /// The target's session: a live one first, then the latest active.
    static func existingSession(of target: WorkbenchTarget, in snapshot: WorkbenchReplicaSnapshot, now: Date) -> ExistingSession? {
        let ids = Set(target.sessionIDs)
        let sessions = snapshot.sessions.filter { $0.workbenchID == target.workbenchID && ($0.targetID == target.id || ids.contains($0.id)) }
        let pick = sessions.max { lhs, rhs in
            lhs.live != rhs.live ? !lhs.live : lhs.lastActiveAt < rhs.lastActiveAt
        }
        return pick.map { session in
            ExistingSession(
                id: session.id, title: session.title, caption: SessionRowModel(session, now: now).caption, isLive: session.live
            )
        }
    }

    /// What "Open it" does.
    enum OpenIt: Equatable {
        /// The session runs: its detail opens on the phone, nothing is sent.
        case show(sessionID: Int64)
        /// It does not: `open_existing` resumes it on the Mac.
        case resume
    }

    var openIt: OpenIt? {
        existing.map { $0.isLive ? .show(sessionID: $0.id) : .resume }
    }

    /// "#415 · Acme" above the progress.
    var progressHeader: String {
        [target.map { "#\($0.id)" }, workbenchName].compactMap { $0 }.joined(separator: " · ")
    }

    var toneUses: [ToneUse] {
        progress?.toneUses ?? []
    }
}
