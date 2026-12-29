package publish

import (
	"errors"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"unicode"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/workspacekit"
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
	Remote       string
	FromState    string
	TargetState  string
	Repositories []Repository // in the order they are pushed
	TimeoutMS    int
	Env          map[string]string // variables for Git, with the repositories' hooks, and for the checks
	Exclude      []string          // paths never committed besides Sortie's own, matched at any depth

	// DeliveryNote makes the agent's note, when it left one, the comment on the
	// issue. See [NotePath].
	DeliveryNote bool

	// Automatic is nil when a person publishes with the command.
	Automatic *Automatic

	commitMessage *template.Template
	comment       *template.Template
}

// Repository is one repository of the workspace.
type Repository struct {
	Path     string // slash-separated and relative to the workspace; "" when the workspace is the repository
	Branch   string // the shared branch
	Commands []string
	ReadOnly bool // the agent may read it, and nothing of it is published

	// With Automatic, CI of Owner/Repo confirms a push, unless passing
	// Commands before it is enough.
	Owner, Repo string
	ChecksOnly  bool
}

// Automatic is the validated publish.automatic block: the orchestrator
// publishes a finished issue itself and moves it once CI passes, or once it is
// pushed where the checks are enough.
type Automatic struct {
	CI           string // CI provider kind; may be "" when no repository waits for CI
	TokenCommand string // prints the provider's token; "" uses the provider's own settings
	TimeoutMS    int
	MaxAttempts  int

	failureComment *template.Template
}

// WaitsForCI reports whether CI has to confirm the push of any repository.
func (c Config) WaitsForCI() bool {
	return c.Automatic != nil && slices.ContainsFunc(c.Repositories, func(r Repository) bool { return !r.ReadOnly && !r.ChecksOnly })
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
	var only Repository // the workspace itself, without a repositories key

	for key, value := range m {
		var err error
		switch key {
		case "remote":
			cfg.Remote, err = stringValue(value)
		case "branch":
			only.Branch, err = stringValue(value)
		case "from_state":
			cfg.FromState, err = stringValue(value)
		case "target_state":
			cfg.TargetState, err = stringValue(value)
		case "commit_message":
			commitMessage, err = stringValue(value)
		case "comment":
			comment, err = stringValue(value)
		case "delivery_note":
			cfg.DeliveryNote, err = boolValue(value)
		case "commands":
			only.Commands, err = stringList(value)
		case "env":
			cfg.Env, err = envValue(value)
		case "exclude":
			cfg.Exclude, err = stringList(value)
		case "timeout_ms":
			cfg.TimeoutMS, err = positiveInt(value)
		case "repositories":
			cfg.Repositories, err = parseRepositories(value)
		case "automatic":
			cfg.Automatic, err = parseAutomatic(value, &only)
		default:
			err = errors.New("unknown key")
		}
		if err != nil {
			return Config{}, fmt.Errorf("publish.%s: %w", key, err)
		}
	}

	if err := checkName(cfg.Remote); err != nil {
		return Config{}, fmt.Errorf("publish.remote: %w", err)
	}
	if cfg.Repositories != nil {
		for _, beside := range []struct {
			key string
			set bool
		}{{"branch", only.Branch != ""}, {"commands", only.Commands != nil}, {"automatic: repository", only.Repo != ""}, {"automatic: checks_only", only.ChecksOnly}} {
			if beside.set {
				return Config{}, fmt.Errorf("publish.%s: set it in each of publish.repositories", beside.key)
			}
		}
	} else {
		cfg.Repositories = []Repository{only}
	}
	for _, r := range cfg.Repositories {
		if err := r.validate(cfg.Automatic != nil); err != nil {
			if r.Path != "" {
				return Config{}, fmt.Errorf("publish.repositories: %s: %w", r.Path, err)
			}
			return Config{}, fmt.Errorf("publish.%w", err)
		}
	}
	if cfg.WaitsForCI() && cfg.Automatic.CI == "" {
		return Config{}, errors.New("publish.automatic: ci: required")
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

func checkName(name string) error {
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \t\n:+*?[\\^~") {
		return fmt.Errorf("%q is not a usable name", name)
	}
	return nil
}

func (r Repository) validate(automatic bool) error {
	if err := checkName(r.Branch); err != nil {
		return fmt.Errorf("branch: %w", err)
	}
	if r.ReadOnly {
		if r.Commands != nil || r.Repo != "" || r.ChecksOnly {
			return errors.New("read_only: such a repository is not published, and has no commands, checks_only, or CI repository")
		}
		return nil
	}
	if len(r.Commands) == 0 {
		return errors.New("commands: at least one check is required")
	}
	if r.ChecksOnly && r.Repo != "" {
		return errors.New("checks_only: no CI is waited for, so leave out repository, or leave out checks_only to wait for the CI")
	}
	if automatic && !r.ChecksOnly && r.Repo == "" {
		if r.Path == "" {
			return errors.New("automatic: repository: required")
		}
		return errors.New("repository: required with publish.automatic")
	}
	return nil
}

// parseRepositories reads the list for a workspace that holds one worktree per
// repository.
func parseRepositories(value any) ([]Repository, error) {
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return nil, errors.New("must be a list of repositories")
	}
	list := make([]Repository, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("each must be a mapping")
		}
		r, err := parseRepository(m)
		if err != nil {
			return nil, err
		}
		for _, other := range list {
			if r.Path == other.Path || strings.HasPrefix(r.Path, other.Path+"/") || strings.HasPrefix(other.Path, r.Path+"/") {
				return nil, fmt.Errorf("%s and %s: one cannot contain the other", other.Path, r.Path)
			}
		}
		list = append(list, r)
	}
	if !slices.ContainsFunc(list, func(r Repository) bool { return !r.ReadOnly }) {
		return nil, errors.New("at least one must not be read_only")
	}
	return list, nil
}

