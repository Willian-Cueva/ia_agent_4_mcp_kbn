package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/agent/procutil"
	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/orchestrator"
	"github.com/sortie-ai/sortie/internal/publish"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/workflow"
)

const (
	publishCILogLines   = 100
	tokenCommandTimeout = 30 * time.Second
)

// automaticPublish reads publish.automatic of the workflow at path. A workflow
// without it gives the zero value, whatever else its publish block holds. It
// opens the CI provider once, when a repository waits for CI, so that a missing
// login stops the start instead of the first publish.
func automaticPublish(ctx context.Context, path string, cfg config.ServiceConfig, tracker publish.Tracker, logger *slog.Logger) (orchestrator.AutomaticPublish, error) {
	wf, err := workflow.Load(path)
	if err != nil {
		return orchestrator.AutomaticPublish{}, err
	}
	if block, ok := wf.Config["publish"].(map[string]any); !ok || block["automatic"] == nil {
		return orchestrator.AutomaticPublish{}, nil
	}
	settings, err := publish.ParseConfig(wf.Config["publish"], trackerStates(cfg))
	if err != nil {
		return orchestrator.AutomaticPublish{}, err
	}

	auto := settings.Automatic
	if settings.WaitsForCI() {
		if _, err := publishCI(ctx, cfg, auto); err != nil {
			return orchestrator.AutomaticPublish{}, err
		}
	}
	return orchestrator.AutomaticPublish{
		Publisher: publish.AutomaticPublisher{
			Publisher: publish.Publisher{
				Config:        settings,
				Tracker:       tracker,
				WorkspaceRoot: cfg.Workspace.Root,
				Progress:      func(line string) { logger.Info("publish step", slog.String("step", line)) },
			},
			// The token is read again each time, because a login can change
			// while Sortie runs.
			FetchCI: func(ctx context.Context, repository publish.Repository, commit string) (domain.CIResult, error) {
				ci, err := publishCI(ctx, cfg, auto)
				if err != nil {
					return domain.CIResult{}, err
				}
				return ci.FetchCIStatus(ctx, repository.Owner, repository.Repo, commit)
			},
			NoChangeState: cfg.Tracker.NoChangeState,
		},
		TargetState:   settings.TargetState,
		NoChangeState: cfg.Tracker.NoChangeState,
		CITimeout:     time.Duration(auto.TimeoutMS) * time.Millisecond,
		MaxAttempts:   auto.MaxAttempts,
	}, nil
}

// publishCI opens the CI provider auto names. A token from token_command wins
// over the provider's own settings.
func publishCI(ctx context.Context, cfg config.ServiceConfig, auto *publish.Automatic) (domain.CIStatusProvider, error) {
	newProvider, err := registry.CIProviders.Get(auto.CI)
	if err != nil {
		return nil, fmt.Errorf("publish.automatic.ci: %w", err)
	}
	settings := make(map[string]any)
	config.MergeAdapterExtensions(settings, cfg, auto.CI)
	if auto.TokenCommand != "" {
		token, err := commandToken(ctx, auto.TokenCommand)
		if err != nil {
			return nil, fmt.Errorf("publish.automatic.token_command: %w", err)
		}
		settings["api_key"] = token
	} else if auto.CI == cfg.Tracker.Kind {
		mergeTrackerCredentials(settings, cfg.Tracker)
	}
	provider, err := newProvider(publishCILogLines, settings)
	if err != nil {
		return nil, fmt.Errorf("publish.automatic: %w", err)
	}
	return provider, nil
}

// commandToken returns the token command prints. It does not go through the
// hook runner, which masks a token that was read before. Its errors never carry
// the output, which can hold the token.
func commandToken(ctx context.Context, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, tokenCommandTimeout)
	defer cancel()
	shell := []string{"sh", "-c"}
	if runtime.GOOS == "windows" {
		shell = []string{"cmd.exe", "/C"}
	}
	cmd := exec.CommandContext(ctx, shell[0], shell[1], command) //nolint:gosec // G204: the command comes from the trusted workflow
	var output bytes.Buffer
	result, err := procutil.RunCapture(ctx, cmd, procutil.DefaultStopGrace, procutil.CaptureParams{Stdout: &output})
	if err != nil || result.WaitErr != nil {
		return "", errors.New("the command failed; run it in a terminal to see why")
	}
	token := strings.TrimSpace(output.String())
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("the command must print the token and nothing else")
	}
	redact.Add("publish.automatic.token_command", token)
	return token, nil
}
