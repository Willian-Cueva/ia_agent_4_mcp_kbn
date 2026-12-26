package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/selfupdate"
)

func fakeScript(version string) string {
	return "#!/bin/sh\necho \"sortie " + version + " (commit: abc1234, built: 2026-01-01, go1.26.2, linux/" + runtime.GOARCH + ")\"\nexit 0\n"
}

func fakeTarball(t *testing.T, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := fakeScript(version)
	if err := tw.WriteHeader(&tar.Header{Name: "sortie", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// stubUpdateDeps pins the running version, the fake release server, and
// the executable path for one test, restoring them afterwards.
func stubUpdateDeps(t *testing.T, current string) (target string, restore func()) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("fake archives target Linux")
	}
	const latest = "0.2.0"
	archive := fakeTarball(t, latest)
	name := "sortie_" + latest + "_linux_" + runtime.GOARCH + ".tar.gz"
	sum := sha256.Sum256(archive)
	checksums := hex.EncodeToString(sum[:]) + "  " + name + "\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/v"+latest, http.StatusFound)
	})
	mux.HandleFunc("/releases/tag/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/releases/download/", func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case name:
			_, _ = w.Write(archive)
		case "checksums.txt":
			_, _ = io.WriteString(w, checksums)
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	dir := t.TempDir()
	target = filepath.Join(dir, "sortie")
	if err := os.WriteFile(target, []byte(fakeScript(current)), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	prevCurrent, prevNew, prevExec := currentVersion, newUpdater, executablePath
	currentVersion = func() string { return current }
	executablePath = func() (string, error) { return target, nil }
	newUpdater = func() selfupdate.Updater { return selfupdate.Updater{BaseURL: server.URL} }
	restore = func() {
		currentVersion = prevCurrent
		newUpdater = prevNew
		executablePath = prevExec
	}
	return target, restore
}

func TestRunUpdateCheckPrintsVersions(t *testing.T) {
	_, restore := stubUpdateDeps(t, "0.1.0")
	defer restore()

	var stdout, stderr bytes.Buffer
	code := runUpdate(context.Background(), []string{"--check"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runUpdate(--check) = %d, want 0; stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "0.1.0") || !strings.Contains(out, "0.2.0") {
		t.Errorf("runUpdate(--check) stdout %q does not name current and latest", out)
	}
}

func TestRunUpdateDevBuildNotReplaced(t *testing.T) {
	target, restore := stubUpdateDeps(t, "dev")
	defer restore()
	newUpdater = func() selfupdate.Updater { return selfupdate.Updater{BaseURL: "http://127.0.0.1:0"} }

	var stdout, stderr bytes.Buffer
	code := runUpdate(context.Background(), nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runUpdate(dev) = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String()+stderr.String(), "development build") {
		t.Errorf("runUpdate(dev) output %q does not explain the development build", stdout.String()+stderr.String())
	}
	b, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if !strings.Contains(string(b), "dev") {
		t.Errorf("development build target changed:\n%s", b)
	}
}

func TestRunUpdateAlreadyUpToDate(t *testing.T) {
	_, restore := stubUpdateDeps(t, "0.2.0")
	defer restore()

	var stdout, stderr bytes.Buffer
	code := runUpdate(context.Background(), nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runUpdate(up to date) = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "already up to date") {
		t.Errorf("runUpdate(up to date) stdout %q does not say already up to date", stdout.String())
	}
}

func TestRunUpdateInstallsAndRestarts(t *testing.T) {
	target, restore := stubUpdateDeps(t, "0.1.0")
	defer restore()

	restarted := false
	prevRestart := restartProjects
	restartProjects = func(_ context.Context, _ string, _ io.Writer) error {
		restarted = true
		return nil
	}
	defer func() { restartProjects = prevRestart }()

	var stdout, stderr bytes.Buffer
	code := runUpdate(context.Background(), nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runUpdate(install) = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !restarted {
		t.Error("runUpdate did not call restartProjects after installing")
	}
	out := stdout.String()
	if !strings.Contains(out, "0.1.0") || !strings.Contains(out, "0.2.0") {
		t.Errorf("runUpdate(install) stdout %q does not print from/to versions", out)
	}
	b, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if !strings.Contains(string(b), "0.2.0") {
		t.Errorf("target does not carry the new version:\n%s", b)
	}
}

func TestRunUpdateHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"update", "--help"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run(update --help) = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "update") {
		t.Errorf("run(update --help) stdout %q does not describe the update command", stdout.String())
	}
}

func TestUpdateInHelp(t *testing.T) {
	var buf bytes.Buffer
	printHelp(&buf)
	if !strings.Contains(buf.String(), "update") {
		t.Errorf("printHelp() output does not list update:\n%s", buf.String())
	}
}

func TestPrintUpdateHelp(t *testing.T) {
	var buf bytes.Buffer
	printUpdateHelp(&buf)
	got := buf.String()
	if !strings.Contains(got, "sortie update") || !strings.Contains(got, "--check") {
		t.Errorf("printUpdateHelp() output = %q, want it to describe the command and --check", got)
	}
}
