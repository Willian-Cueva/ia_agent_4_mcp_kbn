package publish

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/sortie-ai/sortie/internal/domain"
)

const (
	defaultRemote        = "origin"
	defaultTimeoutMS     = 600000
	defaultCommitMessage = "feat: {{ .title }} ({{ .identifier }})"
	defaultComment       = "Published to {{ .branch }} in commit {{ .merge }}."

	defaultCITimeoutMS    = 1800000
	defaultMaxAttempts    = 3
	defaultFailureComment = "Not published to {{ .branch }}: {{ .reason }}. A person needs to look at it."
)

// Config is the validated publish block of a workflow.
type Config struct {
	Remote      string
	Branch      string
	FromState   string
	TargetState string
	Commands    []string
	TimeoutMS   int
	Env         map[string]string // variables for Git, with the repository's hooks, and for Commands
	Exclude     []string          // paths never committed besides Sortie's own, matched at any depth

	// Automatic is nil when a person publishes with the command.
	Automatic *Automatic

	commitMessage *template.Template
	comment       *template.Template
}

// Automatic is the validated publish.automatic block: the orchestrator
// publishes a finished issue itself and moves it once CI passes.
type Automatic struct {
	CI           string // CI provider kind
	Owner, Repo  string
	TokenCommand string // prints the provider's token; "" uses the provider's own settings
	TimeoutMS    int
	MaxAttempts  int

	failureComment *template.Template
}

// ParseConfig validates raw, the value of the publish block, against the
// tracker states of the same workflow. The handoff state is the default of
// from_state.
func ParseConfig(raw any, states domain.TrackerStates) (Config, error) {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return Config{}, errors.New("publish: block is missing, empty, or not a mapping")
	}
	cfg := Config{Remote: defaultRemote, FromState: states.Handoff, TimeoutMS: defaultTimeoutMS, Exclude: []string{".atl"}}
	commitMessage, comment := defaultCommitMessage, defaultComment

	for key, value := range m {
		var err error
		switch key {
		case "remote":
			cfg.Remote, err = stringValue(value)
		case "branch":
			cfg.Branch, err = stringValue(value)
		case "from_state":
			cfg.FromState, err = stringValue(value)
		case "target_state":
			cfg.TargetState, err = stringValue(value)
		case "commit_message":
			commitMessage, err = stringValue(value)
		case "comment":
			comment, err = stringValue(value)
		case "commands":
			cfg.Commands, err = stringList(value)
		case "env":
			cfg.Env, err = envValue(value)
		case "exclude":
			cfg.Exclude, err = stringList(value)
		case "timeout_ms":
			cfg.TimeoutMS, err = positiveInt(value)
		case "automatic":
			cfg.Automatic, err = parseAutomatic(value)
		default:
			err = errors.New("unknown key")
		}
		if err != nil {
			return Config{}, fmt.Errorf("publish.%s: %w", key, err)
		}
	}

	for _, name := range []struct{ key, value string }{{"remote", cfg.Remote}, {"branch", cfg.Branch}} {
		if name.value == "" || strings.HasPrefix(name.value, "-") || strings.ContainsAny(name.value, " \t\n:+*?[\\^~") {
			return Config{}, fmt.Errorf("publish.%s: %q is not a usable name", name.key, name.value)
		}
	}
	if len(cfg.Commands) == 0 {
		return Config{}, errors.New("publish.commands: at least one check is required")
	}
	if cfg.Automatic != nil {
		return finishAutomatic(cfg, states, commitMessage, comment, m["from_state"] != nil)
	}
	if cfg.FromState == "" {
		return Config{}, errors.New("publish.from_state: required when tracker.handoff_state is not set")
	}
	if cfg.TargetState == "" {
		return Config{}, errors.New("publish.target_state: required")
	}
	if strings.EqualFold(cfg.FromState, cfg.TargetState) {
		return Config{}, errors.New("publish.target_state: must differ from the state an issue is published from")
	}
	if err := checkTarget(cfg, states); err != nil {
		return Config{}, err
	}
	if containsState(states.Active, cfg.FromState) {
		return Config{}, fmt.Errorf("publish.from_state: %q is an active state, in which an agent may be working", cfg.FromState)
	}
	return withTexts(cfg, commitMessage, comment)
}

// finishAutomatic completes a block whose issues never wait for a person's
// approval: they go from the state they were worked in to the handoff state.
func finishAutomatic(cfg Config, states domain.TrackerStates, commitMessage, comment string, fromSet bool) (Config, error) {
	if fromSet {
		return Config{}, errors.New("publish.from_state: has no use with publish.automatic")
	}
	cfg.FromState = ""
	if cfg.TargetState == "" {
		cfg.TargetState = states.Handoff
	}
	if cfg.TargetState == "" || !strings.EqualFold(cfg.TargetState, states.Handoff) {
		return Config{}, errors.New("publish.target_state: with publish.automatic, it is tracker.handoff_state, which must be set")
	}
	if err := checkTarget(cfg, states); err != nil {
		return Config{}, err
	}
	return withTexts(cfg, commitMessage, comment)
}

