package doctor

import (
	"crypto/rsa"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// minRSABits is the smallest RSA key that isn't reported as weak.
const minRSABits = 3072

// isPQKex reports whether an SSH key exchange is post-quantum: a hybrid with
// ML-KEM or Streamlined NTRU Prime.
func isPQKex(algo string) bool {
	return strings.HasPrefix(algo, "mlkem") || strings.HasPrefix(algo, "sntrup")
}

// isPQKey reports whether an SSH key type is post-quantum.
func isPQKey(algo string) bool {
	return strings.HasPrefix(algo, "ssh-mldsa")
}

func (e *evaluator) openSSH() string {
	if e.f.SSHVersion == "" {
		return "the server's OpenSSH"
	}
	return "OpenSSH " + upstreamVersion(e.f.SSHVersion)
}

const sshdRoleDetail = "Update Trellis, then provision with `--tags sshd`"

// sshKeyExchange checks for post-quantum key exchange. Without it, recorded
// connections can be decrypted later by a quantum computer.
func (e *evaluator) sshKeyExchange() {
	r := Result{ID: "ssh-key-exchange", Title: "SSH key exchange"}

	if i := slices.IndexFunc(e.f.SSHKex, isPQKex); i >= 0 {
		r.Status, r.Message = StatusOK, "post-quantum · "+e.f.SSHKex[i]
	} else if len(e.f.SSHKex) == 0 {
		r.Status, r.Message = StatusUnknown, "couldn't read the algorithms sshd offers"
	} else {
		r.Status, r.Message = StatusWarn, "not post-quantum; recorded connections could be decrypted in the future"
		if slices.ContainsFunc(e.f.SSHSupportedKex, isPQKex) {
			r.Details = []string{e.openSSH() + " supports it, but sshd's config doesn't allow it", sshdRoleDetail}
		} else {
			r.Details = []string{e.openSSH() + " doesn't support it; it needs a newer Ubuntu release"}
		}
	}

	e.add(r)
}

// sshHostKey checks for a post-quantum host key. It's only a warning when the
// server's OpenSSH supports one, since otherwise there's nothing to do yet.
func (e *evaluator) sshHostKey() {
	r := Result{ID: "ssh-host-key", Title: "SSH host key"}

	if i := slices.IndexFunc(e.f.SSHHostKeys, isPQKey); i >= 0 {
		r.Status, r.Message = StatusOK, "post-quantum · "+e.f.SSHHostKeys[i]
	} else if len(e.f.SSHHostKeys) == 0 {
		r.Status, r.Message = StatusUnknown, "couldn't read the host key types sshd offers"
	} else if slices.ContainsFunc(e.f.SSHSupportedKeys, isPQKey) {
		r.Status, r.Message = StatusWarn, "not post-quantum, but "+e.openSSH()+" supports ML-DSA keys"
		r.Details = []string{sshdRoleDetail}
	} else {
		r.Status, r.Message = StatusInfo, "not post-quantum; "+e.openSSH()+" doesn't support ML-DSA keys (10.6 and newer do)"
	}

	e.add(r)
}

// PublicKeys checks the types of the SSH keys in a project's public_keys
// directory, which Trellis authorizes to deploy. It returns false if there
// are none.
func PublicKeys(dir string) (Result, bool) {
	r := Result{ID: "public-keys", Title: "Deploy keys"}
	total, weak, classical, unreadable := 0, 0, 0, 0

	paths, _ := filepath.Glob(filepath.Join(dir, "*.pub"))
	for _, path := range paths {
		name := filepath.Base(path)

		content, err := os.ReadFile(path)
		if err != nil {
			total++
			unreadable++
			r.Details = append(r.Details, name+": couldn't be read")
			continue
		}

		for line := range strings.Lines(string(content)) {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			total++

			keyType, isWeak := describeKey(line)
			switch {
			case keyType == "":
				unreadable++
				r.Details = append(r.Details, name+": unknown key type")
			case isPQKey(keyType):
			case isWeak:
				weak++
				r.Details = append(r.Details, fmt.Sprintf("%s: %s is weak; replace it", name, keyType))
			default:
				classical++
				r.Details = append(r.Details, fmt.Sprintf("%s: %s", name, keyType))
			}
		}
	}

	if total == 0 {
		return Result{}, false
	}

	keys := plural(total, "key", "keys")
	switch {
	case weak > 0:
		r.Status, r.Message = StatusWarn, fmt.Sprintf("%d of %d %s in public_keys %s weak", weak, total, keys, plural(weak, "is", "are"))
	case unreadable > 0:
		r.Status, r.Message = StatusUnknown, fmt.Sprintf("couldn't identify %d of %d %s in public_keys", unreadable, total, keys)
	case classical > 0:
		r.Status, r.Message = StatusInfo, fmt.Sprintf("%d of %d %s in public_keys %s post-quantum", total-classical, total, keys, plural(total, "is", "are"))
	default:
		r.Status, r.Message = StatusOK, fmt.Sprintf("%d post-quantum %s in public_keys", total, keys)
	}

	return r, true
}

// describeKey returns the type of an authorized_keys line ("" if unknown),
// with the size for RSA, and whether it's weak by today's standards. ML-DSA
// keys are recognized by name, since x/crypto/ssh can't parse them in builds
// with Go older than 1.27.
func describeKey(line string) (keyType string, weak bool) {
	// DSA is too, since x/crypto/ssh no longer supports it.
	switch algo, _, _ := strings.Cut(line, " "); {
	case isPQKey(algo):
		return algo, false
	case algo == "ssh-dss":
		return algo, true
	}

	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return "", false
	}

	keyType = key.Type()
	if k, ok := key.(ssh.CryptoPublicKey); ok {
		if pub, ok := k.CryptoPublicKey().(*rsa.PublicKey); ok {
			bits := pub.N.BitLen()
			return fmt.Sprintf("%s (%d-bit)", keyType, bits), bits < minRSABits
		}
	}

	return keyType, false
}
