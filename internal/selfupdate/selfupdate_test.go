package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeBinaryScript is the release script the fake archives carry: it
// answers --version with the version named at build time.
func fakeBinaryScript(version string) string {
	return "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then\n" +
		"\techo \"sortie " + version + " (commit: abc1234, built: 2026-01-01, go1.26.2, linux/" + runtime.GOARCH + ")\"\n" +
		"\texit 0\n" +
		"fi\n" +
		"echo fake-sortie\n" +
		"exit 0\n"
}

func writeFakeBinary(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(fakeBinaryScript("0.1.0")), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
}

// newReleaseTestServer serves the release paths the updater fetches:
// /releases/latest redirects to /releases/tag/v0.2.0, and assets are
// served under /releases/download/v0.2.0/<name>.
func newReleaseTestServer(t *testing.T, assets map[string][]byte) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v0.2.0", http.StatusFound)
	})
	mux.HandleFunc("/releases/tag/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/releases/download/", func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		body, ok := assets[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(body)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func tarball(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("write tar entry: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func checksumOf(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func dirEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestNewer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		current string
		latest  string
		want    bool
	}{
		{name: "older patch", current: "0.1.0", latest: "0.1.1", want: true},
		{name: "older minor", current: "0.1.0", latest: "0.2.0", want: true},
		{name: "older major", current: "0.9.9", latest: "1.0.0", want: true},
		{name: "equal", current: "0.1.0", latest: "0.1.0", want: false},
		{name: "newer current", current: "0.2.0", latest: "0.1.0", want: false},
		{name: "dev is not a release version", current: "dev", latest: "0.1.0", want: false},
		{name: "empty current", current: "", latest: "0.1.0", want: false},
		{name: "snapshot current", current: "0.1.1-SNAPSHOT-abc", latest: "0.1.0", want: false},
		{name: "latest with v", current: "0.1.0", latest: "v0.2.0", want: true},
		{name: "current with v", current: "v0.1.0", latest: "0.2.0", want: true},
		{name: "prerelease is older than release", current: "0.2.0-rc.1", latest: "0.2.0", want: true},
		{name: "release is newer than prerelease", current: "0.2.0", latest: "0.2.0-rc.1", want: false},
		{name: "unparsable latest", current: "0.1.0", latest: "not-a-version", want: false},
		{name: "unparsable current", current: "not-a-version", latest: "0.2.0", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := Newer(tt.current, tt.latest); got != tt.want {
				t.Errorf("Newer(%q, %q) = %v, want %v", tt.current, tt.latest, got, tt.want)
			}
		})
	}
}

func TestDefaultBaseURL(t *testing.T) {
	t.Parallel()
	if DefaultBaseURL != "https://github.com/Willian-Cueva/ia_agent_4_mcp_kbn" {
		t.Errorf("DefaultBaseURL = %q, want the fork release URL", DefaultBaseURL)
	}
}

func TestLatestReadsRedirect(t *testing.T) {
	t.Parallel()
	server := newReleaseTestServer(t, map[string][]byte{})
	u := Updater{BaseURL: server.URL}
	got, err := u.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if got != "0.2.0" {
		t.Errorf("Latest() = %q, want 0.2.0", got)
	}
}

func TestInstallReplacesTarget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake archives target Linux")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sortie")
	writeFakeBinary(t, target)
	archive := tarball(t, map[string]string{"sortie": fakeBinaryScript("0.2.0")})
	name := "sortie_0.2.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := newReleaseTestServer(t, map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(checksumOf(archive) + "  " + name + "\n"),
	})
	u := Updater{BaseURL: server.URL}
	if err := u.Install(context.Background(), "0.2.0", target); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !strings.Contains(readFileString(t, target), "0.2.0") {
		t.Errorf("target does not carry the new version:\n%s", readFileString(t, target))
	}
	if !strings.Contains(readFileString(t, target+".old"), "0.1.0") {
		t.Errorf("backup does not carry the previous version:\n%s", readFileString(t, target+".old"))
	}
	for _, entry := range dirEntryNames(t, dir) {
		if strings.Contains(entry, ".tmp") || strings.HasPrefix(entry, ".sortie-") {
			t.Errorf("leftover temp entry %q in %s", entry, dir)
		}
	}
}

func TestInstallChecksumMismatchLeavesTarget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake archives target Linux")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sortie")
	writeFakeBinary(t, target)
	archive := tarball(t, map[string]string{"sortie": fakeBinaryScript("0.2.0")})
	name := "sortie_0.2.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := newReleaseTestServer(t, map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(strings.Repeat("0", 64) + "  " + name + "\n"),
	})
	u := Updater{BaseURL: server.URL}
	err := u.Install(context.Background(), "0.2.0", target)
	if err == nil {
		t.Fatal("Install with a wrong checksum succeeded, want error")
	}
	if !strings.Contains(readFileString(t, target), "0.1.0") {
		t.Errorf("target changed after failed install:\n%s", readFileString(t, target))
	}
	if _, statErr := os.Stat(target + ".old"); !os.IsNotExist(statErr) {
		t.Errorf("backup exists after failed install: %v", statErr)
	}
}

