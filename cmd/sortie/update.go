package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sortie-ai/sortie/internal/selfupdate"
	"github.com/sortie-ai/sortie/internal/service"
)

// currentVersion is the running program's version. A test may pin it.
var currentVersion = func() string { return Version }

// newUpdater builds the updater behind runUpdate. A test may pin it.
// SORTIE_BASE_URL overrides the release page, for a local mirror or a fork.
var newUpdater = func() selfupdate.Updater {
	return selfupdate.Updater{BaseURL: os.Getenv("SORTIE_BASE_URL")}
}

// executablePath resolves the running program's own path. A test may pin it.
var executablePath = func() (string, error) { return os.Executable() }

// programPath returns the file of the running program, behind any link to it.
func programPath() (string, error) {
	path, err := executablePath()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return path, nil
}

// restartProjects starts the projects that are on again, so that they run the
// installed program. A test may pin it.
var restartProjects = func(ctx context.Context, program string, stdout io.Writer) error {
	restarted, err := service.Manager{Program: program}.RestartAll(ctx)
	for _, repo := range restarted {
		fmt.Fprintf(stdout, "Started again: %s\n", repo) //nolint:errcheck // stdout write failure is unrecoverable
	}
	return err
}

func runUpdate(ctx context.Context, args []string, stdout io.Writer, stderr io.Writer) int {
	if containsHelpFlag(args) {
		printUpdateHelp(stdout)
		return 0
	}
	check := false
	fs := flag.NewFlagSet("sortie update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&check, "check", false, "Only report the current and latest versions")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUpdateHelp(stdout)
			return 0
		}
		fmt.Fprintf(stderr, "sortie update: %s\n", err) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sortie update: unexpected arguments: %s\n", fs.Arg(0)) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}

	updater := newUpdater()
	current := currentVersion()
	if !check && (current == "dev" || current == "") {
		fmt.Fprintf(stdout, "sortie is a development build (%s); update only replaces a released build\n", current) //nolint:errcheck // stdout write failure is unrecoverable
		return 0
	}
	latest, err := updater.Latest(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "sortie update: %s\n", err) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	if check {
		fmt.Fprintf(stdout, "current: %s\nlatest:  %s\n", current, latest) //nolint:errcheck // stdout write failure is unrecoverable
		return 0
	}
	if !selfupdate.Newer(current, latest) {
		fmt.Fprintf(stdout, "sortie %s is already up to date\n", current) //nolint:errcheck // stdout write failure is unrecoverable
		return 0
	}

	target, err := programPath()
	if err != nil {
		fmt.Fprintf(stderr, "sortie update: %s\n", err) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	fmt.Fprintf(stdout, "Updating sortie from %s to %s...\n", current, latest) //nolint:errcheck // stdout write failure is unrecoverable
	if err := updater.Install(ctx, latest, target); err != nil {
		fmt.Fprintf(stderr, "sortie update: %s\n", err) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	fmt.Fprintf(stdout, "Updated sortie from %s to %s.\n", current, latest) //nolint:errcheck // stdout write failure is unrecoverable
	if err := restartProjects(ctx, target, stdout); err != nil {
		fmt.Fprintf(stderr, "sortie update: %s\n", err) //nolint:errcheck // stderr write failure is unrecoverable
		return 1
	}
	return 0
}
