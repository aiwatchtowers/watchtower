package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// The settings screen decodes the files these tests write
// (LocalOnlyWireTests.swift): a key renamed here has to fail there, not to
// read as "work waits".

var wireNow = time.Date(2030, 3, 10, 15, 20, 0, 0, time.FixedZone("test", 5*3600))

func indented(t *testing.T, out string) []byte {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, json.Indent(&b, []byte(out), "", "  "))
	return b.Bytes()
}

func TestAILocalStatus_SampleForTheApp(t *testing.T) {
	d, _ := aiLocalFixture(t, sendingSection("slack", "email")+"    on_battery: true\n")
	server, _ := pullOllama(t, "", `{"name":"other:latest","model":"other:latest"}`)
	aiLocalNow = func() time.Time { return wireNow }
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(flagConfig), "ai-local-pull.json"),
		[]byte(`{"id":"0123456789abcdef","model":"`+museTag+`","state":"failed","done":8000000000,"total":19000000000,`+
			`"error":"no space left on device","error_kind":"other"}`), 0o600))
	since := wireNow.Add(-time.Hour)
	require.NoError(t, d.MarkLocalWaiting("digest.channel", "", since))
	saveOutage(t, d, since, wireNow)
	addSent(t, d, wireNow.Add(-20*time.Minute), since)
	addSent(t, d, wireNow.Add(-10*time.Minute), since)
	for range 3 {
		_, _, err := d.RecordLocalFailure("ideas.digest_email", "7", wireNow)
		require.NoError(t, err)
	}
	status := func() string {
		out, err := runAILocal(t, "status", "--json")
		require.NoError(t, err)
		return strings.ReplaceAll(out, server, "http://127.0.0.1:11434")
	}
	sending := status()
	_, err := d.Exec(`ALTER TABLE ai_local_sent RENAME COLUMN at TO sent_at`)
	require.NoError(t, err)
	unreadable := status()
	assert.Contains(t, sending, `"sent_week":2`)
	assert.Contains(t, unreadable, `"sent_week":null`)
	checkGolden(t, "cmd/testdata/ai_local_status.golden.json",
		indented(t, `{"sending":`+sending+`,"sent_unreadable":`+unreadable+"}\n"))
}

func TestAILocalSent_SampleForTheApp(t *testing.T) {
	d, _ := aiLocalFixture(t, "")
	aiLocalNow = func() time.Time { return wireNow }
	for _, s := range []db.LocalSent{
		{At: wireNow.AddDate(0, 0, -2), Tag: "digest.channel", Sources: []string{"slack"}, Provider: "codex"},
		{At: wireNow.Add(-10 * time.Minute), Tag: "briefing.daily", Sources: []string{"slack", "email"}, Provider: "claude"},
	} {
		s.Outage, s.Reason = wireNow.UTC().Format(time.RFC3339), "server_down"
		require.NoError(t, d.AddLocalSent(s))
	}
	out, err := runAILocal(t, "sent", "--json")
	require.NoError(t, err)
	checkGolden(t, "cmd/testdata/ai_local_sent.golden.json", indented(t, out))
}
