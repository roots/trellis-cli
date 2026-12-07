package ops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/deploy"
	"github.com/roots/trellis-cli/v2/internal/providers/mariadb"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

// ProductionEnv is the environment pulls are from by default, and never to.
const ProductionEnv = "production"

// PullPlan is a pull: a site's database from one environment to another.
type PullPlan struct {
	From, To *config.Environment
	// Source and Target are the site in each.
	Source, Target config.Site
}

// Check refuses pulls that can't work, or that would do harm.
func (p PullPlan) Check(allowMail bool) error {
	switch {
	case p.From.Name == p.To.Name:
		return app.Errorf("%s can't be pulled into itself", p.From.Name)
	case p.To.Name == ProductionEnv:
		return app.Errorf("pull doesn't replace production's database").
			WithHint("to launch or restore a site, import a file: trellis db export %s > db.sql.zst, then trellis db import production db.sql.zst", p.From.Name)
	case p.To.Server.Mail != nil && !allowMail: // development only has one of its own
		return app.Errorf("%s sends real mail (through %s), so with %s's data it could reach %s's customers", p.To.Name, p.To.Server.Mail.SMTP, p.From.Name, p.From.Name).
			WithHint("turn its mail off (environments.%s.server.mail: null) and apply it; or, if that only reaches a mail catcher, pass --allow-mail", p.To.Name)
	}
	_, err := content.Rules(origin(p.From, p.Source, time.Time{}), place(p.To, p.Target))
	return err
}

// Pulled is what pull reports.
type Pulled struct {
	Site   string `json:"site"`
	From   string `json:"from"`
	To     string `json:"to"`
	Tables int    `json:"tables"`
	// Skipped are the tables copied without their rows.
	Skipped []string `json:"skipped,omitempty"`
	// Bytes is how much was transferred, compressed.
	Bytes int64 `json:"bytes"`
	// URLs is how many were changed to the target's domain.
	URLs int `json:"urls"`
	// Undo reports that there was a database to go back to.
	Undo     bool          `json:"undo"`
	Duration time.Duration `json:"duration_ns"`
	Warnings []string      `json:"warnings,omitempty"`
}

// ContentProgress reports an import's steps as they happen.
type ContentProgress struct {
	// Event is called with each step on the server.
	Event func(engine.Event)
	// Copied is called with how much has been transferred so far.
	Copied func(int64)
}

// Pull copies p's database. It streams through this machine, so the
// servers need no access to each other, and isn't kept on it.
func Pull(ctx context.Context, f *app.Factory, p PullPlan, progress ContentProgress) (*Pulled, error) {
	start := f.Now()
	srcDB, err := dbServer(f, p.From, p.Source, false)
	if err != nil {
		return nil, err
	}
	req, err := importRequest(f, p.To, p.Target)
	if err != nil {
		return nil, err
	}
	project, err := f.Project()
	if err != nil {
		return nil, err
	}
	after, err := deploy.Server(project.Root, "pull.after", p.Target.Pull.After, false)
	if err != nil {
		return nil, err
	}
	if after != nil {
		req.Commands = append(req.Commands, *after)
	}
	req.Env = []string{"TRELLIS_FROM=" + p.From.Name}

	src, srcServer, dst, dstServer, err := connectBoth(ctx, f, p.From, p.To)
	if err != nil {
		return nil, err
	}

	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The first failure is the cause; the other side's follows from it.
	var once sync.Once
	var first error
	fail := func(err error) {
		if err != nil {
			once.Do(func() { first = err })
		}
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	counted := &counter{w: pw, report: progress.Copied}
	var exported *content.Exported
	go func() {
		defer close(done)
		var err error
		exported, err = src.Export(ctx, srcServer, content.ExportRequest{
			Database: p.Source.DBName(), Server: srcDB, Origin: origin(p.From, p.Source, f.Now()), Skip: p.Target.Pull.Skip,
		}, counted)
		fail(err)
		_ = pw.CloseWithError(err)
	}()
	swapping := false
	res, err := dst.Import(ctx, dstServer, *req, pr, watchSwap(progress.Event, &swapping))
	fail(err)
	if err != nil {
		cancel()
	}
	_ = pr.CloseWithError(errors.New("the import stopped"))
	<-done
	if first != nil {
		return nil, stopped(parent, first, p.To, swapping)
	}
	return &Pulled{
		Site: p.Target.Name, From: p.From.Name, To: p.To.Name, Tables: res.Tables, Skipped: exported.Skipped,
		Bytes: counted.n, URLs: res.URLs, Undo: res.Undo, Duration: f.Now().Sub(start),
		Warnings: append(unknownDomains(res), res.Warnings...),
	}, nil
}

// connectBoth connects to two environments' servers at the same time.
func connectBoth(ctx context.Context, f *app.Factory, a, b *config.Environment) (sa *remote.Session, srvA *remote.Server, sb *remote.Session, srvB *remote.Server, err error) {
	epA, err := f.Endpoint(ctx, a, app.Admin)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	epB, err := f.Endpoint(ctx, b, app.Admin)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	sa, sb = f.SessionAt(epA), f.SessionAt(epB)
	var errA, errB error
	var wg sync.WaitGroup
	wg.Go(func() { srvA, errA = sa.Connect(ctx, a); errA = app.LoginHint(errA) })
	wg.Go(func() { srvB, errB = sb.Connect(ctx, b); errB = app.LoginHint(errB) })
	wg.Wait()
	return sa, srvA, sb, srvB, errors.Join(errA, errB)
}

// watchSwap sets swapping once the copy is about to go live.
func watchSwap(onEvent func(engine.Event), swapping *bool) func(engine.Event) {
	return func(e engine.Event) {
		*swapping = *swapping || e.Target == content.SwapStep
		if onEvent != nil {
			onEvent(e)
		}
	}
}

// stopped says what Ctrl-C left, if that's what err is from.
func stopped(ctx context.Context, err error, e *config.Environment, swapping bool) error {
	switch {
	case ctx.Err() == nil:
		return err
	case swapping:
		return app.Errorf("stopped while the copy was going live on %s: it may have", e.Name)
	}
	return app.Errorf("stopped: %s has the database it had", e.Name)
}

// unknownDomains warns about a multisite's domains that import left.
func unknownDomains(res *content.Imported) []string {
	if len(res.Unknown) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("the network has sites on domains trellis.yml doesn't, left as they are: %s", strings.Join(res.Unknown, ", "))}
}

