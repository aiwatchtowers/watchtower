import Darwin

/// Gives a `posix_spawn` child a descriptor of ours as its stdin, stdout or stderr.
package enum SpawnStandardStream {
    /// Adds the file action that makes `fd` the child's `target` (0, 1 or 2).
    /// Returns 0 or an errno; on an errno the caller must not spawn: under
    /// `POSIX_SPAWN_CLOEXEC_DEFAULT` the child would run without that stream.
    ///
    /// The dup2 action refuses a descriptor at or above `OPEN_MAX` (EBADF),
    /// which a process with a high soft limit can reach (#3572). Such a one is
    /// opened in the child as `/dev/fd/<fd>`, which duplicates it.
    package static func add(
        _ fd: Int32, as target: Int32, to actions: inout posix_spawn_file_actions_t?
    ) -> Int32 {
        guard fd >= OPEN_MAX else { return posix_spawn_file_actions_adddup2(&actions, fd, target) }
        let mode = target == STDIN_FILENO ? O_RDONLY : O_WRONLY
        return posix_spawn_file_actions_addopen(&actions, target, "/dev/fd/\(fd)", mode, 0)
    }
}
