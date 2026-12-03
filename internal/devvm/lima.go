// Package devvm runs the development VM: a Lima VM with each site's files
// mounted where the server serves them from, and an /etc/hosts block so
// the sites' domains reach it.
package devvm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/remote"
)

// Name is the development VM's name: trellis-<the first site>.
func Name(e *config.Environment) string {
	if len(e.Sites) == 0 {
		return "trellis"
	}
	return "trellis-" + e.Sites[0].Name
}

// Mount is a directory of your machine in the VM.
type Mount struct {
	Location   string `json:"location" yaml:"location"`
	MountPoint string `json:"mountPoint" yaml:"mountPoint"`
	Writable   bool   `json:"writable" yaml:"writable"`
}

// VM is what the development VM should be.
type VM struct {
	Name string
	// OS is server.os, which names Lima's template (e.g. ubuntu-24.04).
	OS     string
	Mounts []Mount
}

// Desired is the VM for development e of the project at root: each site's
// source mounted at /srv/www/<site>/current, where the server serves it.
func Desired(name string, e *config.Environment, root string) VM {
	vm := VM{Name: name, OS: e.Server.OS}
	for _, s := range e.Sites {
		src := s.Source
		if !filepath.IsAbs(src) {
			src = filepath.Join(root, src)
		}
		vm.Mounts = append(vm.Mounts, Mount{Location: filepath.Clean(src), MountPoint: "/srv/www/" + s.Name + "/current", Writable: true})
	}
	return vm
}

// limaConfig is the part of lima.yaml Trellis sets; Lima's image list for
// the OS fills in the rest. Only the image list: Lima's full templates also
// mount your home directory and /tmp/lima into the VM.
type limaConfig struct {
	Base       string    `yaml:"base"`
	VMType     string    `yaml:"vmType"`
	MountType  string    `yaml:"mountType"`
	Mounts     []Mount   `yaml:"mounts"`
	Networks   []network `yaml:"networks"`
	SSH        sshConfig `yaml:"ssh"`
	Containerd struct {
		System bool `yaml:"system"`
		User   bool `yaml:"user"`
	} `yaml:"containerd"`
}

type network struct {
	VZNAT bool `yaml:"vzNAT"`
}

type sshConfig struct {
	ForwardAgent bool `yaml:"forwardAgent"`
}

// Config is the VM's lima.yaml: Apple's virtualization (macOS 13+) with
// virtiofs mounts, and a vzNAT network, which gives the VM an address your
// machine reaches (for /etc/hosts).
func (vm VM) Config() ([]byte, error) {
	c := limaConfig{
		Base:      "template://_images/" + vm.OS,
		VMType:    "vz",
		MountType: "virtiofs",
		Mounts:    vm.Mounts,
		Networks:  []network{{VZNAT: true}},
		SSH:       sshConfig{ForwardAgent: true},
	}
	return yaml.Marshal(c)
}

// Lima runs limactl.
type Lima struct {
	Exec remote.Exec
	// Out receives limactl's progress (creating and starting take a while).
	Out io.Writer
}

// Instance is a Lima VM, as `limactl list --json` reports it.
type Instance struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	Dir          string `json:"dir"`
	SSHLocalPort int    `json:"sshLocalPort"`
	Network      []struct {
		MACAddress string `json:"macAddress"`
		Interface  string `json:"interface"`
	} `json:"network"`
	Config struct {
		Mounts []Mount `json:"mounts"`
	} `json:"config"`
}

// Running reports whether the VM is running.
func (i *Instance) Running() bool { return i.Status == "Running" }

