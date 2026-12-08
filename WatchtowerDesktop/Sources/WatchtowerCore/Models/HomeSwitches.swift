import Foundation

/// Waiting for you's switch: the fresh rows, or the ones older than 7 days.
package enum HomeWaitingView: String, Sendable {
    case new, older
}

/// Day's switch: an hour timeline for today or tomorrow, or seven week rows.
package enum HomeDayView: String, Sendable {
    case today, tomorrow, week
}

/// Numbers' switch: today's counts or the week's.
package enum HomeNumbersView: String, Sendable {
    case today, week
}

/// Home's three switches (D9). Only the owner's press changes them — never
/// the clock or the weekday (D8); each choice is remembered per install
/// (`HomeSwitchStore`).
package struct HomeSwitches: Equatable, Sendable {
    package var waiting: HomeWaitingView = .new
    package var day: HomeDayView = .today
    package var numbers: HomeNumbersView = .today

    package init(waiting: HomeWaitingView = .new, day: HomeDayView = .today, numbers: HomeNumbersView = .today) {
        self.waiting = waiting
        self.day = day
        self.numbers = numbers
    }
}
