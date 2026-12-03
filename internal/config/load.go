package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const FileName = "trellis.yml"

// Dir is where a project keeps Trellis: trellis.yml and everything it
// refers to, in the site's root directory.
const Dir = "trellis"

// DefaultSource is a site's source when it doesn't set one: the directory
// that holds Dir.
const DefaultSource = ".."

// Config is a parsed trellis.yml. It keeps the generic document so
// environments can be resolved with the single merge rule.
type Config struct {
	File File
	doc  map[string]any
	envs []string // environments' names, as trellis.yml orders them
}

// ErrNotFound is Find's error when there's no trellis.yml.
var ErrNotFound = errors.New(FileName + " not found in this directory, a " + Dir + "/ directory, or any directory above")

// Find walks up from dir looking for trellis.yml, or trellis/trellis.yml
// (from anywhere in the site), and returns its path.
func Find(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		for _, p := range []string{filepath.Join(dir, FileName), filepath.Join(dir, Dir, FileName)} {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNotFound
		}
		dir = parent
	}
}

// Load reads and parses path.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse decodes trellis.yml strictly.
func Parse(b []byte) (*Config, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("version: must be 1 (got %d)", f.Version)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	var order struct {
		Environments yaml.Node `yaml:"environments"`
	}
	if err := yaml.Unmarshal(b, &order); err != nil {
		return nil, err
	}
	c := &Config{File: f, doc: doc}
	for i := 0; i+1 < len(order.Environments.Content); i += 2 {
		if name := order.Environments.Content[i].Value; has(f.Environments, name) {
			c.envs = append(c.envs, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Environments)) { // from a YAML alias or merge
		if !slices.Contains(c.envs, name) {
			c.envs = append(c.envs, name)
		}
	}
	return c, nil
}

func has[V any](m map[string]V, k string) bool { _, ok := m[k]; return ok }

// EnvironmentNames returns the environments, in trellis.yml's order.
func (c *Config) EnvironmentNames() []string { return slices.Clone(c.envs) }

// Resolve merges, defaults and validates environment env.
func (c *Config) Resolve(env string) (*Environment, error) {
	if _, ok := c.File.Environments[env]; !ok {
		return nil, fmt.Errorf("environment %q is not defined (have: %s)", env, strings.Join(c.EnvironmentNames(), ", "))
	}
	envDoc := asMap(asMap(c.doc["environments"])[env])

	var e Environment
	if err := decodeInto(merge(asMap(c.doc["server"]), asMap(envDoc["server"])), &e.Server); err != nil {
		return nil, fmt.Errorf("environments.%s: %w", env, err)
	}
	// Development catches mail (Mailpit) instead of inheriting production's
	// relay, so mail from a copy of production's data never reaches real
	// people. It sends real mail only with a server.mail of its own.
	if _, own := asMap(envDoc["server"])["mail"]; env == DevelopmentEnv && !own {
		e.Server.Mail = nil
	}
	var err error
	if e.Access, err = c.Access(env); err != nil {
		return nil, err
	}

	raw := c.File.Environments[env]
	e.Name = env
	e.Host, e.User, e.Port = raw.Host, raw.User, raw.Port
	e.Database = raw.Database

	// Sites: sites.<s> → environments.<env>.sites.<s>.
	topSites := asMap(c.doc["sites"])
	envSites := asMap(envDoc["sites"])
	var errs []error
	for name := range envSites {
		if _, ok := topSites[name]; !ok {
			errs = append(errs, fmt.Errorf("environments.%s.sites.%s: site is not defined under top-level sites", env, name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(topSites)) {
		override, present := envSites[name]
		if present && override == nil {
			continue // explicitly excluded from this environment
		}
		var s Site
		if err := decodeInto(merge(asMap(topSites[name]), asMap(override)), &s); err != nil {
			errs = append(errs, fmt.Errorf("sites.%s (%s): %w", name, env, err))
			continue
		}
		s.Name, s.EnvName = name, env
		e.Sites = append(e.Sites, s)
	}
	if err := c.validateOpen(); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	applyDefaults(&e)
	if err := validate(&e); err != nil {
		return nil, err
	}
	return &e, nil
}

// Access is environment env's access, whether or not the rest of it is
// valid (access add gives it its first admin).
func (c *Config) Access(env string) (a Access, err error) {
	envDoc := asMap(asMap(c.doc["environments"])[env])
	if err := decodeInto(merge(asMap(c.doc["access"]), asMap(envDoc["access"])), &a); err != nil {
		return a, fmt.Errorf("environments.%s.access: %w", env, err)
	}
	return a, nil
}

// merge implements the single merge rule: maps deep-merge, everything else
// (scalars, lists) is replaced, nil removes the key.
func merge(base, over map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(over))
	maps.Copy(out, base)
	for k, v := range over {
		if v == nil {
			delete(out, k)
			continue
		}
		bm, bok := out[k].(map[string]any)
		om, ook := v.(map[string]any)
		if bok && ook {
			out[k] = merge(bm, om)
			continue
		}
		out[k] = v
	}
	return out
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// decodeInto round-trips a generic map through YAML into a typed value.
// Types were already validated by the strict decode in Parse.
func decodeInto(m map[string]any, out any) error {
	if len(m) == 0 {
		return nil
	}
	b, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	return dec.Decode(out)
}