// DBExported is what db export reports.
type DBExported struct {
	Site        string `json:"site"`
	Environment string `json:"environment"`
	Tables      int    `json:"tables"`
	Bytes       int64  `json:"bytes"`
}

// ExportDB writes site s's database to out: SQL, compressed with zstd
// unless plain.
func ExportDB(ctx context.Context, f *app.Factory, e *config.Environment, s config.Site, plain bool, out io.Writer, progress ContentProgress) (*DBExported, error) {
	db, err := dbServer(f, e, s, false)
	if err != nil {
		return nil, err
	}
	sess, srv, err := f.Session(ctx, e, app.Admin)
	if err != nil {
		return nil, err
	}
	counted := &counter{w: out, report: progress.Copied}
	res, err := sess.Export(ctx, srv, content.ExportRequest{Database: s.DBName(), Server: db, Origin: origin(e, s, f.Now()), Plain: plain}, counted)
	if err != nil {
		return nil, err
	}
	return &DBExported{Site: s.Name, Environment: e.Name, Tables: res.Tables, Bytes: counted.n}, nil
}

// DBImported is what db import reports.
type DBImported struct {
	Site        string `json:"site"`
	Environment string `json:"environment"`
	// From is the environment the dump is from, when it says.
	From     string        `json:"from,omitempty"`
	Tables   int           `json:"tables"`
	Bytes    int64         `json:"bytes"`
	URLs     int           `json:"urls"`
	Undo     bool          `json:"undo"`
	Duration time.Duration `json:"duration_ns"`
	Warnings []string      `json:"warnings,omitempty"`
}

// ImportDB replaces site s's database with a dump: one ExportDB made, or
// any other. domain is the domain another's URLs are on ("" leaves them).
func ImportDB(ctx context.Context, f *app.Factory, e *config.Environment, s config.Site, domain string, in io.Reader, progress ContentProgress) (*DBImported, error) {
	start := f.Now()
	req, err := importRequest(f, e, s)
	if err != nil {
		return nil, err
	}
	req.Domain = domain
	sess, srv, err := f.Session(ctx, e, app.Admin)
	if err != nil {
		return nil, err
	}
	counted := &countingReader{r: in, report: progress.Copied}
	swapping := false
	res, err := sess.Import(ctx, srv, *req, counted, watchSwap(progress.Event, &swapping))
	if err != nil {
		return nil, stopped(ctx, err, e, swapping)
	}
	d := &DBImported{Site: s.Name, Environment: e.Name, Tables: res.Tables, Bytes: counted.n, URLs: res.URLs, Undo: res.Undo,
		Duration: f.Now().Sub(start), Warnings: append(unknownDomains(res), res.Warnings...)}
	switch {
	case res.From != nil:
		d.From = res.From.Environment
		if domain != "" {
			d.Warnings = append(d.Warnings, "--from-domain wasn't needed: trellis made the dump, so it says where it's from ("+res.From.Domain+")")
		}
	case domain == "":
		d.Warnings = append(d.Warnings, "the dump doesn't say which domain it's from, so its URLs are as they were (--from-domain changes them)")
	}
	return d, nil
}