// MountsMatch reports whether the VM mounts exactly vm's sites (mounts
// elsewhere than /srv/www/ are yours, and don't count).
func (i *Instance) MountsMatch(vm VM) bool {
	key := func(ms []Mount) []string {
		var out []string
		for _, m := range ms {
			if strings.HasPrefix(m.MountPoint, "/srv/www/") {
				out = append(out, fmt.Sprintf("%s %s %v", filepath.Clean(m.Location), m.MountPoint, m.Writable))
			}
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(key(i.Config.Mounts), key(vm.Mounts))
}

func (l Lima) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	var out, errOut bytes.Buffer
	argv := append([]string{"limactl"}, args...)
	if err := l.Exec.Run(ctx, argv, stdin, &out, &errOut); err != nil {
		return out.Bytes(), fmt.Errorf("limactl %s: %w: %s", args[0], err, lastLine(errOut.String()))
	}
	return out.Bytes(), nil
}

// progress runs a long limactl command, showing its output.
func (l Lima) progress(ctx context.Context, stdin io.Reader, args ...string) error {
	argv := append([]string{"limactl"}, args...)
	out := l.Out
	if out == nil {
		out = io.Discard
	}
	if err := l.Exec.Run(ctx, argv, stdin, out, out); err != nil {
		return fmt.Errorf("limactl %s: %w", args[0], err)
	}
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// Get returns the VM called name, or nil when there's none.
func (l Lima) Get(ctx context.Context, name string) (*Instance, error) {
	out, err := l.run(ctx, nil, "list", "--json")
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var i Instance
		if err := json.Unmarshal(sc.Bytes(), &i); err != nil {
			return nil, fmt.Errorf("limactl list: %w", err)
		}
		if i.Name == name {
			return &i, nil
		}
	}
	return nil, sc.Err()
}

// Create creates vm (stopped).
func (l Lima) Create(ctx context.Context, vm VM) error {
	cfg, err := vm.Config()
	if err != nil {
		return err
	}
	if err := l.progress(ctx, bytes.NewReader(cfg), "create", "--tty=false", "--name="+vm.Name, "-"); err != nil {
		return fmt.Errorf("%w (Lima may not know %s yet: upgrade it, or set server.os for development)", err, vm.OS)
	}
	return nil
}

// Start starts the VM called name.
func (l Lima) Start(ctx context.Context, name string) error {
	return l.progress(ctx, nil, "start", "--tty=false", name)
}

// Stop stops the VM called name.
func (l Lima) Stop(ctx context.Context, name string) error {
	return l.progress(ctx, nil, "stop", name)
}

// Delete deletes the (stopped) VM called name.
func (l Lima) Delete(ctx context.Context, name string) error {
	return l.progress(ctx, nil, "delete", name)
}

// SetMounts replaces a stopped VM's mounts with vm's.
func (l Lima) SetMounts(ctx context.Context, vm VM) error {
	b, err := json.Marshal(vm.Mounts)
	if err != nil {
		return err
	}
	_, err = l.run(ctx, nil, "edit", vm.Name, "--set", ".mounts = "+string(b))
	return err
}

var defaultRouteRe = regexp.MustCompile(`(?m)^default via \S+ dev (\S+) .*src ([0-9.]+)`)

// ipScript lists the VM's interfaces and routes, in one round trip.
const ipScript = "ip -o link show; echo ---; ip route show"

// IP is the VM's address on its vzNAT network, which your machine reaches.
func (l Lima) IP(ctx context.Context, i *Instance) (string, error) {
	out, err := l.run(ctx, nil, "shell", "--workdir", "/", i.Name, "sh", "-c", ipScript)
	if err != nil {
		return "", fmt.Errorf("the VM's address: %w", err)
	}
	links, routes, _ := strings.Cut(string(out), "---\n")
	// Lima renames the vzNAT interface to lima0, but on some images the
	// rename fails on first boot: find it by its MAC address then.
	dev := "lima0"
	for _, n := range i.Network {
		for _, line := range strings.Split(links, "\n") {
			if n.MACAddress != "" && strings.Contains(line, n.MACAddress) {
				if f := strings.Fields(line); len(f) > 1 {
					dev = strings.TrimSuffix(strings.SplitN(f[1], "@", 2)[0], ":")
				}
			}
		}
	}
	for _, m := range defaultRouteRe.FindAllStringSubmatch(routes, -1) {
		if m[1] == dev {
			return m[2], nil
		}
	}
	return "", fmt.Errorf("the VM's address: no default route on %s:\n%s", dev, routes)
}
