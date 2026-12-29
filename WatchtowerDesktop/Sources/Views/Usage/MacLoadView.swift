import Charts
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Usage → This Mac: how loaded the Mac is, now and over time.
struct MacLoadView: View {
    @Bindable var model: MacLoadModel

    var body: some View {
        MacLoadContent(live: model.live, charts: model.charts, lastHour: model.lastHour, historyFailed: model.historyFailed,
                       installedMemory: model.installedMemory, diskTotal: model.diskTotal, period: $model.period)
            .macLoadViewer(.tab, of: model)
    }
}

/// The tab as drawn: in a narrow window the tiles and the chart cards stand
/// one under another.
struct MacLoadContent: View {
    let live: MacLoadLive
    let charts: MacLoadCharts
    /// For the lines in the tiles; nil draws none.
    var lastHour: MacLoadChartData?
    var historyFailed = false
    var installedMemory: Int64?
    var diskTotal: Int64?
    /// A design shot's pointer, over every chart.
    var pointedAt: Date?
    @Binding var period: MacLoadPeriod

    var body: some View {
        let load = live.trayState
        GeometryReader { geometry in
            let isNarrow = geometry.size.width < PlansLayout.twoColumnWidth
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.large) {
                    tiles(load, isNarrow: isNarrow)
                    if let note = live.note(charts: charts) {
                        Text(note).font(.callout).foregroundStyle(.secondary)
                    }
                    if showsPeriods {
                        KitSegmentedPicker(title: "Period", selection: $period,
                                           segments: MacLoadPeriod.allCases.map { KitSegment(value: $0, title: $0.title) })
                        if historyFailed {
                            Text(MacLoadPresentation.historyFailed).font(.callout).foregroundStyle(.secondary)
                        }
                        if let drawnCharts {
                            MacLoadChartList(data: drawnCharts, installedMemory: installedMemory, diskTotal: diskTotal,
                                             diskFree: load?.diskFree == nil ? nil : MacLoadPresentation.diskFreeHeader(load),
                                             diskUsed: MacLoadPresentation.diskUsedPercent(load),
                                             isNarrow: isNarrow, pointedAt: pointedAt)
                                .equatable()
                        }
                    }
                }
                .padding(Spacing.wide)
            }
        }
    }

    /// The picker is there whenever another period may have charts. Before
    /// the first answer it is there only with charts kept from the last time.
    var showsPeriods: Bool {
        switch live {
        case .waiting: if case .data = charts { true } else { false }
        case .answered(let state): state.enabled && charts != .empty
        case .noAnswer: false
        }
    }

    /// The charts of the picked period, never another one's.
    var drawnCharts: MacLoadChartData? {
        if case .data(let data) = charts, data.period == period { data } else { nil }
    }

    private func tiles(_ load: MacLoadState?, isNarrow: Bool) -> some View {
        let row = isNarrow ? AnyLayout(VStackLayout(spacing: Spacing.medium)) : AnyLayout(HStackLayout(spacing: Spacing.medium))
        return row {
            tile("CPU", MacLoadPresentation.cpu(load),
                 note: MacLoadPresentation.cpuNote(showsPeriods: showsPeriods, historyFailed: historyFailed, charts: drawnCharts),
                 meter: MacLoadPresentation.cpuMeter(load), line: lastHour?.cpuSparkline, color: Tone.status("blue"))
            tile("Memory", MacLoadPresentation.memoryUsed(load), note: MacLoadPresentation.memoryNote(load),
                 meter: MacLoadPresentation.memoryMeter(load),
                 line: lastHour?.memorySparkline(installed: installedMemory), color: Tone.status("purple"))
            tile("Disk", MacLoadPresentation.diskFree(load), note: MacLoadPresentation.diskNote(load),
                 meter: MacLoadPresentation.diskMeter(load),
                 line: lastHour?.diskSparkline(diskTotal: diskTotal), color: Tone.status("green"))
        }
        // As tall as the tallest one, so that the meters line up.
        .fixedSize(horizontal: false, vertical: true)
    }

    private func tile(
        _ title: String, _ value: String, note: String?, meter: MacLoadMeter, line: MacLoadSparkline?, color: Color
    ) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .top, spacing: Spacing.medium) {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    Text(title).font(.caption).foregroundStyle(.secondary)
                    Text(value).font(.title.weight(.semibold))
                    if let note { Text(note).font(.caption).foregroundStyle(.secondary) }
                }
                .monospacedDigit()
                .lineLimit(1)
                .minimumScaleFactor(0.7)
                // Only a narrow tile shrinks the text, never a low one.
                .fixedSize(horizontal: false, vertical: true)
                .layoutPriority(1)
                Spacer(minLength: 0)
                if let line, let lastHour {
                    MacLoadSparklineView(line: line, start: lastHour.start, end: lastHour.end, color: color)
                        .equatable()
                }
            }
            Spacer(minLength: Spacing.medium)
            PlansUsageBar(percent: 100 * meter.fill, color: meter.level.color)
                .accessibilityHidden(true)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .card()
        .accessibilityElement(children: .combine)
    }
}

