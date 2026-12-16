// Package selfupdate replaces the running tuimgmt with the binary of a
// GitHub release, checked against the release's SHA256SUMS and, once the
// project has a signing key (release.pub), the signature of that file.
package selfupdate

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// DefaultRepo is where releases come from.
const DefaultRepo = "ortic/TuiMgmt"

//go:embed release.pub
var releasePub string

// ReleaseKey is the public key releases are signed with: the line of
// release.pub that isn't a comment, "" while there is none.
func ReleaseKey() string {
	for l := range strings.SplitSeq(releasePub, "\n") {
		if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
			return l
		}
	}
	return ""
}

// Verify checks the base64 Ed25519 signature of data.
func Verify(key string, data []byte, sig string) error {
	k, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(k) != ed25519.PublicKeySize {
		return errors.New("broken release key")
	}
	s, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig))
	if err != nil || !ed25519.Verify(k, data, s) {
		return errors.New("bad signature")
	}
	return nil
}

// Updater downloads from Base (…/releases/latest/download or a mirror).
type Updater struct {
	Base   string
	Exe    string // the file to replace
	Key    string // public key the release must be signed with; empty: not checked
	Client *http.Client
	Log    func(string)
}

var reVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+([-.][0-9A-Za-z.-]+)?$`)

// BaseURL is where the files of a version are ("" or latest: the newest).
// TUIMGMT_BASE overrides it (a mirror, or tests).
func BaseURL(version string) (string, error) {
	if b := os.Getenv("TUIMGMT_BASE"); b != "" {
		return strings.TrimRight(b, "/"), nil
	}
	repo := DefaultRepo
	if r := os.Getenv("TUIMGMT_REPO"); r != "" {
		repo = r
	}
	if version == "" || version == "latest" {
		return "https://github.com/" + repo + "/releases/latest/download", nil
	}
	if !reVersion.MatchString(version) {
		return "", fmt.Errorf("version %q: use e.g. v1.2.0", version)
	}
	return "https://github.com/" + repo + "/releases/download/" + version, nil
}

// FileName is the release file for this machine.
func FileName() string { return "tuimgmt-linux-" + runtime.GOARCH }

func (u *Updater) log(f string, a ...any) {
	if u.Log != nil {
		u.Log(fmt.Sprintf(f, a...))
	}
}

func (u *Updater) get(ctx context.Context, url string, max int64) ([]byte, error) {
	c := u.Client
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("%s: larger than %d bytes", url, max)
	}
	return b, err
}

// wantSum reads the sum of name from a SHA256SUMS file.
func wantSum(sums []byte, name string) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(string(sums)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS has no line for %s", name)
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Result says what happened.
type Result struct {
	Updated   bool
	Available bool   // check: the release's binary differs from this one
	Version   string // what --version of the new binary says
}

// Update replaces Exe with the release binary unless it is the same.
// check only finds out whether there is a different one.
func (u *Updater) Update(ctx context.Context, check bool) (Result, error) {
	if owner, err := exec.CommandContext(ctx, "dpkg", "-S", u.Exe).Output(); err == nil {
		pkg, _, _ := strings.Cut(strings.TrimSpace(string(owner)), ":")
		return Result{}, fmt.Errorf("%s belongs to the package %s: update it with apt/dpkg", u.Exe, pkg)
	}
	name := FileName()
	u.log("checking %s/SHA256SUMS", u.Base)
	sums, err := u.get(ctx, u.Base+"/SHA256SUMS", 64<<10)
	if err != nil {
		return Result{}, err
	}
	if u.Key != "" {
		sig, err := u.get(ctx, u.Base+"/SHA256SUMS.sig", 1<<10)
		if err != nil {
			return Result{}, fmt.Errorf("the release isn't signed: nothing was replaced: %w", err)
		}
		if err := Verify(u.Key, sums, string(sig)); err != nil {
			return Result{}, fmt.Errorf("%w: nothing was replaced", err)
		}
		u.log("signature is good")
	}
	want, err := wantSum(sums, name)
	if err != nil {
		return Result{}, err
	}
	if have, err := fileSum(u.Exe); err == nil && have == want {
		u.log("%s is the release's binary already", u.Exe)
		return Result{}, nil
	}
	if check {
		u.log("a different release binary is available")
		return Result{Available: true}, nil
	}
	u.log("downloading %s", name)
	bin, err := u.get(ctx, u.Base+"/"+name, 200<<20)
	if err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256(bin)
	if hex.EncodeToString(sum[:]) != want {
		return Result{}, errors.New("checksum mismatch: nothing was replaced")
	}
	dir := filepath.Dir(u.Exe)
	tmp, err := os.CreateTemp(dir, ".tuimgmt-update-*")
	if err != nil {
		return Result{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return Result{}, err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return Result{}, err
	}
	if err := tmp.Close(); err != nil {
		return Result{}, err
	}
	out, err := exec.CommandContext(ctx, tmp.Name(), "--version").Output()
	if err != nil {
		return Result{}, fmt.Errorf("the new binary doesn't run here: %w", err)
	}
	ver := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "tuimgmt"))
	if err := os.Rename(tmp.Name(), u.Exe); err != nil {
		return Result{}, err
	}
	u.log("replaced %s", u.Exe)
	return Result{Updated: true, Version: ver}, nil
}
