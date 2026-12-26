package oauth

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"watchtower/internal/aoh/journal"
)

// Host states on the Mac's list (UI spec §8): the host's own state of the
// account (signed_in, revoked, error), none when the host has no grant for
// it, unknown when the host's list was not read.
const (
	HostNone    = "none"
	HostUnknown = "unknown"
)

// MacAccount is one of the Mac's accounts with its state on the AOH.
type MacAccount struct {
	Source    string `json:"source"`
	ID        int64  `json:"id"`
	Display   string `json:"display"`
	HostState string `json:"host_state"`
}

// MacConnection is one of the Mac's Quick Connections (http) with its
// state on the AOH.
type MacConnection struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	HostState string `json:"host_state"`
}

// AccountsView is `aoh accounts --json`: the Mac's accounts and
// connections, each with its host state, the host's own sign-ins the Mac
// has no account for, and the list's age. No secret: no token, no client,
// no connection URL beyond its bare host form on the host's side.
type AccountsView struct {
	Found           bool                     `json:"found"`
	Accounts        []MacAccount             `json:"accounts"`
	Connections     []MacConnection          `json:"connections"`
	HostOnly        []journal.HostAccount    `json:"host_only_accounts"`
	HostConnections []journal.HostConnection `json:"host_only_connections"`
	AsOf            time.Time                `json:"as_of"`
	RelayNow        time.Time                `json:"relay_now"`
}

// KeyFunc is an account's key on the Mac ("" when it has none yet).
type KeyFunc func(source string, id int64) string

// View merges the Mac's accounts and http connections with the host's
// list: an account matches by its key, a connection by its bare URL.
func View(ctx context.Context, d *sql.DB, key KeyFunc, host HostList) (AccountsView, error) {
	v := AccountsView{Found: host.Found, AsOf: host.AsOf, RelayNow: host.RelayNow,
		Accounts: []MacAccount{}, Connections: []MacConnection{}}
	byKey := map[string]journal.HostAccount{}
	for _, a := range host.Accounts {
		byKey[a.Key] = a
	}
	matched := map[string]bool{}
	sources := make([]string, 0, len(grantTables))
	for s := range grantTables {
		sources = append(sources, s)
	}
	sort.Strings(sources)
	for _, src := range sources {
		tbl := grantTables[src]
		start := len(v.Accounts)
		if err := func() error {
			rows, err := d.QueryContext(ctx, `SELECT id, `+tbl[1]+` FROM `+tbl[0]+` ORDER BY id`)
			if err != nil {
				return fmt.Errorf("aoh oauth: listing %s accounts: %w", src, err)
			}
			defer rows.Close()
			for rows.Next() {
				a := MacAccount{Source: src}
				var display sql.NullString
				if err := rows.Scan(&a.ID, &display); err != nil {
					return err
				}
				a.Display = display.String
				v.Accounts = append(v.Accounts, a)
			}
			return rows.Err()
		}(); err != nil {
			return AccountsView{}, err
		}
		// Keys are read after the rows close: key may query d, and a
		// one-connection pool would wait on the open rows for ever.
		for i := start; i < len(v.Accounts); i++ {
			a := &v.Accounts[i]
			a.HostState = HostUnknown
			if !host.Found {
				continue
			}
			a.HostState = HostNone
			if k := key(src, a.ID); k != "" {
				if h, ok := byKey[k]; ok {
					a.HostState, matched[k] = h.State, true
				}
			}
		}
	}
	for _, a := range host.Accounts {
		if !matched[a.Key] {
			v.HostOnly = append(v.HostOnly, a)
		}
	}

	// A connection is matched by name and URL: two names at one URL are
	// two connections on the AOH too.
	type connKey struct{ name, url string }
	connByKey := map[connKey]journal.HostConnection{}
	for _, c := range host.Connections {
		connByKey[connKey{c.Name, c.URL}] = c
	}
	used := map[connKey]bool{}
	rows, err := d.QueryContext(ctx, `SELECT id, name, url FROM external_connections WHERE kind = 'http' ORDER BY id`)
	if err != nil {
		return AccountsView{}, fmt.Errorf("aoh oauth: listing connections: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c MacConnection
		var raw string
		if err := rows.Scan(&c.ID, &c.Name, &raw); err != nil {
			return AccountsView{}, err
		}
		c.HostState = HostUnknown
		if host.Found {
			c.HostState = HostNone
			k := connKey{c.Name, bareURL(raw)}
			if h, ok := connByKey[k]; ok {
				c.HostState, used[k] = h.State, true
			}
		}
		v.Connections = append(v.Connections, c)
	}
	if err := rows.Err(); err != nil {
		return AccountsView{}, err
	}
	for _, c := range host.Connections {
		if !used[connKey{c.Name, c.URL}] {
			v.HostConnections = append(v.HostConnections, c)
		}
	}
	return v, nil
}
