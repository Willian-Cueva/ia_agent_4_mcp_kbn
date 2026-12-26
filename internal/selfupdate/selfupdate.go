// Package selfupdate checks for and installs newer releases of sortie
// from this project's own release page.
package selfupdate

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
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/sortie-ai/sortie/internal/agent/procutil"
)

// DefaultBaseURL is the release page releases are fetched from when an
// Updater names no other base.
const DefaultBaseURL = "https://github.com/Willian-Cueva/ia_agent_4_mcp_kbn"

const (
	maxRedirects    = 10
	maxArchiveBytes = 512 << 20
	maxBinaryBytes  = 256 << 20
	latestTimeout   = 30 * time.Second
	downloadTimeout = 10 * time.Minute
	versionTimeout  = 15 * time.Second
)

// Updater fetches releases from one release page. The zero value reads
// DefaultBaseURL with a client that follows only a bounded number of
// redirects and gives up after a timeout.
type Updater struct {
	BaseURL string
	HTTP    *http.Client
}

func (u Updater) baseURL() string {
	base := u.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	return strings.TrimRight(base, "/")
}

func (u Updater) baseScheme() string {
	parsed, err := url.Parse(u.baseURL())
	if err != nil {
		return "https"
	}
	return parsed.Scheme
}

// redirectPolicy bounds redirects and refuses a downgrade to plain HTTP
// unless the base URL itself is plain HTTP, which only tests use.
func (u Updater) redirectPolicy(after func(*url.URL)) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "https" && (u.baseScheme() != "http" || req.URL.Scheme != "http") {
			return fmt.Errorf("refusing redirect to %s URL %s", req.URL.Scheme, req.URL)
		}
		if after != nil {
			after(req.URL)
		}
		return nil
	}
}

func (u Updater) client(after func(*url.URL)) *http.Client {
	if u.HTTP != nil {
		clone := *u.HTTP
		clone.CheckRedirect = u.redirectPolicy(after)
		return &clone
	}
	return &http.Client{
		Timeout:       downloadTimeout,
		CheckRedirect: u.redirectPolicy(after),
	}
}

// ErrNoRelease reports that the project has published no release.
var ErrNoRelease = errors.New("no version has been published yet")

// Latest returns the newest published release version, without a leading
// v, read from where the release page's latest address redirects. The
// redirect path needs no API rate-limit budget.
func (u Updater) Latest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, latestTimeout)
	defer cancel()

	var final *url.URL
	client := u.client(func(next *url.URL) { final = next })
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.baseURL()+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req) //nolint:bodyclose // body is closed below on every path
	if err != nil {
		return "", fmt.Errorf("check for the latest release: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("check for the latest release: unexpected status %s", resp.Status)
	}
	if final == nil || final == req.URL {
		return "", errors.New("check for the latest release: no redirect to a release tag")
	}
	tag := strings.TrimSpace(final.Path[strings.LastIndex(final.Path, "/")+1:])
	version := strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
	if tag == "releases" {
		return "", ErrNoRelease
	}
	if !isSemver(version) {
		return "", fmt.Errorf("check for the latest release: redirect landed on %q, not a release tag", final)
	}
	return version, nil
}

func canonical(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", false
	}
	if v[0] != 'v' && v[0] != 'V' {
		v = "v" + v
	} else {
		v = "v" + v[1:]
	}
	if !semver.IsValid(v) {
		return "", false
	}
	return v, true
}

func isSemver(v string) bool {
	_, ok := canonical(v)
	return ok
}

// Newer reports whether latest is a newer release version than current.
// A current that is not a release version, such as a development build,
// is never replaced.
func Newer(current, latest string) bool {
	cur, okCur := canonical(current)
	lat, okLat := canonical(latest)
	if !okCur || !okLat {
		return false
	}
	return semver.Compare(lat, cur) > 0
}

func (u Updater) download(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := u.client(nil).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: unexpected status %s", rawURL, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("download %s: larger than the %d byte limit", rawURL, limit)
	}
	return data, nil
}

func verifyChecksum(archiveName string, archive, checksums []byte) error {
	want := ""
	for line := range strings.SplitSeq(string(checksums), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == archiveName {
			want = fields[0]
			break
		}
	}
	if want == "" {
		return fmt.Errorf("no checksum entry for %s", archiveName)
	}
	sum := sha256.Sum256(archive)
	got := hex.EncodeToString(sum[:])
	if !strings.EqualFold(want, got) {
		return fmt.Errorf("checksum mismatch for %s (expected %s, got %s)", archiveName, want, got)
	}
	return nil
}

