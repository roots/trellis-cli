package ops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/project"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/sshkey"
	"github.com/roots/trellis-cli/v2/internal/yamledit"
)

// What access lets people do, as access add --role names it.
const (
	RoleAdmin   = "admin"   // log in as root, deploy and decrypt secrets
	RoleDeploy  = "deploy"  // deploy (log in as web)
	RoleSecrets = "secrets" // decrypt secrets
)

// Roles are the roles, from the one that can do the most.
var Roles = []string{RoleAdmin, RoleDeploy, RoleSecrets}

// roleKeys are the roles' lists in access:.
var roleKeys = map[string]string{RoleAdmin: "admins", RoleDeploy: "deploy", RoleSecrets: "recipients"}

func roleRefs(a config.Access, role string) []string {
	switch role {
	case RoleAdmin:
		return a.Admins
	case RoleDeploy:
		return a.Deploy
	}
	return a.Recipients
}

// Person is someone with access: a reference in access:, usually a key
// file (keys/<name>.pub).
type Person struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
	// Roles are the environments each role is for.
	Roles map[string][]string `json:"roles"`
	Keys  []PublicKey         `json:"keys"`
	// Decrypts reports whether any of the keys can decrypt secrets.
	Decrypts bool `json:"decrypts"`
	// Error is why the reference's keys couldn't be read.
	Error string `json:"error,omitempty"`
}

// PublicKey is one of someone's keys.
type PublicKey struct {
	Type string `json:"type"` // ssh-ed25519, …, or age
	// Fingerprint is an SSH key's (SHA256:…), or the age key itself.
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment,omitempty"`
}

func publicKey(line string) PublicKey {
	if access.IsAge(line) {
		return PublicKey{Type: "age", Fingerprint: line}
	}
	k, err := sshkey.Parse(line)
	if err != nil {
		return PublicKey{Type: "unknown", Fingerprint: access.Blob(line)}
	}
	return PublicKey{Type: k.Type, Fingerprint: k.Fingerprint, Comment: k.Comment}
}

func publicKeys(lines []string) []PublicKey {
	out := []PublicKey{}
	for _, l := range lines {
		out = append(out, publicKey(l))
	}
	return out
}

// People lists who has access, in trellis.yml's order.
func People(f *app.Factory) ([]*Person, error) {
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	return people(p)
}

func people(p *project.Project) ([]*Person, error) {
	var out []*Person
	byRef := map[string]*Person{}
	for _, env := range p.Config.EnvironmentNames() {
		a, err := p.Config.Access(env)
		if err != nil {
			return nil, err
		}
		for _, role := range Roles {
			for _, ref := range roleRefs(a, role) {
				who := byRef[ref]
				if who == nil {
					who = &Person{Name: access.Name(ref), Ref: ref, Roles: map[string][]string{}}
					keys, errs := access.ResolveKeys([]string{ref}, p.FS())
					if err := errors.Join(errs...); err != nil {
						who.Error = err.Error()
					}
					who.Keys = publicKeys(keys)
					who.Decrypts = slices.ContainsFunc(keys, secrets.CanDecrypt)
					byRef[ref] = who
					out = append(out, who)
				}
				if !slices.Contains(who.Roles[role], env) {
					who.Roles[role] = append(who.Roles[role], env)
				}
			}
		}
	}
	return out, nil
}

// AccessAdd is what to add.
type AccessAdd struct {
	// Who is a key (github:<user>, an SSH public key or its file, an age
	// public key), or the name of someone with a key file already.
	Who string
	// Name names the key's owner (default: the GitHub user, or the key's
	// comment).
	Name string
	// Role is what they can do (default: what they can already, admin for
	// someone new).
	Role string
	// Envs are where (default: everywhere).
	Envs []string
}

