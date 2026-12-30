import SwiftUI
import WatchtowerDesign
import WatchtowerInterface

/// Where a line's button goes on the phone (short brief design, "Buttons").
enum InboxBriefDestination: Equatable {
    /// The reply sheet on the message's row of `cardID`.
    case reply(cardID: String, row: InboxRefRowModel)
    /// The message's or the thread's own screen: its row on `cardID`.
    case row(cardID: String, key: String)
    /// The ticket's page in the browser.
    case link(URL)
    /// The meeting's screen.
    case event(String)
    /// The Workbench tab with this workbench.
    case workbench(Int64)
    /// A personal target: its text and due date in place (D83), closed by the same button.
    case details

    /// Goes there. `toggle`: opens or closes the line in place.
    @MainActor
    func open(center: InboxCenter, navigation: AppNavigation, sheetTab: AppTab, openURL: (URL) -> Void, toggle: () -> Void) {
        switch self {
        case let .reply(cardID, row):
            navigation.present(.reply(ReplyRequest(center: center, cardID: cardID, row: row)), in: sheetTab)
        case let .row(cardID, key):
            navigation.inboxPath.append(InboxRoute.row(cardID: cardID, row: key))
        case let .link(url):
            openURL(url)
        case let .event(id):
            navigation.inboxPath.append(CalendarRoute.event(id))
        case let .workbench(id):
            navigation.showSessions(workbenchID: id)
        case .details:
            toggle()
        }
    }
}

/// The records this phone holds, which a line's button may open: the Inbox feed's rows without the ones closed here
/// (`hidden`), the calendar's events and the hub's workbenches.
struct InboxBriefRecords {
    var cards: [InboxCard]
    var hidden = InboxHiddenRows()
    var grants: Grants
    var holdsEvent: (String) -> Bool
    var holdsWorkbench: (Int64) -> Bool

    enum Row {
        case found(cardID: String, InboxRefRowModel)
        /// Answered here, or closed in this feed: gone from every list of the phone.
        case closed
        case missing
    }

    /// The open row of a message or a thread. A message may be on two cards: one that can be answered wins.
    func row(_ kind: RefKind, id: String) -> Row {
        var known = false
        var found: (cardID: String, row: InboxRefRowModel)?
        for card in cards {
            for facts in card.refFacts where facts.kind == kind && String(facts.id) == id {
                known = true
                guard facts.open, !hidden.isHidden(InboxRefRowModel.key(facts)) else { continue }
                let row = InboxRefRowModel(facts: facts, platform: .phone, grants: grants)
                if row.canReply { return .found(cardID: card.id, row) }
                if found == nil { found = (card.id, row) }
            }
        }
        if let found { return .found(cardID: found.cardID, found.row) }
        return known ? .closed : .missing
    }
}

/// One line of the short brief as the phone draws it.
struct InboxBriefLineModel: Equatable, Identifiable {
    let id: String
    let title: String
    let reason: String
    /// The one button's title; nil for a line without one.
    let button: String?
    let destination: InboxBriefDestination?
    /// "Open on the Mac" in the button's place: this phone does not hold the record.
    let note: String?
    /// A target open in place.
    let details: Details?

    struct Details: Equatable {
        let text: String
        /// "Due December 9"; nil without a date.
        let due: String?
    }

    /// Nil: the record was closed here, and its line leaves with it.
    init?(_ line: BriefLine, records: InboxBriefRecords, folds: InboxBriefFolds, timeZone: TimeZone, now: Date, host: TowerHost) {
        id = Self.id(line)
        title = line.title
        reason = ShortBriefText.reason(line, timeZone: timeZone)
        let isOpen = folds.openLines.contains(id)
        var button = ShortBriefText.button(line, isOpen: line.refKind == .target && isOpen)
        var destination: InboxBriefDestination?
        switch line.refKind {
        case .inboxItem, .track:
            switch records.row(line.refKind == .track ? .track : .inboxItem, id: line.refID) {
            case let .found(cardID, row):
                if line.action == .reply, row.canReply {
                    destination = .reply(cardID: cardID, row: row)
                } else {
                    destination = .row(cardID: cardID, key: row.key)
                    // This phone may not answer (no typing grant, or a reply already waits): the message opens.
                    if line.action == .reply { button = ShortBriefText.open }
                }
            case .closed: return nil
            case .missing: break
            }
        case .target: destination = .details
        case .issue: destination = PhoneArtifactLayout.webURL(line.link).map(InboxBriefDestination.link)
        case .event: destination = records.holdsEvent(line.refID) ? .event(line.refID) : nil
        case .workbench: destination = Int64(line.refID).flatMap { records.holdsWorkbench($0) ? .workbench($0) : nil }
        case .unknown: break
        }
        // A line Go gave no button has no note either.
        note = button != nil && destination == nil ? InboxTowerText.openOnTower(host) : nil
        self.button = destination == nil ? nil : button
        self.destination = button == nil ? nil : destination
        details = line.refKind == .target && isOpen && button != nil
            ? Details(text: line.detail, due: InboxPhoneText.briefDue(line.due, now: now, timeZone: timeZone)) : nil
    }

