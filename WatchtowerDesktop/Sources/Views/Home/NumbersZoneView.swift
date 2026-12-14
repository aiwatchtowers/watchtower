import SwiftUI
import WatchtowerCore

/// Home's Numbers (Home switches spec, "6 · Numbers"): the title and the
/// Today / Week switch, then one row of cells (four columns, wrapping when
/// narrow) — muted values over tertiary captions, no colour, no charts. A
/// zero shows as 0; a number whose source is off or absent (nil) is left
/// out; a failed read shows "—". AI spend comes from `usage llm` for the
/// shown period, not the DB (`HomeCenter.aiSpend`), and its value is the
/// link to Usage → Watchtower. `numbers` nil: the shown range's read has not
/// landed yet, so no cells — never the other range's numbers.
struct NumbersZoneView: View {
    let numbers: HomeNumbers?
    var aiSpend: HomeAISpend = .unavailable
    let view: HomeNumbersView
    var onView: (HomeNumbersView) -> Void = { _ in }
    var onLink: (HomeLink) -> Void = { _ in }

    /// One cell.
    struct Cell: Equatable {
        let value: String
        let caption: String
        var tooltip: String?
        /// Where a click on the value goes; nil: not clickable.
        var link: HomeLink?
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            header
            if let numbers {
                LazyVGrid(columns: Self.columns, alignment: .leading, spacing: Spacing.cozy) {
                    ForEach(Self.cells(numbers, aiSpend: aiSpend), id: \.caption) { cell in
                        cellView(cell)
                    }
                }
                .homeZoneInset()
                .padding(.top, Spacing.small)
            }
        }
        .padding(.vertical, Spacing.medium)
        .padding(.horizontal, Spacing.small)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        // As tall as the grid proposes: Numbers takes row 3's difference.
        .homeZoneFill()
        .card()
    }

    private var header: some View {
        HStack(alignment: .center, spacing: Spacing.regular) {
            HomeZoneTitle(title: "Numbers")
            KitSegmentedPicker(
                title: "Numbers view",
                selection: Binding(get: { view }, set: { if $0 != view { onView($0) } }),
                segments: [
                    KitSegment(value: HomeNumbersView.today, title: "Today"),
                    KitSegment(value: HomeNumbersView.week, title: "Week")
                ])
                .controlSize(.small)
                .fixedSize()
            Spacer(minLength: 0)
        }
        .homeZoneInset()
    }

    /// A linked cell's value is the button, underlined as a link; the
    /// caption stays plain text. `.plain`, not `.kitQuiet`: the quiet style
    /// pads and tints its label, which would pull the value out of line with
    /// its neighbours.
    private func cellView(_ cell: Cell) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            if let link = cell.link {
                Button { onLink(link) } label: {
                    value(cell.value).underline()
                }
                .buttonStyle(.plain)
                .accessibilityHint("Opens Usage → Watchtower")
            } else {
                value(cell.value)
            }
            Text(cell.caption)
                .font(.caption)
                .foregroundStyle(.tertiary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .help(cell.tooltip ?? "")
    }

    private func value(_ text: String) -> some View {
        Text(text)
            .font(.title3.weight(.semibold).monospacedDigit())
            .foregroundStyle(.secondary)
    }

    /// Four columns at least 96 pt wide: one row as drawn, wrapping when narrow.
    private static let columns = [GridItem(.adaptive(minimum: 96), spacing: Spacing.medium, alignment: .topLeading)]

    /// The cells in the mockup's order; a pair shows while either half has a
    /// value or failed; meetings recorded only above 0.
    static func cells(_ numbers: HomeNumbers, aiSpend: HomeAISpend) -> [Cell] {
        let failed = numbers.failed
        func part(_ value: Int?, _ field: String) -> String? {
            failed.contains(field) ? "—" : value.map(String.init)
        }
        var cells: [Cell] = []
        if let pair = pair(part(numbers.messagesToMe, "messagesToMe"), part(numbers.messagesSent, "messagesSent")) {
            cells.append(Cell(value: pair, caption: "messages to me / sent"))
        }
        if let meetings = part(numbers.meetings, "meetings") {
            cells.append(Cell(value: meetings, caption: meetingsCaption(numbers)))
        }
        cells.append(Cell(value: aiSpend.value, caption: "AI spend", tooltip: aiSpend.tooltip, link: .usageWatchtower))
        if let pair = pair(part(numbers.workbenchCreated, "workbenchCreated"),
                           part(numbers.workbenchDone, "workbenchDone")) {
            cells.append(Cell(value: pair, caption: "targets new / done"))
        }
        if failed.contains("meetingsRecorded") {
            cells.append(Cell(value: "—", caption: "meetings recorded"))
        } else if let recorded = numbers.meetingsRecorded, recorded > 0 {
            cells.append(Cell(value: String(recorded), caption: "meetings recorded"))
        }
        return cells
    }

    /// "meetings · 3 h"; "meetings" alone at 0 meetings or with no hours;
    /// "meetings · —" when the hours failed.
    private static func meetingsCaption(_ numbers: HomeNumbers) -> String {
        if numbers.failed.contains("meetingHours") { return "meetings · —" }
        guard let hours = numbers.meetingHours, numbers.meetings ?? 0 > 0 else { return "meetings" }
        return "meetings · \(Self.hours(hours))"
    }

    /// "38 / 12"; one missing half reads "—"; both missing: no cell.
    private static func pair(_ lhs: String?, _ rhs: String?) -> String? {
        guard lhs != nil || rhs != nil else { return nil }
        return "\(lhs ?? "—") / \(rhs ?? "—")"
    }

    /// "3.5 h", "3 h".
    private static func hours(_ value: Double) -> String {
        value.rounded() == value ? "\(Int(value)) h" : String(format: "%.1f h", value)
    }
}
