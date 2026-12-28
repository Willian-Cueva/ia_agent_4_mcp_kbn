package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/orchestrator"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/workflow"
)

const autoPublishBlock = "publish:\n  branch: staging\n  commands: [make test]\n  automatic:\n    ci: github\n    repository: acme/site\n    token_command: echo ci-token-from-login\n"

func readAutomaticPublish(t *testing.T, path string) (orchestrator.AutomaticPublish, error) {
	t.Helper()
	wf, err := workflow.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.NewServiceConfig(wf.Config, config.WithLiteralSettings(registry.LiteralSettingsOf))
	if err != nil {
		t.Fatal(err)
	}
	return automaticPublish(t.Context(), path, cfg, nil, slog.New(slog.DiscardHandler))
}

func TestAutomaticPublishReadsCIWithTheLoginToken(t *testing.T) {
	var asked, auth string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			asked, auth = r.URL.Path, r.Header.Get("Authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"total_count":1,"check_runs":[{"id":1,"name":"ci","status":"completed","conclusion":"success"}]}`)
	}))
	defer api.Close()

	got, err := readAutomaticPublish(t, writePublishWorkflow(t, autoPublishBlock+"github:\n  endpoint: "+api.URL+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got.TargetState != "Approval" || got.CITimeout != 30*time.Minute || got.MaxAttempts != 3 {
		t.Errorf("settings = %+v", got)
	}
	const commit = "0123456789abcdef0123456789abcdef01234567"
	passed, err := got.Publisher.CheckCI(t.Context(), commit)
	if err != nil || !passed {
		t.Fatalf("CheckCI = %v, %v, want passed", passed, err)
	}
	if asked != "/repos/acme/site/commits/"+commit+"/check-runs" || auth != "Bearer ci-token-from-login" {
		t.Errorf("request = %q with %q", asked, auth)
	}
	if masked := redact.Mask("ci-token-from-login"); strings.Contains(masked, "ci-token") {
		t.Error("the token is not masked")
	}
}

func TestAutomaticPublishIsOffWithoutItsBlock(t *testing.T) {
	// A block only the command would reject must not stop the orchestrator.
	for _, block := range []string{"", "publish:\n  branch: staging\n"} {
		if got, err := readAutomaticPublish(t, writePublishWorkflow(t, block)); err != nil || got.Publisher != nil {
			t.Errorf("block %q: publisher = %v, %v, want none", block, got.Publisher, err)
		}
	}
}

func TestAutomaticPublishTokenCommandFailures(t *testing.T) {
	for _, command := range []string{"echo half-secret; exit 1", "echo two words", "true"} {
		block := strings.Replace(autoPublishBlock, "echo ci-token-from-login", command, 1)
		_, err := readAutomaticPublish(t, writePublishWorkflow(t, block))
		if err == nil || !strings.Contains(err.Error(), "token_command") || strings.Contains(err.Error(), "half-secret") {
			t.Errorf("command %q: error = %v, want one naming token_command without the output", command, err)
		}
	}
}

// A project whose repositories have no CI needs no provider and no login.
func TestAutomaticPublishWithChecksOnly(t *testing.T) {
	path := writePublishWorkflow(t, "publish:\n  branch: staging\n  commands: [make test]\n  automatic:\n    checks_only: true\n    token_command: exit 1\n")
	got, err := readAutomaticPublish(t, path)
	if err != nil {
		t.Fatal(err)
	}
	if passed, err := got.Publisher.CheckCI(t.Context(), "0123456789abcdef0123456789abcdef01234567"); err != nil || !passed {
		t.Errorf("CheckCI = %v, %v, want passed", passed, err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"validate", path}, &stdout, &stderr); code != 0 {
		t.Errorf("validate = %d: %s%s", code, stdout.String(), stderr.String())
	}
}

func TestValidateKnowsTheAutomaticPublishCIBlock(t *testing.T) {
	path := writePublishWorkflow(t, autoPublishBlock+"github:\n  endpoint: https://ci.example\ngitlab: {}\n")
	var stdout, stderr bytes.Buffer
	run(t.Context(), []string{"validate", path}, &stdout, &stderr)
	output := stdout.String() + stderr.String()
	if strings.Contains(output, `unknown top-level key "github"`) || !strings.Contains(output, `unknown top-level key "gitlab"`) {
		t.Errorf("output = %q, want only gitlab reported as unknown", output)
	}
}

func TestAutomaticPublishCommands(t *testing.T) {
	valid := writePublishWorkflow(t, autoPublishBlock)
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantOutput string
	}{
		{"validate warns about the prompt", []string{"validate", valid}, 0, ".park.statement"},
		{"validate rejects an unknown provider", []string{"validate", writePublishWorkflow(t, strings.Replace(autoPublishBlock, "github", "nope", 1))}, 1, "publish.automatic.ci"},
		{"the command refuses", []string{"publish", "PROJ-1", valid}, 1, "Sortie publishes finished issues itself"},
		{"once refuses", []string{"--once", "--port", "0", valid}, 1, "--once does not wait for CI"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tt.args, &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tt.wantCode || !strings.Contains(output, tt.wantOutput) {
				t.Errorf("exit = %d, output = %q, want %d and %q", code, output, tt.wantCode, tt.wantOutput)
			}
		})
	}
}