    static func id(_ line: BriefLine) -> String {
        "\(line.refKind.rawValue):\(line.refID)"
    }
}

/// What the owner opened on one brief: the targets open in place, and the full brief under "What else happened".
/// `InboxCenter` keeps it by card, so a new feed and a fold of the phone (iPhone Duo spec §2) leave it as it is.
struct InboxBriefFolds: Equatable {
    private(set) var openLines: Set<String> = []
    private var restIsOpen = false
    /// The last `restOpen` taken in: only its change to true opens the rest by itself.
    private var followed = false
    /// The owner closed the rest while the brief was emptied (`isEmptied`); forgotten once it is not.
    private var closedWhileEmptied = false

    /// The last line left with its record closed here, and Go's sentence for that comes only with the next feed: with
    /// no line and no sentence the rest is all there is to show.
    static func isEmptied(_ short: ShortBrief, drawn: [InboxBriefLineModel]) -> Bool {
        drawn.isEmpty && !short.restOpen && ShortBriefText.sentence(short) == nil
    }

    /// The full brief is drawn. It starts as Go says (`restOpen`), then the owner's press holds. An emptied brief
    /// shows it whatever the fold, which stays as it was for the next feed.
    func isRestOpen(_ short: ShortBrief, emptied: Bool = false) -> Bool {
        emptied ? !closedWhileEmptied : restIsOpen || (short.restOpen && !followed)
    }

    /// Takes in Go's `restOpen`: it opens the rest, and never closes what is being read.
    mutating func follow(_ short: ShortBrief) {
        restIsOpen = isRestOpen(short)
        followed = short.restOpen
    }

    /// The brief became emptied, or has a line or a sentence again.
    mutating func emptiedChanged() {
        closedWhileEmptied = false
    }

    mutating func toggleRest(_ short: ShortBrief, emptied: Bool = false) {
        if emptied {
            closedWhileEmptied.toggle()
            return
        }
        let open = isRestOpen(short)
        followed = short.restOpen
        restIsOpen = !open
    }

    mutating func toggle(line id: String) {
        if openLines.remove(id) == nil { openLines.insert(id) }
    }
}

