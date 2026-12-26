package devpack_test

import (
	"context"

	"watchtower/internal/devpack"
	"watchtower/internal/harness/codex"
)

// The guards install and remove the Codex copy through the Codex harness
// module, which this package's own tests cannot import.
func init() {
	devpack.InstallCodexForTest = func(ctx context.Context, o devpack.WorkbenchInstallOptions) (devpack.CodexInstallForTest, error) {
		st, err := codex.InstallCodex(ctx, o, func() (codex.AppServer, error) { return nil, devpack.ErrCodexNotFound })
		return devpack.CodexInstallForTest{Skill: st.Skill, SkillState: st.SkillState, SingleFileLayout: st.SingleFileLayout}, err
	}
	devpack.RemoveCodexForTest = codex.RemoveCodex
}
