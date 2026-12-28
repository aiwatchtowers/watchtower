import Charts
import SwiftUI
import WatchtowerDesign
import WatchtowerInterface
import WatchtowerKit

/// "This Mac" on the Usage screen (mac load mockup, phone.png): the numbers now, the four charts of the chosen period
/// and when they were taken. While it is on screen the watch asks the Mac for new ones.
struct MacLoadSection: View {
    @Bindable var watch: MacLoadWatch
    let now: Date
    @State private var viewer = UUID()

    var body: some View {
        let load = watch.snapshot.now
        let takenAt = watch.snapshot.takenAt(watch.period)
        Section {
            VStack(alignment: .leading, spacing: Spacing.large) {
                HStack(spacing: Spacing.regular) {
                    tile("CPU", MacLoadPresentation.cpu(load))
                    tile("Memory", MacLoadPresentation.memory(load))
                    tile("Disk", MacLoadPresentation.disk(load))
                }
                if takenAt != nil {
                    Picker("Period", selection: $watch.period) {
                        ForEach(MacLoadPeriod.allCases, id: \.self) { Text($0.title).tag($0) }
                    }
                    .pickerStyle(.segmented)
                    .accessibilityIdentifier("macload.period")
                    charts(load)
                }
            }
            .padding(.vertical, Spacing.small)
            .onAppear { watch.appear(viewer) }
            .onDisappear { watch.disappear(viewer) }
        } header: {
            Text(MacLoadPresentation.title)
        } footer: {
            Text(MacLoadPresentation.status(takenAt: takenAt, now: now, notAnswering: watch.notAnswering))
                .accessibilityIdentifier("macload.status")
        }
        // Another Mac, or this one's session built anew: a section of its own, which appears and asks.
        .id(ObjectIdentifier(watch))
    }

    @ViewBuilder
    private func charts(_ load: MacLoadState?) -> some View {
        if watch.snapshot.historyStarts(watch.period) {
            Text(MacLoadPresentation.historyStarts).font(TypeScale.meta).foregroundStyle(.secondary)
        } else if let chart = watch.snapshot.charts[watch.period] {
            MacLoadCharts(chart: chart, installedMemory: load?.memTotal, diskNote: MacLoadPresentation.diskNote(load))
                .equatable()
        } else if !watch.notAnswering {
            // A period this phone never asked for.
            ProgressView().frame(maxWidth: .infinity)
        }
    }

    private func tile(_ title: String, _ value: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(title).font(TypeScale.meta).foregroundStyle(.secondary)
            Text(value).font(TypeScale.rowEmphasis).monospacedDigit().lineLimit(1).minimumScaleFactor(0.7)
        }
        .padding(Spacing.cozy)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.rest, in: RoundedRectangle(cornerRadius: Radius.container))
        .accessibilityElement(children: .combine)
    }
}

/// The four charts on one time axis. Equatable: the numbers above change every few seconds, the charts once a minute.
private struct MacLoadCharts: View, Equatable {
    let chart: MacLoadChart
    let installedMemory: Int64?
    let diskNote: String

    private static let height: CGFloat = 66
    private static let scaleWidth: CGFloat = 44
    private static let dotArea: CGFloat = 12

    private struct Line {
        let name: String
        let points: [MacLoadChartPoint]
        let tone: PhoneTone
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.large) {
            block("CPU", note: chart.cpuAverage.map { "average " + MacLoadPresentation.percent($0) },
                  lines: [Line(name: "CPU", points: chart.cpu, tone: .blue)], top: 100, unit: "%")
            block("Memory", lines: [Line(name: "used", points: chart.memory, tone: .purple),
                                    Line(name: "swap", points: chart.swap, tone: .swapLine)],
                  top: chart.memoryTop(installed: installedMemory), unit: " GB")
            block("Disk space", note: diskNote,
                  lines: [Line(name: "used", points: chart.diskUsed, tone: .green)], top: 100, unit: "%")
            block("Disk speed", lines: [Line(name: "read", points: chart.read, tone: .blue),
                                        Line(name: "write, MB/s", points: chart.written, tone: .green)],
                  top: chart.speedTop, unit: "", showsTimes: true)
        }
    }

    /// One chart under its title. Two lines are named beside it.
    private func block(
        _ title: String, note: String? = nil, lines: [Line], top: Double, unit: String, showsTimes: Bool = false
    ) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(spacing: Spacing.medium) {
                Text(title).font(TypeScale.rowEmphasis)
                if let note { Text(note).font(TypeScale.meta).foregroundStyle(.secondary) }
                if lines.count > 1 {
                    ForEach(lines, id: \.name) { line in
                        HStack(spacing: Spacing.small) {
                            Circle().fill(line.tone.color).frame(width: IconSize.stateDot, height: IconSize.stateDot)
                            Text(line.name).font(TypeScale.meta).foregroundStyle(.secondary)
                        }
                    }
                }
            }
            plot(lines, top: top, unit: unit, showsTimes: showsTimes)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel([title, note, "over the last \(chart.period.rawValue)"].compactMap { $0 }.joined(separator: ", "))
        }
    }

    private func plot(_ lines: [Line], top: Double, unit: String, showsTimes: Bool) -> some View {
        Chart {
            ForEach(lines, id: \.name) { line in
                ForEach(line.points, id: \.at) { point in
                    LineMark(x: .value("Time", point.at), y: .value(line.name, point.value),
                             series: .value("Line", "\(line.name) \(point.segment)"))
                        .foregroundStyle(line.tone.color)
                        .lineStyle(StrokeStyle(lineWidth: Stroke.selection, lineJoin: .round))
                }
                // A line needs two points: one alone is a dot.
                ForEach(Self.alone(line.points), id: \.at) { point in
                    PointMark(x: .value("Time", point.at), y: .value(line.name, point.value))
                        .foregroundStyle(line.tone.color)
                        .symbolSize(Self.dotArea)
                }
            }
        }
        .chartXScale(domain: chart.start...chart.end)
        .chartYScale(domain: 0...top)
        .chartYAxis {
            AxisMarks(position: .trailing, values: [0, top / 2, top]) { value in
                AxisGridLine()
                AxisValueLabel {
                    // One width, so that the four time axes line up.
                    Text((value.as(Double.self) ?? 0).formatted(.number.precision(.fractionLength(0...1)).grouping(.never)) + unit)
                        .frame(width: Self.scaleWidth, alignment: .leading)
                }
            }
        }
        .chartXAxis {
            if showsTimes {
                let ticks = chart.ticks()
                AxisMarks(values: ticks.map(\.date)) { value in
                    AxisValueLabel(anchor: value.index == 0 ? .topLeading : value.index == ticks.count - 1 ? .topTrailing : .top) {
                        Text(ticks[value.index].label)
                    }
                }
            }
        }
        // The times are below the plot, not part of its height.
        .chartPlotStyle { $0.frame(height: Self.height) }
    }

    private static func alone(_ points: [MacLoadChartPoint]) -> [MacLoadChartPoint] {
        Dictionary(grouping: points, by: \.segment).values.filter { $0.count == 1 }.flatMap { $0 }
    }
}
