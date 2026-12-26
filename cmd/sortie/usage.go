package main

import (
	"fmt"
	"io"
)

func printHelp(w io.Writer) {
	fmt.Fprint(w, //nolint:errcheck // help output write failure is unrecoverable
		`Turn issue tracker tickets into autonomous coding agent sessions.

Usage:
  sortie [flags] [workflow-path]
  sortie <command> [flags]

Commands:
  ui                        Set up, change, and switch on your projects; also sortie
                            alone, where there is no WORKFLOW.md
  validate                  Validate a workflow file without running it
  stats                     Summarize past runs: outcomes, duration, and cost
  publish                   Merge, check, and push an issue's finished work
  mcp-server                Start the MCP stdio server for agent-to-orchestrator communication
  update                    Check for a newer release and install it

Flags:
  -h, --help                Print this help message and quit
  -V, --version             Print program's version information and quit
  -dumpversion              Print the version of the program and don't do anything else

Run options:
  --dry-run                 Run one poll cycle without spawning agents, then exit
  --once                    Poll once, finish the issues found, then exit
  --once-result PATH        With --once, write each issue's latest outcome to PATH as JSON
  --env-file PATH           Path to .env file for config overrides
  --log-level LEVEL         Log verbosity: debug, info, warn, error (default: info)
  --log-format FORMAT       Log output format: text, json (default: text)
  --host ADDRESS            HTTP server bind address (default: 127.0.0.1)
  --port PORT               HTTP server port, 0 to disable (default: 7678)

Examples:
  sortie WORKFLOW.md                     Run orchestrator with a workflow
  sortie --dry-run WORKFLOW.md           Validate config and poll once without writing state
  sortie --once WORKFLOW.md              Finish the issues ready now, then exit
  sortie validate --format json w.md     Check workflow syntax, output as JSON
  sortie stats --since 24h               Summarize the last 24 hours of runs

Exit status:
  0   Shut down normally; with --once, each issue's last run succeeded or
      nothing was ready
  1   Startup failed; with --once, also when the single poll failed
  2   With --once, an issue's last run did not succeed, a spend ceiling held
      an issue, or a signal stopped the work

Learn more:
  https://docs.sortie-ai.com
`)
}

func printUpdateHelp(w io.Writer) {
	fmt.Fprint(w, //nolint:errcheck // help output write failure is unrecoverable
		`Check for a newer release and install it.

With --check, prints the current and latest versions and changes
nothing. Without it, downloads the latest release when it is newer,
verifies its checksum, and replaces this program. A development build
is not replaced.

Usage:
  sortie update [flags]

Flags:
  --check           Only report the current and latest versions

Global flags:
  -h, --help        Print this help message and quit

Examples:
  sortie update --check
  sortie update
`)
}

func printValidateHelp(w io.Writer) {
	fmt.Fprint(w, //nolint:errcheck // help output write failure is unrecoverable
		`Validate a workflow file without running the orchestrator.

Checks syntax, required fields, adapter configuration, and dispatch
rule routing. Exits with a non-zero code if validation fails.

Usage:
  sortie validate [flags] [workflow-path]

Flags:
  --format FORMAT        Output format: text, json (default: text)
  --render EVENT[:CASE]  Print what each notification template sends for the
                         event, under full and bare sample values. A case
                         narrows an event whose facts take variant shapes.
                         Prints nothing when validation reports an error.

Global flags:
  -h, --help        Print this help message and quit

Examples:
  sortie validate WORKFLOW.md
  sortie validate --format json WORKFLOW.md
  sortie validate --render session.failed WORKFLOW.md
`)
}