/// The brief's few lines, or the sentence of a day without any, then "What else happened", which opens and closes
/// `rest`, the full brief (short brief design; mockup short-brief §6).
struct InboxShortBriefView<Rest: View>: View {
    let center: InboxCenter
    let cardID: String
    let short: ShortBrief
    let inputs: InboxInputs
    @ViewBuilder let rest: Rest
    @Environment(\.openURL) private var openURL
    @Environment(\.dynamicTypeSize) private var typeSize
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnTab) private var columnTab

    private var folds: InboxBriefFolds { center.briefFolds[cardID] ?? InboxBriefFolds() }

    private var lines: [InboxBriefLineModel] {
        let records = InboxBriefRecords.held(env, center: center, grants: inputs.grants)
        return short.lines.compactMap {
            InboxBriefLineModel($0, records: records, folds: folds, timeZone: .current, now: inputs.now, host: inputs.host)
        }
    }

    var body: some View {
        let lines = lines
        let emptied = InboxBriefFolds.isEmptied(short, drawn: lines)
        VStack(alignment: .leading, spacing: Spacing.small) {
            if !lines.isEmpty {
                VStack(alignment: .leading, spacing: Spacing.large) {
                    ForEach(lines) { row($0) }
                }
                .card()
                .padding(.horizontal, Spacing.small)
            } else if let sentence = ShortBriefText.sentence(short) {
                Text(sentence)
                    .font(TypeScale.rowTitle)
                    .card()
                    .padding(.horizontal, Spacing.small)
                    .accessibilityIdentifier("inbox.brief.sentence")
            }
            whatElse(emptied: emptied)
            if folds.isRestOpen(short, emptied: emptied) { rest }
        }
        .onChange(of: emptied) { center.briefFolds[cardID, default: InboxBriefFolds()].emptiedChanged() }
        .onChange(of: short.restOpen, initial: true) { center.briefFolds[cardID, default: InboxBriefFolds()].follow(short) }
    }

    private func whatElse(emptied: Bool) -> some View {
        let isOpen = folds.isRestOpen(short, emptied: emptied)
        return Button {
            withAnimation(Motion.toggle) { center.briefFolds[cardID, default: InboxBriefFolds()].toggleRest(short, emptied: emptied) }
        } label: {
            HStack(spacing: Spacing.compact) {
                Text(ShortBriefText.whatElse)
                Image(systemName: "chevron.right")
                    .font(.caption.weight(.semibold))
                    .rotationEffect(.degrees(isOpen ? 90 : 0))
                    .accessibilityHidden(true)
            }
            .font(TypeScale.rowTitle)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .padding(.horizontal, Spacing.large)
        .accessibilityValue(InboxPhoneText.foldState(isOpen: isOpen))
        .accessibilityIdentifier("inbox.brief.whatElse")
    }

    /// The text and its button side by side; one under the other at the accessibility text sizes.
    private func row(_ line: InboxBriefLineModel) -> some View {
        let layout = typeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: Spacing.compact))
            : AnyLayout(HStackLayout(alignment: .top, spacing: Spacing.medium))
        let press = press(line)
        return layout {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(line.title).font(TypeScale.rowEmphasis)
                    Text(line.reason).font(TypeScale.meta).foregroundStyle(.secondary)
                }
                .accessibilityElement(children: .combine)
                .accessibilityIdentifier("inbox.brief.line.\(line.id)")
                if let details = line.details { self.details(details, id: line.id) }
                if let busy = press?.busyLabel, !busy.isEmpty {
                    Text(busy).font(TypeScale.meta).foregroundStyle(.secondary)
                }
                if let error = press?.error {
                    Text(error).font(TypeScale.meta).foregroundStyle(PhoneTone.red.color)
                }
            }
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            trailing(line, press: press)
        }
    }

    @ViewBuilder
    private func trailing(_ line: InboxBriefLineModel, press: PhoneRefRowActions?) -> some View {
        if let retry = press?.retry {
            button(retry.title, line: line, action: retry.action)
        } else if let title = line.button, let destination = line.destination {
            button(title, line: line) {
                destination.open(
                    center: center, navigation: env.navigation, sheetTab: columnTab ?? env.navigation.tab, openURL: { openURL($0) },
                    toggle: {
                        withAnimation(Motion.toggle) { center.briefFolds[cardID, default: InboxBriefFolds()].toggle(line: line.id) }
                    }
                )
            }
            .disabled(press?.busyLabel != nil)
        } else if let note = line.note {
            Text(note).font(TypeScale.meta).foregroundStyle(.secondary)
        }
    }

    private func button(_ title: String, line: InboxBriefLineModel, action: @escaping () -> Void) -> some View {
        Button(title, action: action)
            .buttonStyle(InboxBriefButtonStyle())
            // Several lines say "Open": VoiceOver names the line too, Voice Control takes the word on screen.
            .accessibilityLabel(InboxPhoneText.briefButton(title, line: line.title))
            .accessibilityInputLabels([title])
            .accessibilityIdentifier("inbox.brief.button.\(line.id)")
    }

    private func details(_ details: InboxBriefLineModel.Details, id: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if !details.text.isEmpty { Text(details.text) }
            if let due = details.due { Text(due) }
        }
        .font(TypeScale.meta)
        .foregroundStyle(.secondary)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Spacing.regular)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.row, style: .continuous))
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("inbox.brief.details.\(id)")
    }

    /// The last press on the message's or the thread's row (a reply on its way, refused or not delivered), as that
    /// row draws it on its own card.
    private func press(_ line: InboxBriefLineModel) -> PhoneRefRowActions? {
        let holder: String
        let key: String
        switch line.destination {
        case let .reply(cardID, row): (holder, key) = (cardID, row.key)
        case let .row(cardID, row): (holder, key) = (cardID, row)
        default: return nil
        }
        guard let card = center.card(holder), let facts = card.refFacts.first(where: { InboxRefRowModel.key($0) == key }) else { return nil }
        let model = InboxCardModel(
            card: card, platform: .phone, grants: inputs.grants, blocksReadable: true, now: inputs.now, hidden: center.hidden
        )
        let actions = InboxRefRowActions(center: center, card: model, now: inputs.now, onReply: { _ in }, openURL: { _ in })
        return actions(ArtifactRef(kind: ArtifactRefKind(rawValue: facts.kind.rawValue) ?? .inboxItem, id: facts.id))
    }
}

extension InboxBriefRecords {
    /// What the app holds now. The workbenches are the hub's on screen, and their ids are its own: in an always-on
    /// workspace whose other host serves the Inbox, a line's workbench is not one of them.
    @MainActor
    static func held(_ env: AppEnvironment, center: InboxCenter, grants: Grants) -> Self {
        let events = Set(env.calendarReplica.snapshot.events.map(\.id))
        let sameHub = env.inboxSession.hubID == env.activeSession.hubID
        let workbenches = env.workbenchReplica.snapshot
        return Self(
            cards: center.feed?.cards ?? [], hidden: center.hidden, grants: grants, holdsEvent: events.contains
        ) { sameHub && workbenches.workbench($0) != nil }
    }
}

/// The title and the day over a short brief (mockup short-brief §6), in place of the card's source line.
struct InboxShortBriefHeader: View {
    let card: InboxCard

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(card.title).font(TypeScale.pageTitle).accessibilityAddTraits(.isHeader)
            Text(InboxBriefHistory.longLabel(card)).font(TypeScale.meta).foregroundStyle(.secondary)
        }
        .padding(.horizontal, Spacing.large)
        .padding(.bottom, Spacing.compact)
    }
}

/// `PhoneArtifactButtonStyle`'s plain button with a touch target of its own: the lines have no row to tap.
private struct InboxBriefButtonStyle: ButtonStyle {
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        PhoneArtifactButtonStyle(primary: false).makeBody(configuration: configuration)
            .opacity(isEnabled ? 1 : PhoneOpacity.disabled)
            .frame(minWidth: PhoneMetrics.minTouch, minHeight: PhoneMetrics.minTouch, alignment: .top)
            .contentShape(Rectangle())
    }
}
