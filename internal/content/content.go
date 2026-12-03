// Package content copies sites' databases: it exports one as a stream and
// imports one, changing its URLs on the way. It runs inside
// trellis-agent, as root.
//
// An import never writes to a site's database. The dump goes into a
// database of its own, as a user who can reach no other, and is checked
// and prepared there. Then every table is swapped with the site's in one
// statement. What the site had is kept next to it, so going back is
// another swap.
package content

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/mariadb"
	"github.com/roots/trellis-cli/v2/internal/release"
	"github.com/roots/trellis-cli/v2/internal/rewrite"
)

// Origin is where a dump is from. It's the first line of every export, so
// an import knows which URLs to change.
type Origin struct {
	Format      int    `json:"format"`
	Site        string `json:"site,omitempty"`
	Environment string `json:"environment,omitempty"`
	Type        string `json:"type,omitempty"`
	Domain      string `json:"domain"`
	// Redirects are the site's other domains: links to them become links
	// to the new domain too.
	Redirects []string `json:"redirects,omitempty"`
	// Multisite is how the site is a multisite (subdomains or
	// subdirectories), if it is.
	Multisite string    `json:"multisite,omitempty"`
	Time      time.Time `json:"time,omitzero"`
	// Bytes is about how much disk the database takes.
	Bytes int64 `json:"bytes,omitempty"`
}

// format is the version of Origin.
const format = 1

// headerPrefix starts an export's first line.
const headerPrefix = "-- Trellis: "

func (o Origin) header() ([]byte, error) {
	o.Format = format
	b, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	return []byte(headerPrefix + string(b) + "\n"), nil
}

func parseHeader(line string) (*Origin, error) {
	var o Origin
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, headerPrefix)), &o); err != nil {
		return nil, fmt.Errorf("the dump's first line isn't one trellis wrote: %w", err)
	}
	if o.Format != format {
		return nil, fmt.Errorf("the dump is in format %d; this trellis reads %d: use a newer trellis", o.Format, format)
	}
	return &o, nil
}

// Place is a site in an environment that a database is imported to.
type Place struct {
	Site        string `json:"site"`
	Environment string `json:"environment"`
	Type        string `json:"type"`
	Domain      string `json:"domain"`
	Scheme      string `json:"scheme"`
	Multisite   string `json:"multisite,omitempty"`
}

// Rules are the changes a database from o needs at p: none when it's from
// there.
func Rules(o Origin, p Place) (rewrite.Rules, error) {
	if o.Type != "" && o.Type != p.Type {
		return rewrite.Rules{}, fmt.Errorf("the database is a %s site's, and %s is a %s site", o.Type, p.Site, p.Type)
	}
	if o.Multisite != p.Multisite && o.Type != "" {
		return rewrite.Rules{}, fmt.Errorf("the database is from %s, and %s in %s is %s: their `multisite` in trellis.yml must match",
			multisite(o.Multisite), p.Site, p.Environment, multisite(p.Multisite))
	}
	if o.Domain == p.Domain {
		return rewrite.Rules{}, nil
	}
	r := rewrite.Rules{Hosts: map[string]string{o.Domain: p.Domain}, Scheme: p.Scheme, Network: p.Multisite != ""}
	for _, d := range o.Redirects {
		if !strings.HasPrefix(d, "*.") {
			r.Hosts[d] = p.Domain
		}
	}
	if p.Multisite == "subdomains" {
		// WordPress puts a network's sites beside www, not under it.
		if from, to := strings.TrimPrefix(o.Domain, "www."), strings.TrimPrefix(p.Domain, "www."); from != to {
			r.Under = map[string]string{from: to}
		}
	}
	return r, nil
}

func multisite(mode string) string {
	if mode == "" {
		return "a single site"
	}
	return "a multisite (" + mode + ")"
}

// maxName is MariaDB's limit on a database's name.
const maxName = 64

// beside names a database that belongs to db.
func beside(db, suffix string) string {
	if len(db)+len(suffix) > maxName {
		sum := sha256.Sum256([]byte(db))
		hash := "_" + hex.EncodeToString(sum[:4])
		db = db[:maxName-len(suffix)-len(hash)] + hash
	}
	return db + suffix
}

// Incoming is the database that db's imports go to, and Previous is the
// one that keeps what an import replaced.
func Incoming(db string) string { return beside(db, "__incoming") }
func Previous(db string) string { return beside(db, "__previous") }

// database is what's in a database.
type database struct {
	name   string
	exists bool
	tables []string
	// fixed are what can't be moved to another database: views, and
	// tables' triggers.
	fixed []string
	bytes int64
}

