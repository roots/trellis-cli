package content

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/mariadb"
	"github.com/roots/trellis-cli/v2/internal/release"
	"github.com/roots/trellis-cli/v2/internal/rewrite"
)

// ImportRequest is a database to import, which follows as a stream.
type ImportRequest struct {
	Database string             `json:"database"`
	Server   *manifest.DBServer `json:"server,omitempty"`
	To       Place              `json:"to"`
	// Domain is the domain a dump from elsewhere has its URLs on.
	Domain string `json:"domain,omitempty"`
	// Uses is shell that prints which database the site's code uses, to
	// make sure Commands change the copy.
	Uses string `json:"uses,omitempty"`
	// Hide are files of the site's code that Commands run without: what
	// remembers the live database (a persistent object cache).
	Hide []string `json:"hide,omitempty"`
	// Commands run on the copy before it goes live, as web in the site's
	// current code.
	Commands []release.Command `json:"commands,omitempty"`
	// Flush runs once the copy is live.
	Flush []release.Command `json:"flush,omitempty"`
	Env   []string          `json:"env,omitempty"` // for Commands
}

// Imported is what an import did.
type Imported struct {
	// From is where the dump is from, when it says.
	From   *Origin `json:"from,omitempty"`
	Tables int     `json:"tables"`
	// URLs is how many were changed.
	URLs int `json:"urls"`
	// Unknown are a multisite's domains that weren't changed.
	Unknown []string `json:"unknown,omitempty"`
	// Undo reports that there was something to go back to.
	Undo     bool     `json:"undo"`
	Warnings []string `json:"warnings,omitempty"`
}

// importUser can only reach the incoming database.
const importUser = "trellis_import"

// Import replaces a site's database with the dump in. Until everything in
// it is ready the site keeps using what it has; if anything fails, or ctx
// ends, that's all that happened.
func Import(ctx context.Context, h host.Host, r ImportRequest, in io.Reader, log Log) (*Imported, error) {
	if err := validName(r.To.Site); err != nil {
		return nil, err
	}
	dbs, err := inspect(ctx, h, r.Server, r.Database)
	if err != nil {
		return nil, err
	}
	live := dbs[0]
	if !live.exists {
		return nil, fmt.Errorf("%s has no database %s yet: apply %s first", r.To.Environment, r.Database, r.To.Environment)
	}
	if err := live.movable("the database " + live.name); err != nil {
		return nil, err
	}
	commands, err := runnable(h, r)
	if err != nil {
		return nil, err
	}

	// A database of its own, and a user for it alone. A dump is SQL: this
	// one can't touch anything else, whatever it says.
	incoming := Incoming(r.Database)
	password := rand.Text()
	from := "localhost"
	if r.Server != nil {
		from = "%"
	}
	account := mariadb.String(importUser) + "@" + mariadb.String(from)
	clean := drop(incoming) + "DROP USER IF EXISTS " + account + ";\n"
	grant := "GRANT ALL PRIVILEGES ON " + strings.ReplaceAll(mariadb.Ident(incoming), "_", `\_`) + ".* TO " + account + ";\n"
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		_, _ = h.Run(ctx, mariadb.Cmd(r.Server, clean))
	}()
	_, err = h.Run(ctx, mariadb.Cmd(r.Server, clean+mariadb.CreateDatabase(incoming)+
		"CREATE USER "+account+" IDENTIFIED BY "+mariadb.String(password)+";\n"+grant))
	if err != nil {
		return nil, err
	}
	login := &manifest.DBServer{User: importUser, Password: password}
	if r.Server != nil {
		s := *r.Server
		s.User, s.Password = importUser, password
		login = &s
	}

	res := &Imported{}
	if err := load(ctx, h, r, login, incoming, in, res); err != nil {
		return nil, err
	}
	if dbs, err = inspect(ctx, h, r.Server, incoming); err != nil {
		return nil, err
	}
	if err := dbs[0].movable("the dump"); err != nil {
		return nil, err
	}
	if len(dbs[0].tables) == 0 {
		return nil, errors.New("the dump has no tables")
	}

	for _, c := range commands {
		log(c.Name, "")
		cmd := onCopy(r, c, incoming, password)
		out, err := h.Run(ctx, cmd)
		err = brief(cmd, err)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case c.Optional:
			err = fmt.Errorf("%s: %w%s", c.Name, err, trim(out))
			res.Warnings = append(res.Warnings, err.Error())
		default:
			return nil, fmt.Errorf("%s: %w%s (the site is unchanged)", c.Name, err, trim(out))
		}
	}

	// Commands may have added or removed tables.
	prev := Previous(r.Database)
	if dbs, err = inspect(ctx, h, r.Server, r.Database, incoming); err != nil {
		return nil, err
	}
	live, next := dbs[0], dbs[1]
	for _, d := range dbs {
		if err := d.movable("the database " + d.name); err != nil {
			return nil, err
		}
	}
	if len(next.tables) == 0 {
		return nil, errors.New("the import was left without tables")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// From here it's one statement, which a disconnect doesn't stop.
	ctx = context.WithoutCancel(ctx)
	log(SwapStep, strconv.Itoa(len(next.tables))+" tables")
	sql := drop(prev)
	var moves []string
	if len(live.tables) > 0 {
		sql += mariadb.CreateDatabase(prev)
		moves = renames(live.tables, r.Database, prev)
	}
	moves = append(moves, renames(next.tables, incoming, r.Database)...)
	if _, err := h.Run(ctx, mariadb.Cmd(r.Server, sql+rename(moves))); err != nil {
		return nil, busy(err)
	}
	res.Tables, res.Undo = len(next.tables), len(live.tables) > 0
	res.Warnings = append(res.Warnings, flush(ctx, h, r.To.Site, r.Flush, log)...)
	return res, nil
}

