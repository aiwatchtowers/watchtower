package devpack_test

// The real modules, registered in this test binary: the workbench hook table
// is the Claude module's (devpack.UseWorkbenchHooks in its init), and this
// package's internal tests cannot import the module, which imports devpack.
import _ "watchtower/internal/harness/all"