// inspect looks at databases.
func inspect(ctx context.Context, h host.Host, server *manifest.DBServer, names ...string) ([]database, error) {
	var sql strings.Builder
	for _, n := range names {
		s := mariadb.String(n)
		fmt.Fprintf(&sql, "SELECT CONCAT('database ', COUNT(*)) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = %s;\n", s)
		fmt.Fprintf(&sql, "SELECT CONCAT(IF(TABLE_TYPE = 'BASE TABLE', 'table ', 'fixed '), TABLE_NAME) FROM information_schema.TABLES WHERE TABLE_SCHEMA = %s ORDER BY TABLE_NAME;\n", s)
		fmt.Fprintf(&sql, "SELECT CONCAT('fixed ', TRIGGER_NAME) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA = %s;\n", s)
		fmt.Fprintf(&sql, "SELECT CONCAT('bytes ', COALESCE(SUM(DATA_LENGTH + INDEX_LENGTH), 0)) FROM information_schema.TABLES WHERE TABLE_SCHEMA = %s;\n", s)
	}
	out, err := h.Run(ctx, mariadb.Cmd(server, sql.String()))
	if err != nil {
		return nil, err
	}
	var dbs []database
	for _, line := range mariadb.Lines(out) {
		kind, v, _ := strings.Cut(line, " ")
		if kind == "database" {
			dbs = append(dbs, database{name: names[min(len(dbs), len(names)-1)], exists: v != "0"})
			continue
		}
		if len(dbs) == 0 {
			break
		}
		d := &dbs[len(dbs)-1]
		switch kind {
		case "table":
			d.tables = append(d.tables, v)
		case "fixed":
			d.fixed = append(d.fixed, v)
		case "bytes":
			d.bytes, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	if len(dbs) != len(names) {
		return nil, fmt.Errorf("unexpected answer from MariaDB: %q", out)
	}
	return dbs, nil
}

// movable checks that all of d, called what, can be moved to another
// database.
func (d database) movable(what string) error {
	if len(d.fixed) > 0 {
		return fmt.Errorf("%s has triggers or views (%s), which MariaDB can't swap between databases", what, strings.Join(d.fixed, ", "))
	}
	return nil
}

// renames are the moves of tables from one database to another.
func renames(tables []string, from, to string) []string {
	out := make([]string, len(tables))
	for i, t := range tables {
		out[i] = mariadb.Ident(from) + "." + mariadb.Ident(t) + " TO " + mariadb.Ident(to) + "." + mariadb.Ident(t)
	}
	return out
}

// rename moves tables in one statement: all of them or none. It waits for
// queries on them, though not for long: everything after it waits too.
func rename(moves []string) string {
	return "SET SESSION lock_wait_timeout = 10;\nRENAME TABLE " + strings.Join(moves, ",\n  ") + ";\n"
}

func drop(db string) string { return "DROP DATABASE IF EXISTS " + mariadb.Ident(db) + ";\n" }

// busy explains a rename that couldn't get its tables.
func busy(err error) error {
	if strings.Contains(err.Error(), "ERROR 1205") {
		return errors.New("the site's database was busy for 10 seconds (a long query or a transaction left open), so nothing was changed: try again")
	}
	return err
}

// SwapStep is the step that goes live.
const SwapStep = "swap"

// Log receives each step, with a detail or a warning.
type Log func(step, detail string)

// UndoRequest swaps a site's database with what it had before the last
// import.
type UndoRequest struct {
	Database string             `json:"database"`
	Server   *manifest.DBServer `json:"server,omitempty"`
	Site     string             `json:"site"`
	// Flush runs in the site's current code afterwards.
	Flush []release.Command `json:"flush,omitempty"`
}

// Undone is what an undo did.
type Undone struct {
	Tables   int      `json:"tables"`
	Warnings []string `json:"warnings,omitempty"`
}

// Undo goes back to what a site's database had before the last import.
// What it has now is kept in turn: another Undo returns to it.
func Undo(ctx context.Context, h host.Host, r UndoRequest, log Log) (*Undone, error) {
	if err := validName(r.Site); err != nil {
		return nil, err
	}
	in, prev := Incoming(r.Database), Previous(r.Database)
	dbs, err := inspect(ctx, h, r.Server, r.Database, prev)
	if err != nil {
		return nil, err
	}
	live, old := dbs[0], dbs[1]
	if len(old.tables) == 0 {
		return nil, errors.New("there's nothing to go back to: no import has replaced this database")
	}
	for _, d := range dbs {
		if err := d.movable("the database " + d.name); err != nil {
			return nil, err
		}
	}
	log(SwapStep, strconv.Itoa(len(old.tables))+" tables")
	moves := renames(live.tables, r.Database, in)
	moves = append(moves, renames(old.tables, prev, r.Database)...)
	moves = append(moves, renames(live.tables, in, prev)...)
	ctx = context.WithoutCancel(ctx)
	_, err = h.Run(ctx, mariadb.Cmd(r.Server, drop(in)+mariadb.CreateDatabase(in)+rename(moves)+drop(in)))
	if err != nil {
		return nil, busy(err)
	}
	return &Undone{Tables: len(old.tables), Warnings: flush(ctx, h, r.Site, r.Flush, log)}, nil
}

// validName refuses sites that aren't a directory's name.
func validName(site string) error {
	if site == "" || site == "." || site == ".." || strings.ContainsAny(site, `/\`) {
		return fmt.Errorf("invalid site %q", site)
	}
	return nil
}
