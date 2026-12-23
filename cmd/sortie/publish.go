package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/publish"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/workflow"
)

// runPublish publishes the one issue args names, and returns 0 only when
// every step up to the issue's transition succeeded.
func runPublish(ctx context.Context, args []string, stdout io.Writer, stderr io.Writer) int {
	if containsHelpFlag(args) {
		printPublishHelp(stdout)
		return 0
	}
	fs := flag.NewFlagSet("sortie publish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	if err == nil && fs.NArg() == 0 {
		err = errors.New("name the issue to publish")
	}
	if err == nil {
		err = publishIssue(ctx, fs.Arg(0), fs.Args()[1:], stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "sortie publish: %s\n", redact.Mask(err.Error())) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	return 0
}

func publishIssue(ctx context.Context, identifier string, workflowArgs []string, stdout io.Writer) error {
	redact.AddEnviron(os.Environ())
	path, err := resolveWorkflowPath(workflowArgs)
	if err != nil {
		return err
	}
	wf, err := workflow.Load(path)
	if err != nil {
		return err
	}
	cfg, err := config.NewServiceConfig(wf.Config, config.WithLiteralSettings(registry.LiteralSettingsOf))
	if err != nil {
		return err
	}
	settings, err := publish.ParseConfig(wf.Config["publish"], trackerStates(cfg))
	if err != nil {
		return err
	}

	newTracker, err := registry.Trackers.Get(cfg.Tracker.Kind)
	if err != nil {
		return err
	}
	trackerCfg := trackerConfigMap(cfg.Tracker)
	trackerCfg["user_agent"] = "sortie-publish/" + Version
	config.MergeAdapterExtensions(trackerCfg, cfg, cfg.Tracker.Kind)
	tracker, err := newTracker(trackerCfg)
	if err != nil {
		return err
	}
	if closer, ok := tracker.(io.Closer); ok {
		defer closer.Close() //nolint:errcheck // best-effort cleanup at exit
	}

	return publish.Publisher{
		Config:        settings,
		Tracker:       tracker,
		WorkspaceRoot: cfg.Workspace.Root,
		Progress:      func(line string) { fmt.Fprintln(stdout, line) }, //nolint:errcheck // stdout write failure is unrecoverable
	}.Publish(ctx, identifier)
}

func trackerStates(cfg config.ServiceConfig) domain.TrackerStates {
	return domain.TrackerStates{
		Active:     cfg.Tracker.ActiveStates,
		Terminal:   cfg.Tracker.TerminalStates,
		Handoff:    cfg.Tracker.HandoffState,
		InProgress: cfg.Tracker.InProgressState,
	}
}
