// Package project is the local "shell" around the pure compiler: it finds
// trellis.yml, loads trellis.lock and the environment's secrets, and
// assembles a compile.Input. It also owns where secrets live and who they
// are encrypted to.
package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"filippo.io/age"

	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/compile"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/lock"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

type Project struct {
	Root   string
	Config *config.Config
	Lock   *lock.Lock
	// DevCerts returns development sites' certificates from this
	// machine's development CA (nil when there's no CA).
	DevCerts func(e *config.Environment) (map[string]compile.Cert, error)

	// files are read instead of the directory's (With).
	files map[string][]byte
}

// Open finds trellis.yml from dir upwards and loads it with its lockfile.
func Open(dir string) (*Project, error) {
	path, err := config.Find(dir)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(path)
	l, err := lock.Load(filepath.Join(root, lock.FileName))
	if err != nil {
		return nil, err
	}
	return &Project{Root: root, Config: cfg, Lock: l}, nil
}

// With is the project as it would be with trellis.yml and some of its
// files replaced (nil: removed). Nothing is written.
func (p *Project) With(yml []byte, files map[string][]byte) (*Project, error) {
	cfg, err := config.Parse(yml)
	if err != nil {
		return nil, err
	}
	q := *p
	q.Config, q.files = cfg, files
	return &q, nil
}

// FS is the project's directory.
func (p *Project) FS() fs.FS { return overlay{os.DirFS(p.Root), p.files} }

// overlay is a directory with some of its files replaced.
type overlay struct {
	fs.FS
	files map[string][]byte
}

func (o overlay) Open(name string) (fs.File, error) {
	if _, ok := o.files[name]; ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.ErrUnsupported}
	}
	return o.FS.Open(name)
}

func (o overlay) ReadFile(name string) ([]byte, error) {
	b, ok := o.files[name]
	switch {
	case !ok:
		return fs.ReadFile(o.FS, name)
	case b == nil:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return b, nil
}

func (p *Project) LockPath() string { return filepath.Join(p.Root, lock.FileName) }

// SecretsFile locates env's secrets file. Development defaults to
// plaintext (it only ever reaches a local VM); everything else is encrypted.
func (p *Project) SecretsFile(env string) (secrets.File, error) {
	return secrets.Locate(filepath.Join(p.Root, "secrets"), env, env == config.DevelopmentEnv)
}

// ReadSecrets returns env's plaintext secrets (empty if there is no file).
// keys is only used if the file is encrypted.
func (p *Project) ReadSecrets(env string, keys secrets.Keys) ([]byte, secrets.File, error) {
	f, err := p.SecretsFile(env)
	if err != nil || !f.Exists {
		return nil, f, err
	}
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, f, err
	}
	if !f.Encrypted {
		if secrets.IsEncrypted(data) {
			return nil, f, fmt.Errorf("%s is encrypted; rename it to %s", f.Path, strings.TrimSuffix(f.Path, secrets.PlaintextExt)+secrets.EncryptedExt)
		}
		return data, f, nil
	}
	plain, err := secrets.Decrypt(data, keys)
	if err != nil {
		return nil, f, fmt.Errorf("%s: %w", f.Path, err)
	}
	return plain, f, nil
}

// LoadSecrets parses env's secrets.
func (p *Project) LoadSecrets(env string, keys secrets.Keys) (*secrets.Doc, secrets.File, error) {
	plain, f, err := p.ReadSecrets(env, keys)
	if err != nil {
		return nil, f, err
	}
	doc, err := secrets.ParseDoc(plain)
	if err != nil {
		return nil, f, fmt.Errorf("%s: %w", f.Path, err)
	}
	return doc, f, nil
}