// load reads the dump into the incoming database.
func load(ctx context.Context, h host.Host, r ImportRequest, login *manifest.DBServer, incoming string, in io.Reader, res *Imported) error {
	br := bufio.NewReaderSize(in, 64<<10)
	magic, err := br.Peek(4)
	if err != nil && len(magic) == 0 {
		if err == io.EOF {
			err = errors.New("the dump is empty")
		}
		return err
	}
	read := func(sql io.Reader) error { return loadSQL(ctx, h, r, login, incoming, sql, res) }
	switch {
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return pipe(ctx, h, host.Cmd{Argv: []string{"zstd", "-q", "-d", "-c"}, In: br}, "the dump is cut off or damaged", read)
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		return pipe(ctx, h, host.Cmd{Argv: []string{"gzip", "-d", "-c"}, In: br}, "the dump is cut off or damaged", read)
	}
	return read(br)
}

func loadSQL(ctx context.Context, h host.Host, r ImportRequest, login *manifest.DBServer, incoming string, in io.Reader, res *Imported) error {
	sql := bufio.NewReaderSize(in, 64<<10)
	var rules rewrite.Rules
	if p, _ := sql.Peek(len(headerPrefix)); string(p) == headerPrefix {
		line, err := sql.ReadString('\n')
		if err != nil {
			return cut(err)
		}
		if res.From, err = parseHeader(line); err != nil {
			return err
		}
	}
	var err error
	switch {
	case res.From != nil:
		if rules, err = Rules(*res.From, r.To); err != nil {
			return err
		}
		if err := room(ctx, h, r.Server, res.From.Bytes); err != nil {
			return err
		}
	case r.Domain != "":
		if rules, err = Rules(Origin{Domain: r.Domain, Multisite: r.To.Multisite}, r.To); err != nil {
			return err
		}
	}
	start, _ := sql.Peek(2048)
	// What mariadb-dump and mysqldump write ends by saying so.
	ends := res.From != nil || bytes.Contains(start, []byte("-- MariaDB dump")) || bytes.Contains(start, []byte("-- MySQL dump"))
	end := &tail{r: sql}

	args, env := logIn(login)
	argv := append([]string{"mariadb", "--sandbox", "--binary-mode", "--batch", "--default-character-set=utf8mb4", "--max-allowed-packet=1G"}, args...)
	rw := rewrite.New(rules)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := rw.Copy(pw, end)
		_ = pw.CloseWithError(err)
		done <- err
	}()
	set := "SET foreign_key_checks = 0, unique_checks = 0; "
	if res.From != nil {
		set += "\n" // in the header's place, so errors' line numbers are the dump's
	}
	cmd := host.Cmd{Argv: append(argv, "--", incoming), Env: env, In: io.MultiReader(strings.NewReader(set), pr)}
	_, err = h.Run(ctx, cmd)
	_ = pr.CloseWithError(errors.New("nothing reads it any more"))
	if err != nil {
		return explain(brief(cmd, err))
	}
	if err := <-done; err != nil {
		return err
	}
	if ends && !bytes.Contains(end.last, []byte("-- Dump completed")) {
		return cut(io.ErrUnexpectedEOF)
	}
	res.URLs, res.Unknown = rw.URLs, rw.Unknown
	return nil
}

// logIn is mariadb.Login, also for a user on the local server.
func logIn(s *manifest.DBServer) (args, env []string) {
	if s.Host != "" {
		return mariadb.Login(s)
	}
	return []string{"--user=" + s.User}, []string{"MYSQL_PWD=" + s.Password}
}

func cut(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("the dump is cut off: it ends in the middle")
	}
	return err
}

// explain says what's wrong with a dump, without the statement MariaDB
// repeats before it (thousands of rows, often).
func explain(err error) error {
	i := strings.LastIndex(err.Error(), "\nERROR ")
	if i >= 0 {
		err = briefError{err.Error()[i+1:], err}
	}
	switch msg := err.Error(); {
	case strings.Contains(msg, "ERROR 1227"):
		return fmt.Errorf("the dump needs privileges an import doesn't have: it creates triggers, views or routines as another user, or changes server settings: %w", err)
	case strings.Contains(msg, "ERROR 1044"):
		return fmt.Errorf("the dump names a database of its own (CREATE DATABASE or USE); export it without them: %w", err)
	}
	return err
}

