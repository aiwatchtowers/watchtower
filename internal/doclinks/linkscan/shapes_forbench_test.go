package linkscan

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/doclinks"
)

func TestSlackScanQueryForBench_IsProductionSQL(t *testing.T) {
	if SlackScanQueryForBench != slackScanQuery {
		t.Fatal("SlackScanQueryForBench is not the query readSlack runs")
	}

	// On the bench's synthetic database the scan runs (an enabled space, a
	// site host) and links, and the bench's batch walk over the export reads
	// every message and the text of every live one holding a wiki link.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bench.db")
	p := db.DefaultBenchParams()
	p.Channels, p.Users, p.Messages, p.LinkRate = 12, 40, 2500, 0.05
	if _, err := db.GenerateBenchDB(ctx, path, p); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var withLink int
	if err := d.QueryRow(`SELECT count(*) FROM messages WHERE is_deleted = 0 AND text LIKE ?`,
		"%"+doclinks.URLPrefilter+"%").Scan(&withLink); err != nil {
		t.Fatal(err)
	}
	if withLink == 0 {
		t.Fatal("the synthetic database holds no wiki link")
	}
	var read, texts int
	var after int64
	batch := func() int {
		rows, err := d.QueryContext(ctx, SlackScanQueryForBench, after, scanBatchSize)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			var rowid int64
			var ch, thread, text string
			var ts float64
			if err := rows.Scan(&rowid, &ch, &thread, &ts, &text); err != nil {
				t.Fatal(err)
			}
			n, after = n+1, rowid
			if text != "" {
				texts++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for {
		n := batch()
		read += n
		if n < scanBatchSize {
			break
		}
	}
	if read != p.Messages || texts != withLink {
		t.Errorf("bench walk read %d rows with %d texts, want %d rows with %d", read, texts, p.Messages, withLink)
	}

	st, err := scan(ctx, d, scanOptions{batch: scanBatchSize, now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if st.Scanned != p.Messages || st.Linked == 0 {
		t.Errorf("scan = %+v, want %d rows scanned and some links", st, p.Messages)
	}
}