func TestInstallWrongVersionLeavesTarget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake archives target Linux")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sortie")
	writeFakeBinary(t, target)
	archive := tarball(t, map[string]string{"sortie": fakeBinaryScript("0.9.9")})
	name := "sortie_0.2.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := newReleaseTestServer(t, map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(checksumOf(archive) + "  " + name + "\n"),
	})
	u := Updater{BaseURL: server.URL}
	err := u.Install(context.Background(), "0.2.0", target)
	if err == nil {
		t.Fatal("Install of a binary reporting another version succeeded, want error")
	}
	if !strings.Contains(readFileString(t, target), "0.1.0") {
		t.Errorf("target changed after failed install:\n%s", readFileString(t, target))
	}
	for _, entry := range dirEntryNames(t, dir) {
		if strings.HasSuffix(entry, ".old") {
			t.Errorf("backup %q exists after failed install", entry)
		}
	}
}

func TestInstallMissingAssetLeavesTarget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake archives target Linux")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sortie")
	writeFakeBinary(t, target)
	server := newReleaseTestServer(t, map[string][]byte{})
	u := Updater{BaseURL: server.URL}
	err := u.Install(context.Background(), "0.2.0", target)
	if err == nil {
		t.Fatal("Install with no archive on the server succeeded, want error")
	}
	if !strings.Contains(readFileString(t, target), "0.1.0") {
		t.Errorf("target changed after failed install:\n%s", readFileString(t, target))
	}
}

func TestInstallUnwritableDirLeavesTarget(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("unwritable directory needs a non-root Linux user")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sortie")
	writeFakeBinary(t, target)
	archive := tarball(t, map[string]string{"sortie": fakeBinaryScript("0.2.0")})
	name := "sortie_0.2.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := newReleaseTestServer(t, map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(checksumOf(archive) + "  " + name + "\n"),
	})
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	u := Updater{BaseURL: server.URL}
	err := u.Install(context.Background(), "0.2.0", target)
	if err == nil {
		t.Fatal("Install into an unwritable directory succeeded, want error")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "permission") {
		t.Errorf("error %q does not name the permission problem", err)
	}
	_ = os.Chmod(dir, 0o755)
	if !strings.Contains(readFileString(t, target), "0.1.0") {
		t.Errorf("target changed after failed install:\n%s", readFileString(t, target))
	}
}

func TestInstallThroughSymlinkReplacesRealFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake archives target Linux")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "real-sortie")
	writeFakeBinary(t, real)
	link := filepath.Join(dir, "sortie")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	archive := tarball(t, map[string]string{"sortie": fakeBinaryScript("0.2.0")})
	name := "sortie_0.2.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := newReleaseTestServer(t, map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(checksumOf(archive) + "  " + name + "\n"),
	})
	u := Updater{BaseURL: server.URL}
	if err := u.Install(context.Background(), "0.2.0", link); err != nil {
		t.Fatalf("Install through symlink: %v", err)
	}
	if !strings.Contains(readFileString(t, real), "0.2.0") {
		t.Errorf("real file does not carry the new version:\n%s", readFileString(t, real))
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Error("symlink was replaced by a regular file, want it kept pointing at the real file")
	}
}

func TestInstallRunsNewBinary(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake archives target Linux")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sortie")
	writeFakeBinary(t, target)
	archive := tarball(t, map[string]string{"sortie": fakeBinaryScript("0.2.0")})
	name := "sortie_0.2.0_linux_" + runtime.GOARCH + ".tar.gz"
	server := newReleaseTestServer(t, map[string][]byte{
		name:            archive,
		"checksums.txt": []byte(checksumOf(archive) + "  " + name + "\n"),
	})
	u := Updater{BaseURL: server.URL}
	if err := u.Install(context.Background(), "0.2.0", target); err != nil {
		t.Fatalf("Install: %v", err)
	}
	cmd := exec.Command(target, "--version")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run installed binary: %v", err)
	}
	if !strings.Contains(string(out), "0.2.0") {
		t.Errorf("installed binary --version = %q, want it to name 0.2.0", out)
	}
}

func TestLatestWithoutReleases(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.Handle("/releases/latest", http.RedirectHandler("/releases", http.StatusFound))
	mux.HandleFunc("/releases", func(http.ResponseWriter, *http.Request) {})
	server := httptest.NewServer(mux)
	defer server.Close()
	if got, err := (Updater{BaseURL: server.URL}).Latest(t.Context()); !errors.Is(err, ErrNoRelease) {
		t.Errorf("Latest = %q, %v, want ErrNoRelease", got, err)
	}
}
