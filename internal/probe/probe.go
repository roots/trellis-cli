// Package probe looks at sites from this machine: what their domains
// resolve to, and what a request to a server answers.
package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// Net is the network as this machine sees it.
type Net interface {
	// LookupHost resolves name as this machine does (/etc/hosts too).
	LookupHost(ctx context.Context, name string) ([]string, error)
	// Get requests rawURL from the server at address (an IP), whatever
	// the URL's host resolves to, and doesn't follow redirects.
	Get(ctx context.Context, rawURL, address string) Response
}

// Response is what a server answered.
type Response struct {
	Status   int
	Location string
	// Duration is the time to the response's headers, connecting
	// included.
	Duration time.Duration
	// Certificates are the chain the server sent, unverified.
	Certificates []*x509.Certificate
	Err          error
}

// System is the real network.
type System struct {
	// UserAgent identifies the requests.
	UserAgent string
}

func (System) LookupHost(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupHost(ctx, name)
}

func (s System) Get(ctx context.Context, rawURL, address string) Response {
	u, err := url.Parse(rawURL)
	if err != nil {
		return Response{Err: err}
	}
	port := "80"
	if u.Scheme == "https" {
		port = "443"
	}
	var certs []*x509.Certificate
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, net.JoinHostPort(address, port))
			},
			TLSClientConfig: &tls.Config{
				ServerName: u.Hostname(),
				// The chain is verified by the caller, which knows which
				// roots apply; a failure here would hide what was served.
				InsecureSkipVerify: true, //nolint:gosec
				VerifyConnection: func(cs tls.ConnectionState) error {
					certs = cs.PeerCertificates
					return nil
				},
			},
			TLSHandshakeTimeout: 5 * time.Second,
			DisableKeepAlives:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Response{Err: err}
	}
	if s.UserAgent != "" {
		req.Header.Set("User-Agent", s.UserAgent)
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the method and URL
		}
		return Response{Err: err, Certificates: certs, Duration: time.Since(start)}
	}
	d := time.Since(start)
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	return Response{Status: resp.StatusCode, Location: resp.Header.Get("Location"), Duration: d, Certificates: certs}
}