// RecipientKeys are the public keys env's secrets are encrypted to: those
// of the environment's admins and access.recipients that age can encrypt
// to. cannot are the references with none (ECDSA, security keys).
func (p *Project) RecipientKeys(env string) (keys, cannot []string, err error) {
	a, err := p.Config.Access(env)
	if err != nil {
		return nil, nil, err
	}
	for _, ref := range slices.Concat(a.Admins, a.Recipients) {
		ks, errs := access.ResolveKeys([]string{ref}, p.FS())
		if len(errs) > 0 {
			return nil, nil, errors.Join(errs...)
		}
		ks = slices.DeleteFunc(ks, func(k string) bool { return !secrets.CanDecrypt(k) })
		if len(ks) == 0 {
			cannot = append(cannot, ref)
		}
		for _, k := range ks {
			if !slices.ContainsFunc(keys, func(h string) bool { return access.Blob(h) == access.Blob(k) }) {
				keys = append(keys, k)
			}
		}
	}
	return keys, cannot, nil
}

// Recipients are RecipientKeys, to encrypt to. Warnings name admins who
// can't decrypt with the keys they have.
func (p *Project) Recipients(env string) ([]age.Recipient, []string, error) {
	keys, cannot, err := p.RecipientKeys(env)
	if err != nil {
		return nil, nil, err
	}
	var warnings []string
	for _, ref := range cannot {
		warnings = append(warnings, CannotDecrypt(ref))
	}
	rs, err := secrets.ParseRecipients(keys)
	if err != nil {
		return nil, warnings, err
	}
	if len(rs) == 0 {
		return nil, warnings, fmt.Errorf("%s has no admins or recipients who could decrypt its secrets; add one with `trellis access add`", env)
	}
	return rs, warnings, nil
}

// CannotDecrypt says that a reference's keys can't decrypt secrets, and
// what to do about it.
func CannotDecrypt(ref string) string {
	name := access.Name(ref)
	return fmt.Sprintf("%s can't decrypt secrets: age needs an ed25519 or RSA SSH key, or an age key. Have them run `trellis secrets keygen`, then `trellis access add <the key it prints> --name %s`", name, name)
}

// AuthorizedKeys are the SSH keys that a lets log in to a server: as root
// and admin, and as web (admins can always deploy).
func (p *Project) AuthorizedKeys(a config.Access) (admins, web []string, err error) {
	resolve := func(refs []string) []string {
		ks, errs := access.ResolveKeys(refs, p.FS())
		err = errors.Join(append(errs, err)...)
		return access.SSH(ks)
	}
	admins, web = resolve(a.Admins), resolve(a.Deployers())
	return admins, web, err
}

// SaveSecrets writes plaintext secrets for env. Development secrets stay
// plaintext unless already encrypted; every other environment is always
// encrypted to its current recipients (replacing a plaintext file). It
// returns the path written and any warnings.
func (p *Project) SaveSecrets(env string, plaintext []byte) (string, []string, error) {
	if _, err := secrets.ParseDoc(plaintext); err != nil {
		return "", nil, err
	}
	f, err := p.SecretsFile(env)
	if err != nil {
		return "", nil, err
	}
	if !f.Encrypted && env == config.DevelopmentEnv {
		return f.Path, nil, secrets.WriteFile(f.Path, plaintext, 0o600)
	}
	rs, warnings, err := p.Recipients(env)
	if err != nil {
		return "", warnings, err
	}
	data, err := secrets.Encrypt(plaintext, rs)
	if err != nil {
		return "", warnings, err
	}
	path := filepath.Join(p.Root, "secrets", env+secrets.EncryptedExt)
	if err := secrets.WriteFile(path, data, 0o644); err != nil {
		return "", warnings, err
	}
	if !f.Encrypted && f.Exists {
		if err := os.Remove(f.Path); err != nil {
			return path, warnings, err
		}
		warnings = append(warnings, fmt.Sprintf("encrypted %s to %s and removed the plaintext file; make sure it was never committed", f.Path, path))
	}
	return path, warnings, nil
}

// Compiled is a compiled environment.
type Compiled struct {
	Env      *config.Environment
	Manifest *manifest.Manifest
	// PlaintextSecrets is set when a non-development environment's secrets
	// file is not encrypted.
	PlaintextSecrets string
	// Generated are secrets sites need that the secrets file doesn't have
	// yet (a new site's). The manifest has them; SaveGenerated keeps them.
	Generated []GeneratedSecret
	// Secrets is the environment's secrets file.
	Secrets secrets.File
}

