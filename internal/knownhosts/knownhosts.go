// Package knownhosts keeps the project's known_hosts file (trellis/known_hosts):
// the host keys of its servers. It's committed, and ssh reads it as a global
// known hosts file, so every connection checks them strictly: a first
// connection from a new laptop, and CI, whose runners start with nothing.
// Host keys aren't secret.
package knownhosts

import (
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// FileName is the file, beside trellis.yml.
const FileName = "known_hosts"

const header = `# The host keys of this project's servers: ssh checks them on every
# connection, CI's too. trellis ci github adds a server's. They aren't secret.
`

// Host is how known_hosts names a server: host, or [host]:port when the port
// isn't 22.
func Host(host string, port int) string {
	if port == 0 || port == 22 {
		return host
	}
	return "[" + host + "]:" + strconv.Itoa(port)
}

// Set replaces host's keys in a known_hosts file (nil: a new one) with keys,
// which are public key lines (type, key and an optional comment), and returns
// the file. Other hosts' lines stay as they are.
func Set(file []byte, host string, keys []string) ([]byte, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("no host keys for %s", host)
	}
	var lines []string
	if len(file) == 0 {
		lines = strings.Split(strings.TrimRight(header, "\n"), "\n")
	}
	for _, line := range strings.Split(strings.TrimRight(string(file), "\n"), "\n") {
		if line = strings.TrimRight(line, "\r"); line == "" && len(file) == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], "@") {
			lines = append(lines, line)
			continue
		}
		var names []string
		for _, name := range strings.Split(fields[0], ",") {
			if name != host {
				names = append(names, name)
			}
		}
		switch {
		case len(names) == 0:
			// Only host's: replaced below.
		case len(names) < len(strings.Split(fields[0], ",")):
			lines = append(lines, strings.Join(names, ",")+" "+strings.Join(fields[1:], " "))
		default:
			lines = append(lines, line)
		}
	}
	for _, k := range keys {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k))
		if err != nil {
			return nil, fmt.Errorf("%s's host key %q: %w", host, k, err)
		}
		lines = append(lines, host+" "+strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))))
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

// Option is the ssh -o option that adds path to the global known hosts
// files, before the system's own. A path ssh can't quote gives "".
func Option(path string) string {
	if strings.ContainsAny(path, "\"\n") {
		return ""
	}
	return `GlobalKnownHostsFile="` + path + `" /etc/ssh/ssh_known_hosts /etc/ssh/ssh_known_hosts2`
}