func parseAutomatic(value any) (*Automatic, error) {
	m, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("must be a mapping")
	}
	auto := &Automatic{TimeoutMS: defaultCITimeoutMS, MaxAttempts: defaultMaxAttempts}
	failureComment := defaultFailureComment
	for key, value := range m {
		var err error
		switch key {
		case "ci":
			auto.CI, err = stringValue(value)
		case "repository":
			var repository string
			if repository, err = stringValue(value); err == nil {
				slash := strings.LastIndex(repository, "/")
				if slash <= 0 || slash == len(repository)-1 {
					err = errors.New("must be owner/name")
				} else {
					auto.Owner, auto.Repo = repository[:slash], repository[slash+1:]
				}
			}
		case "token_command":
			auto.TokenCommand, err = stringValue(value)
		case "failure_comment":
			failureComment, err = stringValue(value)
		case "timeout_ms":
			auto.TimeoutMS, err = positiveInt(value)
		case "max_attempts":
			auto.MaxAttempts, err = positiveInt(value)
		default:
			err = errors.New("unknown key")
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
	}
	if auto.CI == "" {
		return nil, errors.New("ci: required")
	}
	if auto.Repo == "" {
		return nil, errors.New("repository: required")
	}
	var err error
	if auto.failureComment, err = parseTemplate(failureComment); err == nil {
		_, err = render(auto.failureComment, map[string]any{"identifier": "i", "title": "t", "url": "u", "branch": "b", "reason": "r"})
	}
	if err != nil {
		return nil, fmt.Errorf("failure_comment: %w", err)
	}
	return auto, nil
}

func checkTarget(cfg Config, states domain.TrackerStates) error {
	if containsState(states.Terminal, cfg.TargetState) {
		return fmt.Errorf("publish.target_state: %q is a terminal state; closing an issue is a person's decision", cfg.TargetState)
	}
	if containsState(states.Active, cfg.TargetState) {
		return fmt.Errorf("publish.target_state: %q is an active state, in which an agent may be working", cfg.TargetState)
	}
	return nil
}

// withTexts compiles the templates of cfg and proves that they render.
func withTexts(cfg Config, commitMessage, comment string) (Config, error) {
	var err error
	if cfg.commitMessage, err = parseTemplate(commitMessage); err != nil {
		return Config{}, fmt.Errorf("publish.commit_message: %w", err)
	}
	if cfg.comment, err = parseTemplate(comment); err != nil {
		return Config{}, fmt.Errorf("publish.comment: %w", err)
	}
	// A rerun finds the comment it already posted by the commit it names.
	const sample = "0123456789ab"
	text, err := render(cfg.comment, map[string]any{"identifier": "i", "title": "t", "url": "u", "branch": "b", "commit": "c", "merge": sample})
	if err != nil {
		return Config{}, fmt.Errorf("publish.comment: %w", err)
	}
	if !strings.Contains(text, sample) {
		return Config{}, errors.New("publish.comment: must include {{ .merge }}")
	}
	if _, err := render(cfg.commitMessage, map[string]any{"identifier": "i", "title": "t", "url": "u"}); err != nil {
		return Config{}, fmt.Errorf("publish.commit_message: %w", err)
	}
	return cfg, nil
}

func parseTemplate(text string) (*template.Template, error) {
	return template.New("publish").Option("missingkey=error").Parse(text)
}

func render(t *template.Template, data map[string]any) (string, error) {
	var b strings.Builder
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	text := strings.TrimSpace(b.String())
	if text == "" {
		return "", errors.New("renders an empty text")
	}
	return text, nil
}

func containsState(states []string, state string) bool {
	return slices.ContainsFunc(states, func(s string) bool { return strings.EqualFold(s, state) })
}

func stringValue(v any) (string, error) {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", errors.New("must be a non-empty text")
	}
	return strings.TrimSpace(s), nil
}

func stringList(v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, errors.New("must be a list of texts")
	}
	list := make([]string, 0, len(items))
	for _, item := range items {
		s, err := stringValue(item)
		if err != nil {
			return nil, errors.New("must be a list of non-empty texts")
		}
		list = append(list, s)
	}
	return list, nil
}

func positiveInt(v any) (int, error) {
	n, ok := v.(int)
	if !ok || n <= 0 || n > math.MaxInt32 {
		return 0, errors.New("must be a positive integer")
	}
	return n, nil
}

// envName is what a shell accepts as the name of a variable.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envValue reads variables. No error carries a value.
func envValue(value any) (map[string]string, error) {
	m, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("must be a mapping of names to text")
	}
	env := make(map[string]string, len(m))
	for name, value := range m {
		if !envName.MatchString(name) || strings.HasPrefix(name, "SORTIE_") || slices.Contains(repositoryVars, name) {
			return nil, fmt.Errorf("%q is not a usable variable name", name)
		}
		text, ok := value.(string)
		if !ok || strings.ContainsRune(text, 0) {
			return nil, fmt.Errorf("%s: must be text, in quotes when it is a number", name)
		}
		env[name] = text
	}
	return env, nil
}