// GeneratedSecret is a secret that was made up: its path and value.
type GeneratedSecret struct {
	Path  []string
	Value string
}

// GeneratedFor are the sites c's generated secrets are for.
func (c *Compiled) GeneratedFor() []string {
	var sites []string
	for _, g := range c.Generated {
		if len(g.Path) > 1 && g.Path[0] == "sites" && !slices.Contains(sites, g.Path[1]) {
			sites = append(sites, g.Path[1])
		}
	}
	return sites
}

// SaveGenerated adds c's generated secrets to the environment's secrets
// file, as SaveSecrets does. Servers mustn't get them before they're kept.
func (p *Project) SaveGenerated(c *Compiled, keys secrets.Keys) (path string, warnings []string, err error) {
	doc, _, err := p.LoadSecrets(c.Env.Name, keys)
	if err != nil {
		return "", nil, err
	}
	for _, g := range c.Generated {
		added, err := doc.Set(g.Path, g.Value, false)
		if err != nil {
			return "", nil, err
		}
		if !added {
			return "", nil, fmt.Errorf("%s's secrets changed in the meantime (%s is there now): run it again", c.Env.Name, strings.Join(g.Path, "/"))
		}
	}
	b, err := doc.Marshal()
	if err != nil {
		return "", nil, err
	}
	return p.SaveSecrets(c.Env.Name, b)
}

// Compile resolves env and compiles it. keys decrypts the secrets file.
// Secrets it should have and doesn't are made up for the manifest, and not
// saved.
func (p *Project) Compile(env, version string, keys secrets.Keys) (*Compiled, error) {
	e, err := p.Config.Resolve(env)
	if err != nil {
		return nil, err
	}
	doc, f, err := p.LoadSecrets(env, keys)
	if err != nil {
		return nil, err
	}
	added, err := doc.Ensure(GeneratedSecrets(e))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Path, err)
	}
	var generated []GeneratedSecret
	for _, path := range added {
		v, _ := doc.Get(path...)
		generated = append(generated, GeneratedSecret{path, v})
	}
	sec, err := doc.Map()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Path, err)
	}
	in := compile.Input{
		Env:          e,
		Lock:         p.Lock,
		Secrets:      sec,
		Project:      p.FS(),
		Environments: p.Config.EnvironmentNames(),
		Version:      version,
	}
	if env == config.DevelopmentEnv && p.DevCerts != nil {
		if in.DevCerts, err = p.DevCerts(e); err != nil {
			return nil, fmt.Errorf("development certificates: %w", err)
		}
	}
	ms, err := compile.Compile(in)
	if err != nil {
		return nil, fmt.Errorf("compile %s:\n%w", env, err)
	}
	c := &Compiled{Env: e, Manifest: ms, Generated: generated, Secrets: f}
	if f.Exists && !f.Encrypted && env != config.DevelopmentEnv {
		c.PlaintextSecrets = f.Path
	}
	return c, nil
}

// GeneratedSecrets are the secrets e's sites need generated (database
// passwords, WordPress salts), as their site types say.
func GeneratedSecrets(e *config.Environment) []secrets.Generated {
	var gen []secrets.Generated
	for _, s := range e.Sites {
		gen = append(gen, stacks.Get(s.Type).Secrets(s)...)
	}
	return gen
}

// KeyRefs lists every key reference in access:, each once.
func (p *Project) KeyRefs() ([]string, error) {
	top := p.Config.File.Access
	all := slices.Concat(top.Admins, top.Deploy, top.Recipients)
	for _, env := range p.Config.EnvironmentNames() {
		a, err := p.Config.Access(env)
		if err != nil {
			return nil, err
		}
		all = slices.Concat(all, a.Admins, a.Deploy, a.Recipients)
	}
	var refs []string
	for _, ref := range all {
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs, nil
}
