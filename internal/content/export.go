package content

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/mariadb"
)

// ExportRequest is a database to export.
type ExportRequest struct {
	Database string             `json:"database"`
	Server   *manifest.DBServer `json:"server,omitempty"`
	Origin   Origin             `json:"origin"`
	// Skip are tables to export without their rows: names, or patterns
	// (wp_wc_orders*).
	Skip []string `json:"skip,omitempty"`
	// Plain leaves the SQL uncompressed (otherwise zstd).
	Plain bool `json:"plain,omitempty"`
}

// Exported is what an export wrote.
type Exported struct {
	Tables int `json:"tables"`
	// Skipped are the tables whose rows were left out.
	Skipped []string `json:"skipped,omitempty"`
}

// Export writes the database to out as it is at one moment
// (--single-transaction), without holding up the site.
func Export(ctx context.Context, h host.Host, r ExportRequest, out io.Writer) (*Exported, error) {
	dbs, err := inspect(ctx, h, r.Server, r.Database)
	if err != nil {
		return nil, err
	}
	db := dbs[0]
	if len(db.tables) == 0 {
		return nil, fmt.Errorf("%s has no database to export: %s is empty", r.Origin.Environment, r.Database)
	}
	skipped, err := matching(db.tables, r.Skip)
	if err != nil {
		return nil, err
	}
	r.Origin.Bytes = db.bytes
	header, err := r.Origin.header()
	if err != nil {
		return nil, err
	}

	args, env := mariadb.Login(r.Server)
	argv := append([]string{"mariadb-dump"}, args...)
	argv = append(argv, "--single-transaction", "--quick", "--no-tablespaces", "--default-character-set=utf8mb4", "--max-allowed-packet=1G")
	for _, t := range skipped {
		argv = append(argv, "--ignore-table-data="+r.Database+"."+t)
	}
	dump := host.Cmd{Argv: append(argv, "--", r.Database), Env: env}
	err = pipe(ctx, h, dump, "the dump failed", func(sql io.Reader) error {
		sql = io.MultiReader(bytes.NewReader(header), sql)
		if r.Plain {
			_, err := io.Copy(out, sql)
			return err
		}
		_, err := h.Run(ctx, host.Cmd{Argv: []string{"zstd", "-q", "-T0", "-c"}, In: sql, Out: out})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Exported{Tables: len(db.tables), Skipped: skipped}, nil
}

// matching are the tables that patterns match. One that matches none is an
// error: rows someone meant to leave out would be copied.
func matching(tables, patterns []string) ([]string, error) {
	var out []string
	for _, p := range patterns {
		found := false
		for _, t := range tables {
			ok, err := path.Match(p, t)
			if err != nil {
				return nil, fmt.Errorf("pull.skip: %q: %w", p, err)
			}
			if ok {
				found = true
				if !slices.Contains(out, t) {
					out = append(out, t)
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("pull.skip: no table matches %q (tables: %s)", p, strings.Join(tables, ", "))
		}
	}
	return out, nil
}

// pipe runs from, whose output use reads. It returns what failed first:
// from's failure is called what.
func pipe(ctx context.Context, h host.Host, from host.Cmd, what string, use func(io.Reader) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var once sync.Once
	var first error
	fail := func(err error) {
		if err != nil {
			once.Do(func() { first = err })
		}
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		from.Out = pw
		_, err := h.Run(ctx, from)
		if err != nil {
			err = fmt.Errorf("%s: %w", what, err)
		}
		fail(err)
		_ = pw.CloseWithError(err)
	}()
	err := use(pr)
	fail(err)
	if err != nil {
		cancel()
	}
	_ = pr.CloseWithError(errors.New("nothing reads it any more"))
	<-done
	return first
}