// DBUndone is what undoing an import reports.
type DBUndone struct {
	Site        string   `json:"site"`
	Environment string   `json:"environment"`
	Tables      int      `json:"tables"`
	Warnings    []string `json:"warnings,omitempty"`
}

// UndoImport goes back to what site s's database had before the last pull
// or import. Undoing again returns to it.
func UndoImport(ctx context.Context, f *app.Factory, e *config.Environment, s config.Site, progress ContentProgress) (*DBUndone, error) {
	db, err := dbServer(f, e, s, true)
	if err != nil {
		return nil, err
	}
	sess, srv, err := f.Session(ctx, e, app.Admin)
	if err != nil {
		return nil, err
	}
	res, err := sess.Undo(ctx, srv, content.UndoRequest{Database: s.DBName(), Server: db, Site: s.Name, Flush: imports(s).Flush}, progress.Event)
	if err != nil {
		return nil, err
	}
	return &DBUndone{Site: s.Name, Environment: e.Name, Tables: res.Tables, Warnings: res.Warnings}, nil
}

// imports is the site type's part of an import.
func imports(s config.Site) stack.Import {
	if i, ok := stacks.Get(s.Type).(stack.Importer); ok {
		return i.Import(s)
	}
	return stack.Import{}
}

func importRequest(f *app.Factory, e *config.Environment, s config.Site) (*content.ImportRequest, error) {
	db, err := dbServer(f, e, s, true)
	if err != nil {
		return nil, err
	}
	i := imports(s)
	return &content.ImportRequest{
		Database: s.DBName(), Server: db, To: place(e, s),
		Uses: i.Uses, Hide: i.Hide, Commands: append([]release.Command(nil), i.Commands...), Flush: i.Flush,
	}, nil
}

func origin(e *config.Environment, s config.Site, now time.Time) content.Origin {
	return content.Origin{Site: s.Name, Environment: e.Name, Type: s.Type, Domain: s.Domain, Redirects: s.Redirects,
		Multisite: multisite(s), Time: now.UTC().Truncate(time.Second)}
}

func place(e *config.Environment, s config.Site) content.Place {
	return content.Place{Site: s.Name, Environment: e.Name, Type: s.Type, Domain: s.Domain, Scheme: stack.Scheme(s), Multisite: multisite(s)}
}

func multisite(s config.Site) string {
	if !s.Multisite.Enabled {
		return ""
	}
	return s.Multisite.Mode
}

// dbServer is how to log in to site s's database: nil on the server
// itself, as root. An external one's needs its admin to import (to create
// the copy's database), and otherwise the site's own user will do.
func dbServer(f *app.Factory, e *config.Environment, s config.Site, admin bool) (*mariadb.Server, error) {
	db := e.Database
	if db == nil {
		return nil, nil
	}
	if db.Admin != nil {
		c, err := f.Compile(e.Name)
		if err != nil {
			return nil, err
		}
		for i := range c.Manifest.Resources {
			r := &c.Manifest.Resources[i]
			if r.Kind == mariadb.KindDatabase {
				var spec mariadb.DatabaseSpec
				if r.DecodeSpec(&spec) == nil && spec.Name == s.DBName() {
					return spec.Server, nil
				}
			}
		}
		return nil, fmt.Errorf("%s has no database %s", e.Name, s.DBName())
	}
	if admin {
		return nil, app.Errorf("%s's database is external (%s), and replacing it needs its admin: the copy goes into a database of its own first", e.Name, db.Host).
			WithHint("set environments.%s.database.admin in trellis.yml", e.Name)
	}
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	doc, file, err := p.LoadSecrets(e.Name, f.Keys())
	if err != nil {
		return nil, err
	}
	password, ok := doc.Get("sites", s.Name, "db_password")
	if !ok {
		return nil, app.Errorf("%s has no sites.%s.db_password", file.Path, s.Name).WithHint("run `trellis secrets init %s`", e.Name)
	}
	return &mariadb.Server{Host: db.Host, Port: db.Port, User: s.DBUser(), Password: password, TLS: db.UsesTLS()}, nil
}

// counter counts what's written.
type counter struct {
	w      io.Writer
	n      int64
	report func(int64)
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if c.report != nil {
		c.report(c.n)
	}
	return n, err
}

// countingReader counts what's read.
type countingReader struct {
	r      io.Reader
	n      int64
	report func(int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.report != nil {
		c.report(c.n)
	}
	return n, err
}