// AccessChange is a change to who has access, ready to be made.
type AccessChange struct {
	Name string `json:"name"`
	// Role is the role add gave (or left) them.
	Role string `json:"role,omitempty"`
	// Environments are where that gave them access, or where remove took it
	// away.
	Environments []string `json:"environments"`
	// AddedKeys and RemovedKeys are changes to the keys they have.
	AddedKeys   []PublicKey `json:"added_keys"`
	RemovedKeys []PublicKey `json:"removed_keys"`
	// Reencrypted are the environments whose secrets get other recipients.
	Reencrypted []string `json:"reencrypted"`
	// Apply are the environments with a server whose keys change.
	Apply []string `json:"apply"`
	// Files are the files it changes, relative to the site.
	Files []string `json:"files"`
	// LosesSecrets are the environments whose secrets you could decrypt
	// before and couldn't after.
	LosesSecrets []string `json:"loses_secrets,omitempty"`
	// Warnings are about people who can't decrypt secrets.
	Warnings []string `json:"warnings,omitempty"`

	// writes are Files' contents (nil: removed), in the order to write
	// them.
	writes []write
	root   string
	ref    string
}

type write struct {
	path string // relative to the project
	data []byte
}

// Empty reports that there's nothing to change.
func (c *AccessChange) Empty() bool { return len(c.writes) == 0 }

