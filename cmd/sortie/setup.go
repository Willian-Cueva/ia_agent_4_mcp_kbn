package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/logging"
	"github.com/sortie-ai/sortie/internal/project"
	"github.com/sortie-ai/sortie/internal/publish"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/selfupdate"
	"github.com/sortie-ai/sortie/internal/service"
	"github.com/sortie-ai/sortie/internal/setup"
	"github.com/sortie-ai/sortie/internal/workflow"
)

// errNamesNotFound ends a check whose problems are already printed.
var errNamesNotFound = errors.New("some names are not on the board")

// runSetup opens the terminal interface, or with --check compares a workflow
// with its board.
func runSetup(ctx context.Context, args []string, stdout io.Writer, stderr io.Writer) int {
	if containsHelpFlag(args) {
		printSetupHelp(stdout)
		return 0
	}
	fs := flag.NewFlagSet("sortie ui", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "Compare a workflow with its board")
	err := fs.Parse(args)
	if err == nil {
		redact.AddEnviron(os.Environ())
		redact.AddEnviron(config.DotEnvEntries())
		if *check {
			var path string
			if path, err = resolveWorkflowPath(fs.Args()); err == nil {
				err = checkWorkflowNames(ctx, path, stdout, stderr)
			}
		} else {
			err = runInterface(ctx, fs.Args(), stdout)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "sortie ui: %s\n", redact.Mask(err.Error())) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	return 0
}

// opensInterface reports whether sortie without arguments is a person asking
// for the interface rather than a workflow to run.
func opensInterface(args []string, stdout io.Writer) bool {
	return len(args) == 0 && interactive(stdout) && !fileExists("WORKFLOW.md")
}

func interactive(stdout io.Writer) bool {
	out, ok := stdout.(*os.File)
	return ok && isTerminal(out) && isTerminal(os.Stdin)
}

func runInterface(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) > 1 {
		return errors.New("too many arguments")
	}
	if !interactive(stdout) {
		return errors.New("the interface needs a terminal")
	}
	folder := "."
	if len(args) == 1 {
		folder = args[0]
	}
	folder, err := filepath.Abs(folder)
	if err != nil {
		return err
	}
	repo, err := setup.Folder(ctx, folder)
	if err != nil && len(args) == 1 {
		return err
	}
	program, err := programPath()
	if err != nil {
		return err
	}

	// A log line would break the screen.
	logging.Setup(io.Discard, slog.LevelError, logging.FormatText)

	services := service.Manager{Program: program}
	updated, err := setup.Run(ctx, setup.Options{
		Version:  Version,
		Trackers: setupTrackers(),
		CIKinds:  registry.CIProviders.Kinds(),
		Repo:     repo,
		Connect:  connectProject,
		Check:    checkRendered,
		CheckCI:  checkProjectCI,
		Services: services,
		Live:     setup.LocalAPI{},
		Newer: func(ctx context.Context) (string, error) {
			latest, err := newUpdater().Latest(ctx)
			if err != nil || !selfupdate.Newer(currentVersion(), latest) {
				return "", err
			}
			return latest, nil
		},
		Update: func(ctx context.Context, version string) error {
			if err := newUpdater().Install(ctx, version, program); err != nil {
				return err
			}
			if _, err := services.RestartAll(ctx); err != nil {
				return fmt.Errorf("version %s is installed, but a project did not start again: %w", version, err)
			}
			return nil
		},
		Refresh: 5 * time.Second,
	})
	if err != nil {
		return err
	}
	if updated != "" {
		fmt.Fprintf(stdout, "Sortie is now version %s. Run sortie again to open it.\n", updated) //nolint:errcheck // stdout write failure is unrecoverable
	}
	return nil
}

func setupTrackers() []setup.Tracker {
	var trackers []setup.Tracker
	for _, kind := range registry.Trackers.Kinds() {
		if meta, _ := registry.Trackers.Meta(kind); meta.Setup != nil {
			trackers = append(trackers, setup.Tracker{Kind: kind, TrackerSetup: *meta.Setup})
		}
	}
	return trackers
}

// connectProject opens the project's tracker with the token of its .env file,
// or with the one a person just typed.
func connectProject(s project.Settings) (domain.TrackerAdapter, error) {
	token := s.Credential
	if token == "" {
		var err error
		if token, err = config.ResolveFromEnvFile(s.TokenReference(), s.EnvFile); err != nil {
			return nil, fmt.Errorf("token: %w", err)
		}
	}
	redact.Add("tracker.api_key", token)
	return newSetupTracker(config.TrackerConfig{
		Kind: s.Kind, Endpoint: s.Endpoint, Project: s.Project, APIKey: token, QueryFilter: s.QueryFilter,
		ActiveStates: project.StatesFor(s.States, project.RoleStart, project.RoleWorking),
	}, nil)
}

