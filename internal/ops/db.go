package ops

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
)

// MariaDBSocket is where a server's own MariaDB listens.
const MariaDBSocket = "/run/mysqld/mysqld.sock"

// DBTunnel is how to reach a site's database through a tunnel.
type DBTunnel struct {
	Site     string `json:"site"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Database string `json:"database"`
	// TLS is set for an external database, which expects TLS: the
	// tunnel carries it, but the certificate names the database's host,
	// not 127.0.0.1.
	TLS bool `json:"tls,omitempty"`
}

// firstTunnelPort is where tunnel ports start: 3306 is often a local
// MySQL's. Ports stay the same from one tunnel to the next, so SQL apps'
// saved connections keep working.
const firstTunnelPort = 3307

// OpenDBTunnel forwards a port on this machine to site s's database on
// e's server, over SSH. Once the port accepts connections it calls ready
// with how to connect, then holds the tunnel until ctx ends (Ctrl-C).
// port 0 is the first free one from 3307.
func OpenDBTunnel(ctx context.Context, f *app.Factory, e *config.Environment, s config.Site, port int, ready func(DBTunnel)) error {
	p, err := f.Project()
	if err != nil {
		return err
	}
	doc, file, err := p.LoadSecrets(e.Name, f.Keys())
	if err != nil {
		return err
	}
	password, ok := doc.Get("sites", s.Name, "db_password")
	if !ok {
		return app.Errorf("%s has no sites.%s.db_password", file.Path, s.Name).WithHint("run `trellis secrets init %s`", e.Name)
	}
	if port, err = tunnelPort(port); err != nil {
		return err
	}
	remote := MariaDBSocket
	if db := e.Database; db != nil {
		remote = net.JoinHostPort(db.Host, strconv.Itoa(db.Port))
	}
	ep, err := f.Endpoint(ctx, e, app.Admin)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	local := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	done := make(chan error, 1)
	go func() { done <- ep.SSH.Forward(ctx, ep.Target, local, remote, f.IO.ErrOut) }()

	// Ready once the port answers: ssh has logged in and is forwarding.
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case err := <-done:
			return fmt.Errorf("the tunnel to %s: %w", f.ServerLabel(e), err)
		case <-ctx.Done():
			return nil
		default:
		}
		if c, err := net.DialTimeout("tcp", local, 200*time.Millisecond); err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the tunnel to %s isn't up after 20s", f.ServerLabel(e))
		}
		time.Sleep(50 * time.Millisecond)
	}
	ready(DBTunnel{Site: s.Name, Host: "127.0.0.1", Port: port, User: s.DBUser(), Password: password, Database: s.DBName(), TLS: e.Database != nil && e.Database.UsesTLS()})

	select {
	case <-ctx.Done(): // Ctrl-C: ssh is stopped with it
		<-done
		return nil
	case err := <-done:
		if ctx.Err() != nil || err == nil {
			return nil
		}
		return fmt.Errorf("the tunnel to %s closed: %w", f.ServerLabel(e), err)
	}
}

// tunnelPort checks a chosen port is free, or finds the first free one
// from firstTunnelPort.
func tunnelPort(port int) (int, error) {
	free := func(p int) bool {
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err != nil {
			return false
		}
		_ = l.Close()
		return true
	}
	if port != 0 {
		if !free(port) {
			return 0, app.Errorf("port %d is in use on this machine", port).WithHint("pick another with --port, or leave it out for the first free one")
		}
		return port, nil
	}
	for p := firstTunnelPort; p < firstTunnelPort+100; p++ {
		if free(p) {
			return p, nil
		}
	}
	return 0, errors.New("no free port from 3307 to 3406 for the tunnel")
}
