// Package deploy builds a release locally and describes it for the agent.
//
// Build archives an exact commit from the site's local git repository
// (never the working tree), runs the site type's build (WordPress:
// Composer, with the user's own Composer and credentials) and the site's
// deploy.build, and packs the result. The server only unpacks and switches
// (see release), so it needs no git, build tools or repository
// credentials.
package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/stack"
)

// ArtifactDir is where deploys upload artifacts: web's home, which the
// PHP sandbox hides.
const ArtifactDir = "/home/web/.cache/trellis"

// Artifact is a packed release.
type Artifact struct {
	Data   []byte // .tar.gz
	SHA256 string
	Commit string
	Files  int
	// Warnings are problems with the build that didn't stop it.
	Warnings []string
}

// RemotePath is where the artifact is uploaded.
func (a Artifact) RemotePath() string { return ArtifactDir + "/" + a.SHA256 + ".tar.gz" }

// BuildOptions configures a build.
type BuildOptions struct {
	Repo    string // the local git clone (see Locate)
	Ref     string // branch, tag or commit
	Subtree string // the site's directory within the clone
	// Stack is what the site's type needs from a build.
	Stack stack.Build
	// Command is the site's deploy.build, if any (see Local).
	Command Command
	Env     []string
	// Exclude are patterns kept out of the artifact (see config.SiteDeploy).
	Exclude []string
	// Omit is a directory of the tree (relative to its root) removed before
	// anything runs: the project's trellis/ directory when the site holds
	// it. Its config and encrypted secrets don't belong in releases.
	Omit string
	// Out receives build output.
	Out io.Writer
}

// excluded directories are never packed.
var excluded = map[string]bool{".git": true, "node_modules": true}

// Build produces an artifact for o.Ref.
func Build(ctx context.Context, o BuildOptions) (Artifact, error) {
	if o.Out == nil {
		o.Out = io.Discard
	}
	commit, err := output(ctx, o.Repo, "git", "rev-parse", "--verify", "--quiet", o.Ref+"^{commit}")
	if err != nil {
		return Artifact{}, fmt.Errorf("%s: no commit %q (is it fetched?)", o.Repo, o.Ref)
	}
	dir, err := os.MkdirTemp("", "trellis-build-")
	if err != nil {
		return Artifact{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	tree := commit
	if sub := strings.Trim(o.Subtree, "/"); sub != "" {
		tree += ":" + sub
	}
	archive := exec.CommandContext(ctx, "git", "archive", "--format=tar", tree)
	archive.Dir = o.Repo
	var tarball, stderr bytes.Buffer
	archive.Stdout, archive.Stderr = &tarball, &stderr
	if err := archive.Run(); err != nil {
		return Artifact{}, fmt.Errorf("git archive %s: %w: %s", tree, err, strings.TrimSpace(stderr.String()))
	}
	if err := extract(&tarball, dir); err != nil {
		return Artifact{}, err
	}
	if o.Omit != "" {
		if !filepath.IsLocal(o.Omit) {
			return Artifact{}, fmt.Errorf("omit %q: not a path inside the release", o.Omit)
		}
		if err := os.RemoveAll(filepath.Join(dir, o.Omit)); err != nil {
			return Artifact{}, err
		}
	}

	for _, r := range o.Stack.Requires {
		if _, err := os.Stat(filepath.Join(dir, r.File)); err != nil {
			return Artifact{}, fmt.Errorf("no %s in %s at %s (%s)", r.File, o.Repo, short(commit), r.Hint)
		}
	}
	var warnings []string
	for _, r := range o.Stack.Recommends {
		if _, err := os.Stat(filepath.Join(dir, r.File)); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s has no %s: %s", short(commit), r.File, r.Hint))
		}
	}
	env := append([]string{"TRELLIS_BUILD_DIR=" + dir, "TRELLIS_COMMIT=" + commit}, o.Env...)
	if len(o.Stack.Command) > 0 {
		if err := run(ctx, dir, o.Out, env, o.Stack.Command...); err != nil {
			return Artifact{}, err
		}
	}
	if !o.Command.IsZero() {
		if err := o.Command.Run(ctx, dir, env, o.Out); err != nil {
			return Artifact{}, fmt.Errorf("deploy.build: %w", err)
		}
	}
	data, files, err := pack(dir, o.Exclude)
	if err != nil {
		return Artifact{}, err
	}
	sum := sha256.Sum256(data)
	return Artifact{Data: data, SHA256: hex.EncodeToString(sum[:]), Commit: commit, Files: files, Warnings: warnings}, nil
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

func output(ctx context.Context, dir string, argv ...string) (string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func run(ctx context.Context, dir string, out io.Writer, env []string, argv ...string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return nil
}

// extract unpacks a git archive into dir.
func extract(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if name == "." || path.IsAbs(name) || strings.HasPrefix(name, "../") || name == ".." {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fs.FileMode(h.Mode)&0o777)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, dst); err != nil {
				return err
			}
		}
	}
}

// excludedBy reports whether rel (slash-separated, from the release root)
// matches one of patterns: a pattern without a slash matches the name, one
// with a slash the whole path.
func excludedBy(rel string, patterns []string) bool {
	name := path.Base(rel)
	for _, p := range patterns {
		p = strings.Trim(p, "/")
		target := name
		if strings.Contains(p, "/") {
			target = rel
		}
		if ok, _ := path.Match(p, target); ok {
			return true
		}
	}
	return false
}

// pack tars and gzips dir, skipping excluded paths.
func pack(dir string, exclude []string) ([]byte, int, error) {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	files := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		if (d.IsDir() && excluded[d.Name()]) || excludedBy(filepath.ToSlash(rel), exclude) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			if _, err := io.Copy(tw, f); err != nil {
				return err
			}
			files++
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if err := tw.Close(); err != nil {
		return nil, 0, err
	}
	if err := gz.Close(); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), files, nil
}

// Commands are the site's own deploy commands that run on the server.
type Commands struct {
	Release, After *release.Command
}

// Spec describes deploying art for site in env: the site type's part of
// the deploy (sr), the site's own commands and its writable paths.
func Spec(env *config.Environment, site config.Site, art Artifact, sr stack.Release, own Commands, now time.Time) release.Spec {
	shared := slices.Clone(sr.Shared)
	for _, w := range site.Writable {
		shared = append(shared, release.Link{Path: strings.Trim(w, "/"), Target: "shared/" + config.SharedName(w)})
	}
	id := now.UTC().Format("20060102150405") + "-" + short(art.Commit)
	siteDir := path.Join("/srv/www", site.Name)
	s := release.Spec{
		App:      site.Name,
		Root:     "/srv/www",
		ID:       id,
		Artifact: art.RemotePath(),
		Shared:   shared,
		Before:   slices.Clone(sr.Before),
		Upkeep:   slices.Clone(sr.Upkeep),
		Units:    slices.Clone(sr.Units),
		Env: []string{
			"TRELLIS_ENV=" + env.Name,
			"TRELLIS_COMMIT=" + art.Commit,
			"TRELLIS_SITE=" + site.Name,
			"TRELLIS_RELEASE=" + path.Join(siteDir, "releases", id),
			"TRELLIS_CURRENT=" + path.Join(siteDir, "current"),
		},
		Keep: site.Deploy.Keep,
	}
	if own.Release != nil {
		s.Before = append(s.Before, *own.Release)
	}
	if own.After != nil {
		s.After = append(s.After, *own.After)
	}
	return s
}