func extractBinary(archive []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("open release archive: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read release archive: %w", err)
		}
		name := filepath.Clean(hdr.Name)
		if name != "sortie" {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBinaryBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read %s from release archive: %w", name, err)
		}
		if int64(len(data)) > maxBinaryBytes {
			return nil, fmt.Errorf("%s in release archive is larger than the %d byte limit", name, maxBinaryBytes)
		}
		return data, nil
	}
	return nil, errors.New("release archive holds no sortie file")
}

func versionOfBinary(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version") //nolint:gosec // G204: path is the staged copy beside the resolved target
	var out bytes.Buffer
	result, err := procutil.RunCapture(ctx, cmd, procutil.DefaultStopGrace, procutil.CaptureParams{Stdout: &out})
	if err = errors.Join(err, result.WaitErr); err != nil {
		return "", err
	}
	for line := range strings.Lines(out.String()) {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			return strings.TrimPrefix(strings.TrimPrefix(fields[1], "v"), "V"), nil
		}
	}
	return "", fmt.Errorf("binary at %s printed no version", path)
}

func resolveTarget(target string) (string, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

func syncDir(dir string) {
	f, err := os.Open(dir) //nolint:gosec // G304: dir derives from the resolved target
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_ = f.Sync()
}

// Install downloads the release archive for this machine's architecture,
// verifies its checksum and the version the new binary reports, keeps
// the previous program as <target>.old, and renames the new one into
// place. Any failure leaves the target as it was and no temporary file,
// and a symlink target is followed to the file it names.
func (u Updater) Install(ctx context.Context, version, target string) error {
	version = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(version), "v"), "V")
	if !isSemver(version) {
		return fmt.Errorf("install version %q: not a release version", version)
	}
	realTarget, err := resolveTarget(target)
	if err != nil {
		return fmt.Errorf("resolve install target: %w", err)
	}
	dir := filepath.Dir(realTarget)
	probe, err := os.CreateTemp(dir, ".sortie-write-*")
	if err != nil {
		return fmt.Errorf("cannot write to %s (permission denied; try a directory this user can write, or install with appropriate permission): %w", dir, err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())

	archiveName := fmt.Sprintf("sortie_%s_linux_%s.tar.gz", version, runtime.GOARCH)
	downloadBase := u.baseURL() + "/releases/download/v" + version
	archive, err := u.download(ctx, downloadBase+"/"+archiveName, maxArchiveBytes)
	if err != nil {
		return err
	}
	checksums, err := u.download(ctx, downloadBase+"/checksums.txt", 1<<20)
	if err != nil {
		return err
	}
	if err := verifyChecksum(archiveName, archive, checksums); err != nil {
		return err
	}
	binary, err := extractBinary(archive)
	if err != nil {
		return err
	}

	mode := os.FileMode(0o755)
	if info, err := os.Stat(realTarget); err == nil {
		mode = info.Mode().Perm()
	}
	staged, err := os.CreateTemp(dir, ".sortie-new-*")
	if err != nil {
		return fmt.Errorf("cannot write to %s (permission denied): %w", dir, err)
	}
	stagedPath := staged.Name()
	keepStaged := false
	defer func() {
		if !keepStaged {
			_ = os.Remove(stagedPath)
		}
	}()
	if _, err := staged.Write(binary); err != nil {
		_ = staged.Close()
		return err
	}
	if err := staged.Chmod(mode); err != nil {
		_ = staged.Close()
		return err
	}
	if err := staged.Sync(); err != nil {
		_ = staged.Close()
		return err
	}
	if err := staged.Close(); err != nil {
		return err
	}
	reported, err := versionOfBinary(ctx, stagedPath)
	if err != nil {
		return fmt.Errorf("run the downloaded program: %w", err)
	}
	if reported != version {
		return fmt.Errorf("downloaded program reports version %q, want %q; leaving %s unchanged", reported, version, realTarget)
	}

	backup := realTarget + ".old"
	if _, err := os.Stat(realTarget); err == nil {
		// A second name for the file, so that the target never goes missing.
		if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("keep the previous program as %s: %w", backup, err)
		}
		if err := os.Link(realTarget, backup); err != nil {
			return fmt.Errorf("keep the previous program as %s: %w", backup, err)
		}
	}
	if err := os.Rename(stagedPath, realTarget); err != nil {
		return fmt.Errorf("replace %s: %w", realTarget, err)
	}
	keepStaged = true
	syncDir(dir)
	return nil
}
