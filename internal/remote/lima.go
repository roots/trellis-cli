package remote

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// LimaVM is how to reach a local Lima VM over SSH.
type LimaVM struct {
	Port int
	User string // Lima's default user, which has passwordless sudo
	Key  string // Lima's SSH identity
}

// Options are the ssh options for connecting to the VM. Host keys aren't
// recorded: Lima VMs come and go on reused ports.
func (v LimaVM) Options() []string {
	return []string{
		"IdentityFile=" + v.Key,
		"IdentitiesOnly=yes",
		"UserKnownHostsFile=/dev/null",
		"StrictHostKeyChecking=no",
		"LogLevel=ERROR",
	}
}

// Lima looks up a running Lima VM by name.
func Lima(ctx context.Context, x Exec, name string) (LimaVM, error) {
	var out, errb bytes.Buffer
	if err := x.Run(ctx, []string{"limactl", "list", name, "--format", "{{.Status}} {{.SSHLocalPort}} {{.Dir}}"}, nil, &out, &errb); err != nil {
		return LimaVM{}, fmt.Errorf("limactl list %s: %w: %s", name, err, strings.TrimSpace(errb.String()))
	}
	f := strings.Fields(out.String())
	if len(f) != 3 {
		return LimaVM{}, fmt.Errorf("there's no Lima VM named %q", name)
	}
	port, _ := strconv.Atoi(f[1])
	return LimaAt(ctx, x, name, f[0], port, f[2])
}

// LimaAt is how to reach a VM from what limactl list says about it: its
// status, SSH port and directory.
func LimaAt(ctx context.Context, x Exec, name, status string, port int, dir string) (LimaVM, error) {
	if status != "Running" {
		return LimaVM{}, fmt.Errorf("the Lima VM %s is %s", name, strings.ToLower(status))
	}
	if port == 0 {
		return LimaVM{}, fmt.Errorf("Lima VM %s has no SSH port", name)
	}
	// Instances live in $LIMA_HOME/<name>; the key in $LIMA_HOME/_config.
	vm := LimaVM{Port: port, Key: filepath.Join(filepath.Dir(dir), "_config", "user")}
	// Lima writes the VM's user into its ssh.config when it starts it; only
	// without one is the VM asked (a round trip into it).
	if vm.User = sshConfigUser(filepath.Join(dir, "ssh.config")); vm.User == "" {
		var out, errb bytes.Buffer
		if err := x.Run(ctx, []string{"limactl", "shell", name, "whoami"}, nil, &out, &errb); err != nil {
			return LimaVM{}, fmt.Errorf("limactl shell %s whoami: %w", name, err)
		}
		vm.User = strings.TrimSpace(out.String())
	}
	return vm, nil
}

// sshConfigUser reads the User line of an ssh_config file, or "".
func sshConfigUser(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && strings.EqualFold(f[0], "User") {
			return f[1]
		}
	}
	return ""
}
