package manifest

import (
	"encoding/base64"
	"encoding/json"
	"io/fs"
)

// Constructors for core/v1 primitives and extension resources.

func NewPackage(name, version string) Resource {
	return Resource{
		Kind:    KindPackage,
		Name:    name,
		Phase:   PhasePackages,
		Package: &Package{Name: name, Version: version},
	}
}

func NewFile(path, content string, mode fs.FileMode, owner, group string, notify ...Notify) Resource {
	return Resource{
		Kind:   KindFile,
		Name:   path,
		Phase:  PhaseFiles,
		Notify: notify,
		File: &File{
			Path:    path,
			Content: content,
			Mode:    ModeFromFS(mode),
			Owner:   owner,
			Group:   group,
		},
	}
}

func NewBinaryFile(path string, data []byte, mode fs.FileMode, owner, group string, notify ...Notify) Resource {
	return Resource{
		Kind:   KindFile,
		Name:   path,
		Phase:  PhaseFiles,
		Notify: notify,
		File: &File{
			Path:          path,
			ContentBase64: base64.StdEncoding.EncodeToString(data),
			Mode:          ModeFromFS(mode),
			Owner:         owner,
			Group:         group,
		},
	}
}

// NewRootFile is a root:root text file with the given mode.
func NewRootFile(path, content string, mode fs.FileMode, notify ...Notify) Resource {
	return NewFile(path, content, mode, "root", "root", notify...)
}

func NewAbsentFile(path string, notify ...Notify) Resource {
	return Resource{
		Kind:   KindFile,
		Name:   path,
		Phase:  PhaseFiles,
		Notify: notify,
		File:   &File{Path: path, Absent: true},
	}
}

func NewDownload(path, url string, mode fs.FileMode, notify ...Notify) Resource {
	return Resource{
		Kind:     KindDownload,
		Name:     path,
		Phase:    PhaseFiles,
		Notify:   notify,
		Download: &Download{Path: path, URL: url, Mode: ModeFromFS(mode)},
	}
}

func NewArchDownload(path, member string, mode fs.FileMode, arch map[string]Source, notify ...Notify) Resource {
	return Resource{
		Kind:     KindDownload,
		Name:     path,
		Phase:    PhaseFiles,
		Notify:   notify,
		Download: &Download{Path: path, Member: member, Mode: ModeFromFS(mode), Arch: arch},
	}
}

func NewUnit(unit string, enabled *bool, active bool) Resource {
	return Resource{
		Kind:  KindUnit,
		Name:  unit,
		Phase: PhaseServices,
		Unit:  &Unit{Unit: unit, Enabled: enabled, Active: active},
	}
}

func NewExec(name string, command []string, inputs string) Resource {
	return Resource{
		Kind:  KindExec,
		Name:  name,
		Phase: PhasePost,
		Exec:  &Exec{Command: command, Inputs: inputs},
	}
}

// NewExtension builds a namespaced extension resource (<namespace>/<type>).
// spec is marshaled to canonical JSON.
func NewExtension(kind Kind, name string, phase Phase, spec any, sensitive []string, notify ...Notify) (Resource, error) {
	b, err := CanonicalJSON(spec)
	if err != nil {
		return Resource{}, err
	}
	return Resource{
		Kind:      kind,
		Name:      name,
		Phase:     phase,
		Sensitive: sensitive,
		Notify:    notify,
		Ext:       json.RawMessage(b),
	}, nil
}

// InPhase returns r moved to phase p.
func (r Resource) InPhase(p Phase) Resource {
	r.Phase = p
	return r
}

// InGroup sets the optional display group hint.
func (r Resource) InGroup(group string) Resource {
	r.Group = group
	return r
}

// WithEnv sets an exec resource's environment (values are redacted).
func (r Resource) WithEnv(env map[string]string) Resource {
	if r.Exec != nil && len(env) > 0 {
		x := *r.Exec
		x.Env = env
		r.Exec = &x
	}
	return r
}

// WithValidate sets a file's pre-write validation command.
func (r Resource) WithValidate(argv ...string) Resource {
	if r.File != nil {
		f := *r.File
		f.Validate = argv
		r.File = &f
	}
	return r
}

// DefiningUnit marks a file as defining a systemd unit (stopped on prune).
func (r Resource) DefiningUnit(unit string) Resource {
	if r.File != nil {
		f := *r.File
		f.DefinesUnit = unit
		r.File = &f
	}
	return r
}

// WithSHA256 pins a download's content hash.
func (r Resource) WithSHA256(sum string) Resource {
	if r.Download != nil {
		d := *r.Download
		d.SHA256 = sum
		r.Download = &d
	}
	return r
}

// AsSensitive marks a file's content as secret.
func (r Resource) AsSensitive() Resource {
	if r.File != nil {
		f := *r.File
		f.Sensitive = true
		r.File = &f
	}
	return r
}

// RunCommand is a phase-end command notification.
func RunCommand(argv ...string) Notify { return Notify{Command: argv} }

// ReloadUnit is a deferred reload notification, optionally gated on check.
func ReloadUnit(unit string, check ...string) Notify {
	return Notify{Unit: unit, Action: Reload, Check: check}
}

// RestartUnit is a deferred restart notification, optionally gated on check.
func RestartUnit(unit string, check ...string) Notify {
	return Notify{Unit: unit, Action: Restart, Check: check}
}

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }
