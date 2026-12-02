// Package sshkey finds your public SSH keys, for trellis new and init to
// make you the project's admin.
package sshkey

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Key is a public SSH key.
type Key struct {
	// Line is the key as authorized_keys has it: type, key and comment.
	Line        string `json:"key"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"` // SHA256:…
	Comment     string `json:"comment,omitempty"`
	// File is the private key's path when the key is an identity file
	// (its .pub beside it).
	File string `json:"file,omitempty"`
	// Agent reports that your SSH agent has the key.
	Agent bool `json:"agent,omitempty"`
}

// Parse parses one authorized_keys line.
func Parse(line string) (Key, error) {
	pub, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return Key{}, fmt.Errorf("not an SSH public key: %w", err)
	}
	k := Key{Type: pub.Type(), Fingerprint: ssh.FingerprintSHA256(pub), Comment: comment}
	k.Line = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	if comment != "" {
		k.Line += " " + comment
	}
	return k, nil
}

// Blob is the key without its comment, to compare keys by.
func Blob(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 {
		return line
	}
	return f[0] + " " + f[1]
}

// Exec runs a local process (remote.OSExec, or a fake in tests).
type Exec interface {
	Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// probeHost is the host ssh -G resolves settings for: one that matches only
// your config's catch-all blocks, as a new server would.
const probeHost = "trellis-new-server.invalid"

// Find lists the keys ssh would offer a new server: your identity files'
// (ssh -G) and your SSH agent's (SSH_AUTH_SOCK, or the IdentityAgent
// your config sets, such as 1Password's), each once. Nothing found is not
// an error.
func Find(ctx context.Context, x Exec, home string) []Key {
	files, agent := sshConfig(ctx, x, home)
	var keys []Key
	add := func(k Key) {
		for i := range keys {
			if Blob(keys[i].Line) == Blob(k.Line) {
				keys[i].Agent = keys[i].Agent || k.Agent
				return
			}
		}
		keys = append(keys, k)
	}
	for _, f := range files {
		b, err := os.ReadFile(f + ".pub")
		if err != nil {
			continue
		}
		line, _, _ := strings.Cut(string(b), "\n")
		k, err := Parse(line)
		if err != nil {
			continue
		}
		k.File = f
		add(k)
	}
	if agent == "none" {
		return keys
	}
	argv := []string{"ssh-add", "-L"}
	if agent != "" && agent != "SSH_AUTH_SOCK" {
		argv = append([]string{"env", "SSH_AUTH_SOCK=" + agent}, argv...)
	}
	var out bytes.Buffer
	// ssh-add exits 1 with no keys and 2 without an agent: either way,
	// there's nothing more to offer.
	_ = x.Run(ctx, argv, nil, &out, io.Discard)
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		if k, err := Parse(sc.Text()); err == nil {
			k.Agent = true
			add(k)
		}
	}
	return keys
}

// defaultFiles are ssh's identity files when ssh -G can't say.
var defaultFiles = []string{"id_rsa", "id_ecdsa", "id_ecdsa_sk", "id_ed25519", "id_ed25519_sk"}

// sshConfig asks ssh -G which identity files and agent a new server
// would get.
func sshConfig(ctx context.Context, x Exec, home string) (files []string, agent string) {
	var out bytes.Buffer
	if err := x.Run(ctx, []string{"ssh", "-G", probeHost}, nil, &out, io.Discard); err != nil {
		for _, f := range defaultFiles {
			files = append(files, filepath.Join(home, ".ssh", f))
		}
		return files, ""
	}
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		key, value, _ := strings.Cut(sc.Text(), " ")
		switch strings.ToLower(key) {
		case "identityfile":
			files = append(files, expand(value, home))
		case "identityagent":
			agent = expand(value, home)
		}
	}
	return files, agent
}

// expand resolves ~ and %d (your home directory) in a path from ssh -G.
func expand(p, home string) string {
	p = strings.Trim(strings.TrimSpace(p), `"`)
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		p = filepath.Join(home, rest)
	}
	return strings.ReplaceAll(p, "%d", home)
}