/// The four chart cards. Equatable, so the numbers above can change every
/// 2 s without the charts being drawn again.
struct MacLoadChartList: View, Equatable {
    let data: MacLoadChartData
    let installedMemory: Int64?
    let diskTotal: Int64?
    /// The live numbers in the disk space card's header, as texts: nil when
    /// they are not known.
    let diskFree: String?
    let diskUsed: String?
    let isNarrow: Bool
    let pointedAt: Date?

    var body: some View {
        let axis = MacLoadTimeAxis(data)
        LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: Spacing.medium, alignment: .top), count: isNarrow ? 1 : 2),
                  spacing: Spacing.medium) {
            cpu(axis)
            memory(axis)
            diskSpace(axis)
            diskSpeed(axis)
        }
    }

    private func cpu(_ axis: MacLoadTimeAxis) -> some View {
        MacLoadChartCard(
            title: "CPU", axis: axis, pointer: data.pointer(.cpu, diskTotal: diskTotal),
            lines: [MacLoadChartLine(name: "CPU", points: data.cpu, color: Tone.status("blue"))],
            scale: 0...100, unit: "%", note: data.cpuAverageText, trailing: data.cpuPeakText(), spoken: data.spokenCPU(), pointedAt: pointedAt)
    }

    private func memory(_ axis: MacLoadTimeAxis) -> some View {
        MacLoadChartCard(
            title: "Memory", axis: axis, pointer: data.pointer(.memory, diskTotal: diskTotal),
            lines: [MacLoadChartLine(name: "used", points: data.memory, color: Tone.status("purple")),
                    MacLoadChartLine(name: "swap", points: data.swap, color: Tone.warning)],
            scale: 0...data.memoryTop(installed: installedMemory), unit: " GB",
            trailing: MacLoadPresentation.memoryInstalled(installedMemory), spoken: data.spokenMemory, pointedAt: pointedAt)
    }

    /// Free space on a scale that fits it; the used share while the disk's
    /// size was never read.
    @ViewBuilder
    private func diskSpace(_ axis: MacLoadTimeAxis) -> some View {
        let pointer = data.pointer(.disk, diskTotal: diskTotal)
        if let free = data.freeSpace(diskTotal: diskTotal) {
            let change = free.change.map { MacLoadPresentation.overTheLast(data.period, $0) }
            MacLoadChartCard(
                title: "Disk space", axis: axis, pointer: pointer,
                lines: [MacLoadChartLine(name: "free", points: free.points, color: Tone.status("green"))],
                scale: free.scale, unit: " GB", note: diskFree ?? MacLoadPresentation.diskFreeHeader(nil), trailing: change,
                spoken: MacLoadPresentation.spokenFreeSpace(header: diskFree, change: change), pointedAt: pointedAt)
        } else {
            MacLoadChartCard(
                title: "Disk space", axis: axis, pointer: pointer,
                lines: [MacLoadChartLine(name: "used", points: data.diskUsed, color: Tone.status("green"))],
                scale: 0...100, unit: "%", note: MacLoadPresentation.diskUsedHeader(diskUsed),
                spoken: MacLoadPresentation.spokenDisk(diskUsed), pointedAt: pointedAt)
        }
    }

    private func diskSpeed(_ axis: MacLoadTimeAxis) -> some View {
        let speed = data.speed
        return MacLoadChartCard(
            title: "Disk speed", axis: axis, pointer: data.pointer(.speed, diskTotal: diskTotal),
            lines: [MacLoadChartLine(name: "read", points: speed.read, color: Tone.status("blue")),
                    MacLoadChartLine(name: "write", points: speed.written, color: Tone.status("green"))],
            scale: 0...speed.top, unit: "", trailing: speed.unit, spoken: data.spokenSpeed, pointedAt: pointedAt)
    }
}

/// The time axis the four cards share, made once per data.
private struct MacLoadTimeAxis {
    let period: MacLoadPeriod
    let start: Date
    let end: Date
    let ticks: [(date: Date, label: String)]

    init(_ data: MacLoadChartData) {
        period = data.period
        start = data.start
        end = data.end
        ticks = data.ticks()
    }
}

