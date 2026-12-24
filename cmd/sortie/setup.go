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

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/logging"
	"github.com/sortie-ai/sortie/internal/publish"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/registry"
	"github.com/sortie-ai/sortie/internal/setup"
	"github.com/sortie-ai/sortie/internal/workflow"
)

const tokenVariable = "SORTIE_TRACKER_API_KEY"

// errNamesNotFound ends a check whose problems are already printed.
var errNamesNotFound = errors.New("some names are not on the board")

// runSetup writes a workflow with the assistant, or with --check compares an
// existing one with its board.
func runSetup(ctx context.Context, args []string, stdout io.Writer, stderr io.Writer) int {
	if containsHelpFlag(args) {
		printSetupHelp(stdout)
		return 0
	}
	fs := flag.NewFlagSet("sortie setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "Check the names of an existing workflow")
	err := fs.Parse(args)
	var path string
	if err == nil {
		path, err = resolveWorkflowPath(fs.Args())
	}
	if err == nil {
		redact.AddEnviron(os.Environ())
		redact.AddEnviron(config.DotEnvEntries())
		if *check {
			err = checkWorkflowNames(ctx, path, stdout, stderr)
		} else {
			err = runAssistant(ctx, path, stdout)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "sortie setup: %s\n", redact.Mask(err.Error())) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	return 0
}

func runAssistant(ctx context.Context, path string, stdout io.Writer) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s already exists; name another file, or check it with sortie setup --check", path)
	}
	if out, ok := stdout.(*os.File); !ok || !isTerminal(out) || !isTerminal(os.Stdin) {
		return errors.New("the assistant needs a terminal")
	}
	known, err := config.NewServiceConfig(map[string]any{}, config.WithLiteralSettings(registry.LiteralSettingsOf))
	if err != nil {
		return err
	}
	var trackers []setup.Tracker
	for _, kind := range registry.Trackers.Kinds() {
		if meta, _ := registry.Trackers.Meta(kind); meta.Setup != nil {
			trackers = append(trackers, setup.Tracker{Kind: kind, TrackerSetup: *meta.Setup})
		}
	}

	// A log line would break the screen.
	logging.Setup(io.Discard, slog.LevelError, logging.FormatText)

	var envFile string
	done, err := setup.Run(ctx, setup.Options{
		Trackers: trackers,
		Kind:     setup.Setting{Value: known.Tracker.Kind, Source: "SORTIE_TRACKER_KIND"},
		Endpoint: setup.Setting{Value: known.Tracker.Endpoint, Source: "SORTIE_TRACKER_ENDPOINT"},
		Project:  setup.Setting{Value: known.Tracker.Project, Source: "SORTIE_TRACKER_PROJECT"},
		Token:    setup.Setting{Value: known.Tracker.APIKey, Source: tokenVariable},
		Comment:  "Published to {{ .branch }} in commit {{ .merge }}.",
		Connect: func(plan setup.Plan) (domain.TrackerAdapter, error) {
			redact.Add("tracker.api_key", plan.Token)
			return newSetupTracker(config.TrackerConfig{Kind: plan.Kind, Endpoint: plan.Endpoint, Project: plan.Project, APIKey: plan.Token}, nil)
		},
		Write: func(plan setup.Plan) error {
			var err error
			envFile, err = writeSetup(plan, path, known.Tracker.APIKey == "")
			return err
		},
	})
	if err != nil {
		return err
	}
	if !done {
		fmt.Fprintln(stdout, "Cancelled. Nothing was written.") //nolint:errcheck // stdout write failure is unrecoverable
		return nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Wrote %s\n", path)
	if envFile != "" {
		fmt.Fprintf(&b, "Saved the token in %s, readable only by you\n", envFile)
	}
	b.WriteString("\nNext:\n")
	if envFile != "" {
		fmt.Fprintf(&b, "  export SORTIE_ENV_FILE=%q\n", envFile)
	}
	fmt.Fprintf(&b, "  sortie --dry-run %q    See which issues it would start\n  sortie %q              Start working\n", path, path)
	_, err = io.WriteString(stdout, b.String())
	return err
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

// writeSetup writes the plan's workflow to path and, with saveToken, its token
// to a file of its own, whose path it returns. It replaces no file, and a
// failure leaves neither behind.
func writeSetup(plan setup.Plan, path string, saveToken bool) (envFile string, err error) {
	text, err := setup.Render(plan)
	if err != nil {
		return "", err
	}
	if err := checkRendered(text); err != nil {
		return "", err
	}

	if saveToken {
		dir, dirErr := os.UserConfigDir()
		if dirErr != nil {
			return "", dirErr
		}
		envFile = filepath.Join(dir, "sortie", plan.Name()+".env")
		if err := os.MkdirAll(filepath.Dir(envFile), 0o700); err != nil {
			return "", err
		}
		// The reader strips one pair of quotes and nothing else.
		entry := tokenVariable + `="` + plan.Token + "\"\n"
		err = writeNew(envFile, entry)
		if errors.Is(err, os.ErrExist) {
			saved, readErr := os.ReadFile(envFile) //nolint:gosec // the path is derived from the operator's own configuration directory
			if readErr != nil || string(saved) != entry {
				return "", fmt.Errorf("%s holds another token; set SORTIE_ENV_FILE to use it, or delete it to save this one", envFile)
			}
		} else if err != nil {
			return "", err
		} else {
			created := envFile
			defer func() {
				if err != nil {
					os.Remove(created) //nolint:errcheck // the write error is the one to report
				}
			}()
		}
	}
	if err = writeNew(path, text); err != nil {
		return "", err
	}
	return envFile, nil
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
	if err := writeNew(path, text); err != nil {
		return err
	}
	_, _, _, err = loadForSetup(path)
	return err
}

// writeNew creates path, readable only by its owner, and fails when it exists.
func writeNew(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the operator names the file
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(path) //nolint:errcheck // the write error is the one to report
	}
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