// checkProjectCI reads the CI of the shared branch as a publish will.
func checkProjectCI(ctx context.Context, s project.Settings) error {
	slash := strings.LastIndex(s.CIRepository, "/")
	if slash <= 0 || slash == len(s.CIRepository)-1 {
		return errors.New("ci repository: write it as owner/name")
	}
	provider, err := publishCI(ctx, config.ServiceConfig{}, &publish.Automatic{CI: s.CI, TokenCommand: s.CITokenCommand})
	if err != nil {
		return err
	}
	result, err := provider.FetchCIStatus(ctx, s.CIRepository[:slash], s.CIRepository[slash+1:], s.Branch)
	if err != nil {
		return err
	}
	if len(result.CheckRuns) == 0 {
		return setup.ErrNoCI
	}
	return nil
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func newSetupTracker(tracker config.TrackerConfig, cfg *config.ServiceConfig) (domain.TrackerAdapter, error) {
	construct, err := registry.Trackers.Get(tracker.Kind)
	if err != nil {
		return nil, err
	}
	settings := trackerConfigMap(tracker)
	settings["user_agent"] = "sortie-setup/" + Version
	if cfg != nil {
		config.MergeAdapterExtensions(settings, *cfg, tracker.Kind)
	}
	return construct(settings)
}

// checkRendered loads the text as Sortie will, so an answer the workflow
// format refuses is reported before anything is written.
func checkRendered(text string) error {
	dir, err := os.MkdirTemp("", "sortie-setup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // best-effort cleanup
	path := filepath.Join(dir, "WORKFLOW.md")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return err
	}
	_, _, _, err = loadForSetup(path)
	return err
}

func loadForSetup(path string) (map[string]any, config.ServiceConfig, publish.Config, error) {
	wf, err := workflow.Load(path)
	if err != nil {
		return nil, config.ServiceConfig{}, publish.Config{}, err
	}
	cfg, err := config.NewServiceConfig(wf.Config, config.WithLiteralSettings(registry.LiteralSettingsOf))
	if err != nil {
		return nil, config.ServiceConfig{}, publish.Config{}, err
	}
	var settings publish.Config
	if raw, ok := wf.Config["publish"]; ok {
		settings, err = publish.ParseConfig(raw, trackerStates(cfg))
	}
	return wf.Config, cfg, settings, err
}

func checkWorkflowNames(ctx context.Context, path string, stdout io.Writer, stderr io.Writer) error {
	raw, cfg, settings, err := loadForSetup(path)
	if err != nil {
		return err
	}
	tracker, err := newSetupTracker(cfg.Tracker, &cfg)
	if err != nil {
		return err
	}
	if closer, ok := tracker.(io.Closer); ok {
		defer closer.Close() //nolint:errcheck // best-effort cleanup at exit
	}
	report, err := setup.Check(ctx, tracker, stateUses(raw, cfg, settings), cfg.Questions.Expert)
	if err != nil {
		return err
	}
	if len(report.Problems) == 0 {
		fmt.Fprintf(stdout, "Every name in %s exists on the board.\n", path) //nolint:errcheck // stdout write failure is unrecoverable
		return nil
	}
	for _, problem := range report.Problems {
		fmt.Fprintln(stderr, redact.Mask(problem)) //nolint:errcheck // stderr write failure is unrecoverable
	}
	names := make([]string, len(report.States))
	for i, state := range report.States {
		names[i] = fmt.Sprintf("%q", state.Name)
	}
	fmt.Fprintf(stderr, "States on the board: %s\n", strings.Join(names, ", ")) //nolint:errcheck // stderr write failure is unrecoverable
	return errNamesNotFound
}

// stateUses lists every tracker state the workflow names.
func stateUses(raw map[string]any, cfg config.ServiceConfig, settings publish.Config) []setup.Use {
	var uses []setup.Use
	add := func(field string, states ...string) {
		for _, state := range states {
			uses = append(uses, setup.Use{Field: field, State: state})
		}
	}
	add("tracker.active_states", cfg.Tracker.ActiveStates...)
	add("tracker.in_progress_state", cfg.Tracker.InProgressState)
	add("tracker.handoff_state", cfg.Tracker.HandoffState)
	add("tracker.no_change_state", cfg.Tracker.NoChangeState)
	add("tracker.unblock_states", cfg.Tracker.UnblockStates...)
	add("tracker.terminal_states", cfg.Tracker.TerminalStates...)
	add("questions.state", cfg.Questions.State)
	if settings.FromState != cfg.Tracker.HandoffState {
		add("publish.from_state", settings.FromState)
	}
	add("publish.target_state", settings.TargetState)

	limited := make([]string, 0, len(cfg.Agent.MaxConcurrentByState))
	for state := range cfg.Agent.MaxConcurrentByState {
		limited = append(limited, state)
	}
	slices.Sort(limited)
	add("agent.max_concurrent_agents_by_state", limited...)

	reactions, _ := raw["reactions"].(map[string]any)
	merge, _ := reactions["merge_completion"].(map[string]any)
	target, _ := merge["target_state"].(string)
	add("reactions.merge_completion.target_state", target)
	return uses
}