private struct MacLoadChartLine {
    let name: String
    let points: [MacLoadChartPoint]
    let color: Color
    /// The points that are alone in their segment.
    let alone: [MacLoadChartPoint]

    init(name: String, points: [MacLoadChartPoint], color: Color) {
        self.name = name
        self.points = points
        self.color = color
        alone = Dictionary(grouping: points, by: \.segment).values.filter { $0.count == 1 }.flatMap { $0 }
    }
}

/// One chart under its header. Two lines are named beside the title; one has
/// its `note` there. The first line is filled down to the scale's low end.
private struct MacLoadChartCard: View {
    private static let plotHeight: CGFloat = 168
    /// Room for five digits: "12000 GB", a disk of many TB.
    private static let scaleWidth: CGFloat = 56
    private static let pointerDash: [CGFloat] = [3, 3]
    /// In square points, as `symbolSize` takes it.
    private static let pointerDotArea: CGFloat = 40

    let title: String
    let axis: MacLoadTimeAxis
    let pointer: MacLoadPointer
    let lines: [MacLoadChartLine]
    let scale: ClosedRange<Double>
    let unit: String
    var note: String?
    var trailing: String?
    /// For VoiceOver, instead of the drawing.
    let spoken: String
    let pointedAt: Date?
    /// Where the pointer came to its point; nil without a pointer. Kept while
    /// it stays on that point, so the card is drawn again only for another.
    @State private var hovered: Date?

    private var selection: Binding<Date?> {
        Binding {
            hovered
        } set: { date in
            let next = pointer.kept(hovered, movedTo: date)
            if next != hovered { hovered = next }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            header
            plot
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(MacLoadPresentation.overTheLast(axis.period, title))
                .accessibilityValue(spoken)
        }
        .padding(Spacing.medium)
        .card()
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            Text(title).font(.callout.weight(.semibold)).accessibilityAddTraits(.isHeader)
            Group {
                if lines.count == 1 {
                    if let note { Text(note) }
                } else {
                    ForEach(lines, id: \.name) { line in
                        HStack(spacing: Spacing.small) {
                            Circle().fill(line.color).frame(width: IconSize.stateDot, height: IconSize.stateDot)
                            Text(line.name)
                        }
                    }
                }
                Spacer(minLength: 0)
                if let trailing { Text(trailing) }
            }
            .font(.caption)
            .monospacedDigit()
            .foregroundStyle(.secondary)
        }
        .lineLimit(1)
    }

    private var plot: some View {
        let marks = MacLoadChartData.marks(scale, unit: unit)
        return Chart {
            ForEach(Array(lines.enumerated()), id: \.offset) { index, line in
                MacLoadLineMarks(line: line, floor: index == 0 ? scale.lowerBound : nil)
            }
            if let value = (hovered ?? pointedAt).flatMap(pointer.value) {
                rule(value)
            }
        }
        .chartXSelection(value: selection)
        .chartXScale(domain: axis.start...axis.end)
        .chartYScale(domain: scale)
        .chartYAxis {
            AxisMarks(position: .trailing, values: marks.map(\.value)) { value in
                AxisGridLine()
                AxisValueLabel {
                    // One width, so that the time axes line up.
                    Text(marks[value.index].label)
                        .frame(width: Self.scaleWidth, alignment: .leading)
                }
            }
        }
        .chartXAxis {
            let ticks = axis.ticks
            AxisMarks(values: ticks.map(\.date)) { value in
                AxisValueLabel(anchor: value.index == 0 ? .topLeading : value.index == ticks.count - 1 ? .topTrailing : .top) {
                    Text(ticks[value.index].label)
                }
            }
        }
        // The times are below the plot, not part of its height.
        .chartPlotStyle { $0.frame(height: Self.plotHeight) }
    }

    /// The rule at the point under the pointer, its value on the side with
    /// more room.
    @ChartContentBuilder
    private func rule(_ value: MacLoadPointerValue) -> some ChartContent {
        let isLate = value.at.timeIntervalSince(axis.start) > axis.end.timeIntervalSince(value.at)
        RuleMark(x: .value("Time", value.at))
            // The plain style is a shade of the chart's own blue.
            .foregroundStyle(Color.secondary)
            .lineStyle(StrokeStyle(lineWidth: Stroke.hairline, dash: Self.pointerDash))
            .annotation(position: isLate ? .leading : .trailing, alignment: .top, spacing: Spacing.regular,
                        overflowResolution: .init(x: .fit(to: .plot), y: .fit(to: .plot))) {
                Text(value.label)
                    .font(.caption)
                    .monospacedDigit()
                    .padding(.horizontal, Spacing.regular)
                    .padding(.vertical, Spacing.small)
                    .background(Surface.window, in: RoundedRectangle(cornerRadius: Radius.control))
                    .overlay(RoundedRectangle(cornerRadius: Radius.control)
                        .strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline))
            }
        ForEach(lines, id: \.name) { line in
            ForEach(line.points.filter { $0.at == value.at }, id: \.at) { point in
                PointMark(x: .value("Time", point.at), y: .value(line.name, point.value))
                    .foregroundStyle(line.color)
                    .symbolSize(Self.pointerDotArea)
            }
        }
    }
}