func printStatsHelp(w io.Writer) {
	fmt.Fprint(w, //nolint:errcheck // help output write failure is unrecoverable
		`Summarize how past runs went and what they cost.

Each time an agent session finishes, sortie records the outcome. This
command reads that history back and reports how many runs there were and
on how many issues, how many succeeded, how long they took, and what they
cost. The same figures are broken down by outcome, by coding agent, by
dispatch rule, by prompt template, by the model each run was configured with,
by where each run's usage figures came from, by stage chain, by retry
trigger, and by what started each run. A token or cost figure that counts
only part of its runs is marked as a lower bound. Each stage chain also gets
a funnel: for every stage, the passes that reached it and how each one left
it.

The database is opened read-only, so this is safe to run while the
orchestrator is working.

Usage:
  sortie stats [flags] [workflow-path]

Flags:
  --format FORMAT   Output format: text, json (default: text)
  --since VALUE     Count only runs that finished at or after this point
                    (default: no limit)
  --until VALUE     Count only runs that finished before this point
                    (default: no limit)

--since and --until each accept one of:
  an exact timestamp        2026-07-01T00:00:00Z
  a calendar date           2026-07-01
  an age counted from now   24h, 90m, or 45s (any Go duration)

Global flags:
  -h, --help        Print this help message and quit

Examples:
  sortie stats                           Summarize every recorded run
  sortie stats --since 24h               Summarize the last 24 hours
  sortie stats --since 2026-07-01 --format json WORKFLOW.md
`)
}

func printSetupHelp(w io.Writer) {
	fmt.Fprint(w, //nolint:errcheck // help output write failure is unrecoverable
		`Set up, change, and switch on your projects in a terminal interface.

Opens the project of the repository you are in, or its setup when it has
none, and lists the others. The settings of a project are in the folder
.ia_agent_4_mcp_kbn of its repository, which Git ignores. They name the
.env file and the variable that hold the tracker's token, never the token.
The token you type is written to that .env file, which Git must ignore.

A project that is on is a systemd service of your user. It starts with
the computer.

With --check, compares the state names and the expert of a workflow with
the board, and exits with status 1 when one is not there.

Usage:
  sortie ui [folder]
  sortie ui --check [workflow-path]

Flags:
  --check           Check a workflow instead of opening the interface

Global flags:
  -h, --help        Print this help message and quit

Examples:
  sortie ui
  sortie ui ~/work/shop
  sortie ui --check WORKFLOW.md
`)
}

func printPublishHelp(w io.Writer) {
	fmt.Fprint(w, //nolint:errcheck // help output write failure is unrecoverable
		`Publish an issue's finished work. Running this command is the approval.

Commits the issue's worktree, merges it into publish.branch in a temporary
worktree, runs publish.commands on the result, and pushes it. Only after the
push does it comment on the issue, move it to publish.target_state, and
remove the worktree. A failure before the push changes neither the remote nor
the issue. After a later failure, run it again to finish.

With publish.automatic, Sortie publishes finished issues itself and this
command refuses to run.

Usage:
  sortie publish <issue> [workflow-path]

Global flags:
  -h, --help        Print this help message and quit

Examples:
  sortie publish PROJ-123
  sortie publish PROJ-123 WORKFLOW.md
`)
}

func printMCPServerHelp(w io.Writer) {
	fmt.Fprint(w, //nolint:errcheck // help output write failure is unrecoverable
		`Start the MCP stdio server for agent-to-orchestrator communication.

The server communicates over stdin/stdout using JSON-RPC per the Model
Context Protocol specification. It is intended to be spawned by the
agent runtime, not run manually.

Usage:
  sortie mcp-server [flags]

Flags:
  --workflow PATH   Absolute path to workflow file (required)
  --http            Serve MCP over streamable HTTP on a loopback port
                    instead of stdio; requires SORTIE_TOOL_SERVER_BEARER
                    and exits when standard input closes

Global flags:
  -h, --help        Print this help message and quit
`)
}

// interceptShortFlags scans args for short help (-h, -help) and short
// version (-V) flags before the flag package sees them. Subcommand
// tokens and the POSIX "--" terminator stop the scan immediately.
func interceptShortFlags(args []string) string {
	for _, arg := range args {
		if arg == "ui" || arg == "setup" || arg == "validate" || arg == "stats" || arg == "publish" || arg == "mcp-server" || arg == "update" {
			return ""
		}
		if arg == "--" {
			return ""
		}
		if arg == "-h" || arg == "-help" {
			return "help"
		}
		if arg == "-V" {
			return "version"
		}
	}
	return ""
}

// containsHelpFlag reports whether args contains a help flag (-h, -help,
// or --help) before a POSIX "--" terminator.
func containsHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-h" || arg == "-help" || arg == "--help" {
			return true
		}
	}
	return false
}