const tailSize = 512

// tail remembers the end of what it reads.
type tail struct {
	r    io.Reader
	last []byte
}

func (t *tail) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if t.last = append(t.last, p[max(0, n-tailSize):n]...); len(t.last) > tailSize {
		t.last = append(t.last[:0], t.last[len(t.last)-tailSize:]...)
	}
	return n, err
}

// room checks there's disk for another copy of a database this big: a full
// disk stops the sites too.
func room(ctx context.Context, h host.Host, server *manifest.DBServer, size int64) error {
	if server != nil || size == 0 {
		return nil
	}
	out, err := h.Run(ctx, host.Cmd{Argv: []string{"df", "-B1", "--output=avail", "/var/lib/mysql"}})
	if err != nil {
		return nil // what an import needs isn't known exactly anyway
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return nil
	}
	free, err := strconv.ParseInt(f[len(f)-1], 10, 64)
	if need := size + size/4 + 512<<20; err == nil && free < need {
		return fmt.Errorf("not enough disk: the copy needs about %s and the server has %s free", gib(need), gib(free))
	}
	return nil
}

func gib(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/(1<<30)) }

func current(site string) string { return path.Join(release.Root, site, "current") }

// runnable are the commands that can run: none without the site's code, an
// error if one is the site's own.
func runnable(h host.Host, r ImportRequest) ([]release.Command, error) {
	if len(r.Commands) == 0 {
		return nil, nil
	}
	if fi, err := h.Stat(current(r.To.Site), false); err == nil && fi.Exists {
		return r.Commands, nil
	}
	for _, c := range r.Commands {
		if !c.Optional {
			return nil, fmt.Errorf("%s needs the site's code, and %s has no release yet: deploy it first", c.Name, r.To.Environment)
		}
	}
	return nil, nil
}

// hide runs a command as web without some of its files: empty ones are
// mounted over them, for this command alone.
const hide = `set -e
while [ "$1" != -- ]; do
  if [ -e "$1" ]; then e=$(mktemp); chmod 0644 "$e"; mount --bind "$e" "$1"; rm -f "$e"; fi
  shift
done
shift
exec runuser -u web -- "$@"`

// onCopy runs c in the site's code, with the copy as its database.
func onCopy(r ImportRequest, c release.Command, db, password string) host.Cmd {
	env := append([]string{
		"HOME=/home/web", "TRELLIS_SITE=" + r.To.Site, "TRELLIS_ENV=" + r.To.Environment,
		// These win over .env's. An empty DATABASE_URL is none: it would
		// win over them.
		"DATABASE_URL=", "DB_NAME=" + db, "DB_USER=" + importUser, "DB_PASSWORD=" + password,
	}, r.Env...)
	cmd := release.Cmd(c, current(r.To.Site), env)
	if r.Uses != "" {
		cmd.Argv = append([]string{"/bin/sh", "-c", check, "sh", db, r.Uses}, cmd.Argv...)
	}
	// Stopping it stops all that it started (--pid, --kill-child).
	argv := append([]string{"unshare", "--mount", "--pid", "--fork", "--kill-child", "--mount-proc", "--", "/bin/sh", "-c", hide, "sh"}, r.Hide...)
	cmd.Argv = append(append(argv, "--"), cmd.Argv...)
	return cmd
}

// check runs a command only if the site's code would use database $1 for
// it: $2 prints the one it uses.
const check = `db=$1; used=$(sh -c "$2" </dev/null) || { echo "the site's code doesn't load, so nothing can run in it" >&2; exit 1; }
[ "$used" = "$db" ] || { echo "the site's code uses $used, whatever DB_NAME in the environment says, so this would change the live database" >&2; exit 1; }
shift 2
exec "$@"`

// flush runs commands in the site's code, once its database has changed.
func flush(ctx context.Context, h host.Host, site string, commands []release.Command, log Log) []string {
	var warnings []string
	if fi, err := h.Stat(current(site), false); err != nil || !fi.Exists {
		return nil
	}
	for _, c := range commands {
		log(c.Name, "")
		cmd := release.Cmd(c, current(site), []string{"HOME=/home/web"})
		cmd.Argv = append([]string{"runuser", "-u", "web", "--"}, cmd.Argv...)
		if out, err := h.Run(ctx, cmd); err != nil {
			err = fmt.Errorf("%s: %w%s", c.Name, brief(cmd, err), trim(out))
			warnings = append(warnings, err.Error())
		}
	}
	return warnings
}

// brief is a command's failure without its command line, which is mostly
// this package's.
func brief(cmd host.Cmd, err error) error {
	if err == nil {
		return nil
	}
	return briefError{strings.TrimPrefix(err.Error(), strings.Join(cmd.Argv, " ")+": "), err}
}

type briefError struct {
	msg string
	err error
}

func (e briefError) Error() string { return e.msg }
func (e briefError) Unwrap() error { return e.err }

func trim(out []byte) string {
	if s := strings.TrimSpace(string(out)); s != "" {
		return ": " + s
	}
	return ""
}