/// A tile's line over the last hour, without axes.
private struct MacLoadSparklineView: View, Equatable {
    private static let size = CGSize(width: 150, height: 44)

    let line: MacLoadSparkline
    /// The whole hour, also when only its last minutes have points.
    let start: Date
    let end: Date
    let color: Color

    var body: some View {
        Chart {
            MacLoadLineMarks(line: MacLoadChartLine(name: "last hour", points: line.points, color: color), floor: line.scale.lowerBound)
        }
        .chartXScale(domain: start...end)
        .chartYScale(domain: line.scale)
        .chartXAxis(.hidden)
        .chartYAxis(.hidden)
        .frame(maxWidth: Self.size.width)
        .frame(height: Self.size.height)
        .accessibilityHidden(true)
    }
}

/// One line with its gaps, filled down to `floor` when there is one.
private struct MacLoadLineMarks: ChartContent {
    /// The area under the line.
    private static let areaOpacity = 0.14
    /// In square points, as `symbolSize` takes it.
    private static let aloneDotArea: CGFloat = 12

    let line: MacLoadChartLine
    let floor: Double?

    var body: some ChartContent {
        if let floor {
            ForEach(line.points, id: \.at) { point in
                AreaMark(x: .value("Time", point.at), yStart: .value("Floor", floor), yEnd: .value(line.name, point.value),
                         series: .value("Line", "\(line.name) \(point.segment)"))
                    .foregroundStyle(line.color.opacity(Self.areaOpacity))
            }
        }
        ForEach(line.points, id: \.at) { point in
            LineMark(x: .value("Time", point.at), y: .value(line.name, point.value),
                     series: .value("Line", "\(line.name) \(point.segment)"))
                .foregroundStyle(line.color)
                .lineStyle(StrokeStyle(lineWidth: Stroke.selection, lineJoin: .round))
        }
        // A line needs two points: one alone is a dot.
        ForEach(line.alone, id: \.at) { point in
            PointMark(x: .value("Time", point.at), y: .value(line.name, point.value))
                .foregroundStyle(line.color)
                .symbolSize(Self.aloneDotArea)
        }
    }
}

/// The tray popup's line under the plan cards. A click opens the tab.
/// Without an answer from the daemon there is no line.
struct MacLoadTrayLine: View {
    let model: MacLoadModel
    let open: () -> Void

    var body: some View {
        if let load = model.live.trayState {
            Button(action: open) {
                HStack(spacing: Spacing.regular) {
                    Text(MacLoadPresentation.trayCPU(load))
                    Spacer(minLength: 0)
                    Text(MacLoadPresentation.trayMemory(load))
                    Spacer(minLength: 0)
                    Text(MacLoadPresentation.diskFree(load))
                }
                .font(.caption)
                .monospacedDigit()
                .lineLimit(1)
                .padding(Spacing.medium)
                .card()
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("Open \(MacLoadPresentation.tabTitle) in Usage")
        }
    }
}

extension View {
    /// Counts this view as a viewer of the load while its window is on
    /// screen. A closed tray popup or a covered window is not one: SwiftUI
    /// does not always answer those with `onDisappear`.
    func macLoadViewer(_ viewer: MacLoadModel.Viewer, of model: MacLoadModel?) -> some View {
        modifier(MacLoadViewing(viewer: viewer, model: model))
    }
}

private struct MacLoadViewing: ViewModifier {
    let viewer: MacLoadModel.Viewer
    /// Nil while the switch is off.
    let model: MacLoadModel?
    @State private var presence = WindowPresence.gone
    /// The model this view is counted by now.
    @State private var counted: MacLoadModel?

    func body(content: Content) -> some View {
        content
            .background(WindowVisibilityReader(presence: $presence))
            .onAppear { count(presence == .onScreen) }
            .onChange(of: presence) { count(presence == .onScreen) }
            .onChange(of: model == nil) { count(presence == .onScreen) }
            .onDisappear { count(false) }
    }

    private func count(_ looking: Bool) {
        let next = looking ? model : nil
        guard next !== counted else { return }
        counted?.disappear(viewer)
        next?.appear(viewer)
        counted = next
    }
}