func parseRepository(m map[string]any) (Repository, error) {
	var r Repository
	where, err := stringValue(m["path"])
	if err == nil {
		r.Path = path.Clean(where)
		first, _, _ := strings.Cut(r.Path, "/")
		if r.Path == "." || !filepath.IsLocal(filepath.FromSlash(r.Path)) || first == workspacekit.SortieDir || strings.ContainsFunc(r.Path, unicode.IsControl) {
			err = fmt.Errorf("%q is not a folder inside the workspace", where)
		}
	}
	if err != nil {
		return r, fmt.Errorf("path: %w", err)
	}
	for key, value := range m {
		var err error
		switch key {
		case "path":
		case "branch":
			r.Branch, err = stringValue(value)
		case "commands":
			r.Commands, err = stringList(value)
		case "repository":
			r.Owner, r.Repo, err = ownerAndName(value)
		case "read_only":
			r.ReadOnly, err = boolValue(value)
		case "checks_only":
			r.ChecksOnly, err = boolValue(value)
		default:
			err = errors.New("unknown key")
		}
		if err != nil {
			return r, fmt.Errorf("%s: %s: %w", r.Path, key, err)
		}
	}
	return r, nil
}

func ownerAndName(value any) (owner, name string, err error) {
	repository, err := stringValue(value)
	if err != nil {
		return "", "", err
	}
	slash := strings.LastIndex(repository, "/")
	if slash <= 0 || slash == len(repository)-1 {
		return "", "", errors.New("must be owner/name")
	}
	return repository[:slash], repository[slash+1:], nil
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

// parseAutomatic reads the block. What it says of the repository goes to only.
func parseAutomatic(value any, only *Repository) (*Automatic, error) {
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
			only.Owner, only.Repo, err = ownerAndName(value)
		case "checks_only":
			only.ChecksOnly, err = boolValue(value)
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

func boolValue(v any) (bool, error) {
	b, ok := v.(bool)
	if !ok {
		return false, errors.New("must be true or false")
	}
	return b, nil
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