// Make makes the change. If it's interrupted, making it again finishes it:
// trellis.yml is written last.
func (c *AccessChange) Make() error {
	for _, w := range c.writes {
		path := filepath.Join(c.root, filepath.FromSlash(w.path))
		if w.data == nil {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if err := secrets.WriteFile(path, w.data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// accessEdit is a change to access being worked out.
type accessEdit struct {
	p     *project.Project
	envs  map[string]config.Access
	yml   *yamledit.File
	orig  []byte
	files map[string][]byte // changed files: nil when removed
}

func newAccessEdit(p *project.Project) (*accessEdit, error) {
	a := &accessEdit{p: p, envs: map[string]config.Access{}, files: map[string][]byte{}}
	var err error
	if a.orig, err = os.ReadFile(filepath.Join(p.Root, config.FileName)); err != nil {
		return nil, err
	}
	if a.yml, err = yamledit.Parse(a.orig); err != nil {
		return nil, fmt.Errorf("%s: %w", config.FileName, err)
	}
	for _, env := range p.Config.EnvironmentNames() {
		if a.envs[env], err = p.Config.Access(env); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// scope checks that envs exist.
func (a *accessEdit) scope(envs []string) error {
	for _, env := range envs {
		if _, ok := a.envs[env]; !ok {
			return app.Errorf("there's no environment %q in trellis.yml", env).
				WithHint("environments: %s", strings.Join(a.p.Config.EnvironmentNames(), ", "))
		}
	}
	return nil
}

// own is an environment's own list for a role (nil: it has the top level's).
func (a *accessEdit) own(env, role string) []string {
	return roleRefs(a.p.Config.File.Environments[env].Access, role)
}

// grant gives ref a role in envs, or everywhere. Environments it already
// has the role in (or, as an admin, what the role can do) are left alone.
func (a *accessEdit) grant(ref, role string, envs []string) error {
	has := func(acc config.Access) bool {
		return slices.Contains(acc.Admins, ref) || slices.Contains(roleRefs(acc, role), ref)
	}
	key := roleKeys[role]
	if len(envs) > 0 {
		for _, env := range envs {
			acc := a.envs[env]
			if has(acc) {
				continue
			}
			path := []string{"environments", env, "access", key}
			var err error
			if a.own(env, role) != nil {
				err = a.yml.Append(ref, path...)
			} else {
				// Its own list starts as the top level's, which it replaces.
				err = a.yml.Set(append(slices.Clone(roleRefs(acc, role)), ref), path...)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	top := false // whether an environment needs it from the top level
	for env, acc := range a.envs {
		if has(acc) {
			continue
		}
		if a.own(env, role) == nil {
			top = true
		} else if err := a.yml.Append(ref, "environments", env, "access", key); err != nil {
			return err
		}
	}
	if top {
		return a.yml.Append(ref, "access", key)
	}
	return nil
}

// revoke takes every role from ref in envs, or everywhere.
func (a *accessEdit) revoke(ref string, envs []string) error {
	for _, role := range Roles {
		key := roleKeys[role]
		if len(envs) == 0 {
			if _, err := a.yml.Remove(ref, "access", key); err != nil {
				return err
			}
		}
		for env, acc := range a.envs {
			if len(envs) > 0 && !slices.Contains(envs, env) {
				continue
			}
			path := []string{"environments", env, "access", key}
			switch refs := roleRefs(acc, role); {
			case a.own(env, role) != nil:
				if _, err := a.yml.Remove(ref, path...); err != nil {
					return err
				}
			case len(envs) > 0 && slices.Contains(refs, ref):
				rest := slices.DeleteFunc(slices.Clone(refs), func(r string) bool { return r == ref })
				if err := a.yml.Set(rest, path...); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// keySets are an environment's keys, to see what a change changes.
type keySets struct{ servers, secrets string }

func keySetsOf(p *project.Project, env string) (k keySets, err error) {
	a, err := p.Config.Access(env)
	if err != nil {
		return k, err
	}
	admins, web, err := p.AuthorizedKeys(a)
	if err != nil {
		return k, err
	}
	recipients, _, err := p.RecipientKeys(env)
	if err != nil {
		return k, err
	}
	set := func(keys []string) string {
		blobs := make([]string, len(keys))
		for i, key := range keys {
			blobs[i] = access.Blob(key)
		}
		slices.Sort(blobs)
		return strings.Join(slices.Compact(blobs), "\n")
	}
	return keySets{set(admins) + "\n\n" + set(web), set(recipients)}, nil
}

// finish works out what the change changes: which environments' secrets
// are re-encrypted (they're decrypted now, so it fails before anything is
// written), and whose servers need an apply.
func (a *accessEdit) finish(c *AccessChange, keys secrets.Keys) error {
	c.root = a.p.Root
	next, err := a.p.With(a.yml.Bytes(), a.files)
	if err != nil {
		return err
	}
	var cannot []string
	for _, env := range next.Config.EnvironmentNames() {
		e, err := next.Config.Resolve(env)
		if err != nil {
			return err
		}
		after, err := keySetsOf(next, env)
		if err != nil {
			return err
		}
		before, err := keySetsOf(a.p, env)
		if err != nil {
			// What it removes couldn't be read: it changes everything.
			before = keySets{servers: "?", secrets: "?"}
		}
		if before != after {
			c.Environments = append(c.Environments, env)
		}
		if before.servers != after.servers && e.Host != "" {
			c.Apply = append(c.Apply, env)
		}
		if _, refs, err := next.RecipientKeys(env); err == nil {
			cannot = append(cannot, refs...)
		}
		if before.secrets == after.secrets {
			continue
		}
		file, err := a.p.SecretsFile(env)
		if err != nil {
			return err
		}
		if !file.Exists || !file.Encrypted {
			continue
		}
		plain, _, err := a.p.ReadSecrets(env, keys)
		if err != nil {
			return &app.Error{Message: fmt.Sprintf("%s's secrets need re-encrypting, and you can't decrypt them: %v", env, err), Err: err,
				Hint: "nothing was changed: have someone who can decrypt them run this, or name only environments you can"}
		}
		rs, _, err := next.Recipients(env)
		if err != nil {
			return err
		}
		data, err := secrets.Encrypt(plain, rs)
		if err != nil {
			return err
		}
		if _, err := secrets.Decrypt(data, keys); err != nil {
			c.LosesSecrets = append(c.LosesSecrets, env)
		}
		rel, err := filepath.Rel(a.p.Root, file.Path)
		if err != nil {
			return err
		}
		c.writes = append(c.writes, write{filepath.ToSlash(rel), data})
		c.Reencrypted = append(c.Reencrypted, env)
	}
	if ref := c.ref; slices.Contains(cannot, ref) && len(c.AddedKeys) > 0 {
		c.Warnings = append(c.Warnings, project.CannotDecrypt(ref))
	}
	for _, path := range slices.Sorted(maps.Keys(a.files)) {
		c.writes = append(c.writes, write{path, a.files[path]})
	}
	if !bytes.Equal(a.orig, a.yml.Bytes()) {
		c.writes = append(c.writes, write{config.FileName, a.yml.Bytes()})
	}
	for _, w := range c.writes {
		name := w.path
		if base := filepath.Base(a.p.Root); base == config.Dir {
			name = base + "/" + name
		}
		c.Files = append(c.Files, name)
	}
	return nil
}

func newAccessChange(name, ref string) *AccessChange {
	return &AccessChange{Name: name, ref: ref, Environments: []string{}, AddedKeys: []PublicKey{}, RemovedKeys: []PublicKey{},
		Reencrypted: []string{}, Apply: []string{}, Files: []string{}}
}

var personRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// PlanAccessAdd works out adding someone, or a key of theirs. It fetches
// github: keys, and changes nothing until the change is made.
func PlanAccessAdd(ctx context.Context, f *app.Factory, o AccessAdd) (*AccessChange, error) {
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	if o.Role != "" && !slices.Contains(Roles, o.Role) {
		return nil, app.Errorf("there's no role %q", o.Role).WithHint("roles: %s", strings.Join(Roles, ", "))
	}
	if o.Name != "" && !personRe.MatchString(o.Name) {
		return nil, app.Errorf("--name %s: use lowercase letters, digits, dots, dashes and underscores", o.Name)
	}
	a, err := newAccessEdit(p)
	if err != nil {
		return nil, err
	}
	if err := a.scope(o.Envs); err != nil {
		return nil, err
	}
	who, err := identify(ctx, f, p, o)
	if err != nil {
		return nil, err
	}
	c := newAccessChange(access.Name(who.ref), who.ref)

	if len(who.keys) > 0 {
		path := strings.TrimPrefix(who.ref, "file:")
		file, _ := fs.ReadFile(p.FS(), path)
		file, added, removed := access.AddKeys(file, who.source, who.keys)
		c.AddedKeys, c.RemovedKeys = publicKeys(added), publicKeys(removed)
		if len(added)+len(removed) > 0 {
			a.files[path] = file
		}
	}

	// Someone with access keeps what they have unless a role or
	// environments say otherwise: a new key for someone who only has
	// staging mustn't give them production.
	ps, err := people(p)
	if err != nil {
		return nil, err
	}
	var has *Person
	if i := slices.IndexFunc(ps, func(x *Person) bool { return x.Ref == who.ref }); i >= 0 {
		has = ps[i]
	}
	envs, grant := o.Envs, true
	c.Role = o.Role
	switch {
	case c.Role != "":
	case has == nil && who.age:
		c.Role = RoleSecrets
	case has == nil:
		c.Role = RoleAdmin
	case who.age && has.Roles[RoleAdmin] == nil && has.Roles[RoleSecrets] == nil:
		c.Role = RoleSecrets
		if len(envs) == 0 && len(has.Roles[RoleDeploy]) < len(a.envs) {
			envs = has.Roles[RoleDeploy]
		}
	default:
		c.Role = Roles[slices.IndexFunc(Roles, func(r string) bool { return has.Roles[r] != nil })]
		grant = len(envs) > 0
	}
	if grant {
		if err := a.grant(who.ref, c.Role, envs); err != nil {
			return nil, err
		}
		if c.Role != RoleSecrets {
			next, err := p.With(a.yml.Bytes(), a.files)
			if err != nil {
				return nil, err
			}
			keys, errs := access.ResolveKeys([]string{who.ref}, next.FS())
			if len(errs) == 0 && len(access.SSH(keys)) == 0 {
				return nil, app.Errorf("%s only has an age key, which can't log in to servers", c.Name).WithHint("add their SSH key too, or use --role %s", RoleSecrets)
			}
		}
	}
	return c, a.finish(c, f.Keys())
}

// identity is who AccessAdd.Who is.
type identity struct {
	ref string
	// keys are theirs to add; source (github:<user>) is where they're from.
	keys   []string
	source string
	// age reports that the key is an age key.
	age bool
}

// has reports whether key is one of theirs.
func (id *identity) has(key string) bool {
	return slices.ContainsFunc(id.keys, func(k string) bool { return access.Blob(k) == access.Blob(key) })
}

func identify(ctx context.Context, f *app.Factory, p *project.Project, o AccessAdd) (*identity, error) {
	file := func(name string) ([]byte, bool) {
		b, err := fs.ReadFile(p.FS(), access.FilePath(name))
		return b, err == nil
	}
	all, err := p.KeyRefs()
	if err != nil {
		return nil, err
	}
	arg := strings.TrimSpace(o.Who)
	id := &identity{age: access.IsAge(arg)}
	var name string
	switch {
	case id.age:
		if _, err := secrets.ParseRecipients([]string{arg}); err != nil {
			return nil, app.Errorf("%s isn't an age public key", arg)
		}
		id.keys = []string{arg}
	case personRe.MatchString(arg) && o.Name == "":
		if _, ok := file(arg); ok {
			id.ref = access.FileRef(arg)
			return id, nil
		}
		fallthrough
	default:
		key, err := ResolveKey("", arg)
		if err != nil {
			return nil, err
		}
		id.keys = []string{key}
		if user, ok := strings.CutPrefix(key, "github:"); ok {
			id.source, name = strings.ToLower(key), strings.ToLower(user)
			if id.keys, err = githubKeys(ctx, f, key); err != nil {
				return nil, err
			}
		} else {
			name = commentName(access.Comment(key))
		}
	}
	if o.Name != "" {
		id.ref = access.FileRef(o.Name)
		return id, nil
	}

	// A key someone has already is theirs.
	for _, ref := range all {
		have, _ := access.ResolveKeys([]string{ref}, p.FS())
		if slices.ContainsFunc(have, id.has) {
			id.ref = ref
			if !strings.HasPrefix(ref, "file:") {
				id.keys = nil
			}
			return id, nil
		}
	}
	if name == "" {
		return nil, app.Errorf("whose key is it?").WithHint("pass --name <name>: it's kept in %s", access.FilePath("<name>"))
	}
	if b, ok := file(name); ok && !(id.source != "" && access.Has(b, id.source)) && !slices.ContainsFunc(strings.Split(string(b), "\n"), id.has) {
		return nil, app.Errorf("%s is there already, with other keys", access.FilePath(name)).
			WithHint("if it's the same person, pass --name %s to add this key; otherwise pass another name", name)
	}
	id.ref = access.FileRef(name)
	return id, nil
}

// commentName is the name in a key's comment: you@laptop's is you. Other
// comments don't name anyone.
func commentName(comment string) string {
	user, _, ok := strings.Cut(comment, "@")
	if user = strings.ToLower(user); ok && personRe.MatchString(user) {
		return user
	}
	return ""
}

// PlanAccessRemove works out removing someone (by name, github:<user>, or
// what trellis.yml calls them) from envs, or everywhere; or one key of
// theirs, everywhere.
func PlanAccessRemove(f *app.Factory, who string, envs []string) (*AccessChange, error) {
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	a, err := newAccessEdit(p)
	if err != nil {
		return nil, err
	}
	if err := a.scope(envs); err != nil {
		return nil, err
	}
	all, err := p.KeyRefs()
	if err != nil {
		return nil, err
	}
	who = strings.TrimSpace(who)
	var match []string
	for _, ref := range all {
		if ref == who {
			match = []string{ref}
			break
		}
		if strings.EqualFold(access.Name(ref), strings.TrimPrefix(who, "github:")) || ref == "file:"+who {
			match = append(match, ref)
		}
	}
	if len(match) == 0 {
		if c, err := a.planRemoveKey(f, all, who, envs); c != nil || err != nil {
			return c, err
		}
		var names []string
		for _, ref := range all {
			names = append(names, access.Name(ref))
		}
		return nil, app.Errorf("nobody called %s has access", who).WithHint("people: %s", strings.Join(names, ", "))
	}
	if len(match) > 1 {
		return nil, app.Errorf("%s could be any of: %s", who, strings.Join(match, ", ")).WithHint("name one of those")
	}
	return a.planRemove(f, match[0], envs)
}

func (a *accessEdit) planRemove(f *app.Factory, ref string, envs []string) (*AccessChange, error) {
	c := newAccessChange(access.Name(ref), ref)
	if err := a.revoke(ref, envs); err != nil {
		return nil, err
	}
	// Their key file goes once nothing refers to it.
	next, err := a.p.With(a.yml.Bytes(), nil)
	if err != nil {
		return nil, err
	}
	left, err := next.KeyRefs()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(left, ref) {
		keys, _ := access.ResolveKeys([]string{ref}, a.p.FS())
		c.RemovedKeys = publicKeys(keys)
		if path, ok := strings.CutPrefix(ref, "file:"); ok && strings.HasPrefix(path, access.Dir+"/") {
			a.files[path] = nil
		}
	}
	return c, a.finish(c, f.Keys())
}

// planRemoveKey removes one key from the key file that has it (nil when
// none does). Someone's last key is them.
func (a *accessEdit) planRemoveKey(f *app.Factory, all []string, who string, envs []string) (*AccessChange, error) {
	key := who
	if !access.IsAge(who) {
		var err error
		if key, err = ResolveKey("", who); err != nil || strings.HasPrefix(key, "github:") {
			return nil, nil
		}
	}
	for _, ref := range all {
		keys, _ := access.ResolveKeys([]string{ref}, a.p.FS())
		if !slices.ContainsFunc(keys, func(h string) bool { return access.Blob(h) == access.Blob(key) }) {
			continue
		}
		path, isFile := strings.CutPrefix(ref, "file:")
		if len(keys) == 1 {
			return a.planRemove(f, ref, envs)
		}
		if !isFile {
			return nil, app.Errorf("that key is one of %s's", ref).WithHint("remove %s instead", ref)
		}
		if len(envs) > 0 {
			return nil, app.Errorf("one of someone's keys can't be removed from some environments only")
		}
		b, err := fs.ReadFile(a.p.FS(), path)
		if err != nil {
			return nil, err
		}
		file, removed := access.RemoveKey(b, key)
		c := newAccessChange(access.Name(ref), ref)
		c.RemovedKeys = publicKeys([]string{removed})
		a.files[path] = file
		return c, a.finish(c, f.Keys())
	}
	return nil, nil
}

// planDeployKey makes name's key file hold only key, which replaces any key
// it had, and gives it the deploy role in env: CI's key (trellis ci github).
func planDeployKey(f *app.Factory, p *project.Project, name, key, env string) (*AccessChange, error) {
	a, err := newAccessEdit(p)
	if err != nil {
		return nil, err
	}
	if err := a.scope([]string{env}); err != nil {
		return nil, err
	}
	ref, path := access.FileRef(name), access.FilePath(name)
	c := newAccessChange(name, ref)
	c.Role = RoleDeploy
	old, _ := fs.ReadFile(p.FS(), path)
	for _, line := range strings.Split(string(old), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			c.RemovedKeys = append(c.RemovedKeys, publicKey(line))
		}
	}
	c.AddedKeys = []PublicKey{publicKey(key)}
	a.files[path] = []byte(key + "\n")
	if err := a.grant(ref, RoleDeploy, []string{env}); err != nil {
		return nil, err
	}
	return c, a.finish(c, f.Keys())
}
