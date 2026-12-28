/// `/usr/bin/perl -e` children for the graceful-stop tests. `/bin/sh` does not
/// do: a signal that arrives just before its `wait` leaves it waiting.
enum PoliteChild {
    /// Prints its pid, reads stdin to EOF, then writes to the file $ARGV[0]
    /// whether a SIGTERM had arrived.
    static let untilEOF = """
        my $asked = 0; $SIG{TERM} = sub { $asked = 1 }; $| = 1; print "$$\\n"; \
        1 while <STDIN>; \
        open(my $mark, ">", $ARGV[0]) or die; print $mark $asked ? "finished\\n" : "missed\\n"; close $mark
        """

    /// The same over two named pipes, for a caller that owns stdin: the pid
    /// goes to $ARGV[1], and one line is read from $ARGV[2].
    static let untilToldToGoOn = """
        my $asked = 0; $SIG{TERM} = sub { $asked = 1 }; \
        open(my $go, "+<", $ARGV[2]) or die; \
        open(my $up, ">", $ARGV[1]) or die; print $up "$$\\n"; close $up; \
        <$go>; \
        open(my $mark, ">", $ARGV[0]) or die; print $mark $asked ? "finished\\n" : "missed\\n"; close $mark
        """

    /// Prints the numbers of the signals it was started with blocked.
    static let blockedSignals = """
        use POSIX; my $mask = POSIX::SigSet->new; sigprocmask(SIG_BLOCK, POSIX::SigSet->new, $mask); \
        print "blocked:", join(",", grep { $mask->ismember($_) } 1..31), "\\n"
        """
}
