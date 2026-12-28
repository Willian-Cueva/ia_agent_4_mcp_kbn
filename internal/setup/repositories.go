package setup

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/project"
)

// unknown returns the names of the repositories that appeared in a general
// folder since its project was saved.
func unknown(folder string, s project.Settings) []string {
	if isRepository(folder) {
		return nil
	}
	var names []string
	for _, source := range detect(folder) {
		if indexOf(s.Repositories, source) < 0 {
			names = append(names, project.Repository{Source: source}.Name())
		}
	}
	return names
}

func indexOf(list []project.Repository, source string) int {
	return slices.IndexFunc(list, func(r project.Repository) bool { return r.Source == source })
}

// enterRepositories shows the repositories of the project, after looking for
// the ones that are in its folder.
func (m *model) enterRepositories() tea.Cmd {
	if m.list == nil {
		ctx, folder, saved, known := m.ctx, m.repo, m.saved, m.draft.Repositories
		return m.do("Looking for repositories...", func() (func(*model) tea.Cmd, error) {
			list := slices.Clone(known)
			use := project.UseEdit
			if isRepository(folder) {
				if indexOf(list, folder) < 0 {
					list = append(list, project.Repository{Source: folder, Use: project.UseEdit})
				}
				use = project.UseNone // they lie in the repository without being part of it
			}
			if saved {
				use = project.UseNone // until the person accepts it
			}
			for _, source := range detect(folder) {
				if indexOf(list, source) < 0 {
					list = append(list, proposed(ctx, source, use))
				}
			}
			return func(m *model) tea.Cmd { m.list = list; return m.enterRepositories() }, nil
		})
	}
	// The other sections can have changed the answers of a single repository.
	if s := m.draft; len(s.Repositories) == 0 {
		if at := indexOf(m.list, m.repo); at >= 0 {
			r := &m.list[at]
			r.Branch, r.Install, r.Checks, r.CIRepository, r.ChecksOnly = s.Branch, s.Install, s.Checks, s.CIRepository, s.ChecksOnly
		}
	}
	m.screen, m.at, m.form, m.reached = screenRepositories, 0, form{}, max(m.reached, screenRepositories)
	m.offerContinue()
	if at := slices.IndexFunc(m.list, func(r project.Repository) bool { return m.noCI[r.Source] }); at >= 0 {
		m.at, m.navigation = at, 0
	}
	return nil
}

// single reports whether the project is one repository and nothing else.
func (m *model) single() bool {
	return !slices.ContainsFunc(m.list, func(r project.Repository) bool {
		return (r.Source == m.repo) == (r.Use == project.UseNone)
	})
}

func (m *model) listProblem() string {
	if m.single() {
		return "" // its questions are in the next sections
	}
	return project.RepositoriesProblem(m.list)
}

// offerContinue selects the button when nothing is left to answer.
func (m *model) offerContinue() {
	if m.navigation = 0; m.listProblem() == "" {
		m.navigation = 1
	}
}

// answerRepositories puts the list in the draft. A project that is one
// repository keeps its answers where it always had them.
func (m *model) answerRepositories() {
	s := &m.draft
	if !m.single() {
		s.Repositories = slices.Clone(m.list)
		s.Branch, s.Install, s.Checks, s.CIRepository, s.ChecksOnly = "", "", "", "", false
		return
	}
	if at := indexOf(m.list, m.repo); at >= 0 {
		r := m.list[at]
		s.Repositories, s.Branch, s.Install, s.Checks, s.CIRepository, s.ChecksOnly = nil, r.Branch, r.Install, r.Checks, r.CIRepository, r.ChecksOnly
	}
}

// checkRepositories leaves the section once every repository in use can be
// worked on, and published when the project is at work.
func (m *model) checkRepositories() tea.Cmd {
	if m.problem = m.listProblem(); m.problem != "" {
		return nil
	}
	ctx, folder, draft, saved, on, checkCI := m.ctx, m.repo, m.draft, m.saved, m.current().status.On, m.opts.CheckCI
	return m.do("Checking...", func() (func(*model) tea.Cmd, error) {
		for _, place := range draft.Places(folder) {
			if err := checkBranch(ctx, place.Source, place.Branch); err != nil {
				return nil, fmt.Errorf("%s: %w", place.Name(), err)
			}
		}
		if saved && draft.Publish == project.PublishAutomatic {
			if err := checkCIs(ctx, checkCI, folder, draft); err != nil && (on || !errors.Is(err, ErrNoCI)) {
				return noCIScreen(err)
			}
		}
		return (*model).leave, nil
	})
}

// noCIError lists the published repositories that wait for a CI and have none.
type noCIError struct {
	places []project.Place
	single bool // the project is one repository, and has the question in Publish
}

func (e *noCIError) Error() string {
	const why = " Without one, a publish that waits for it never ends. Choose " + confirmChecks + ", or add a CI."
	if e.single {
		return "Confirm with: " + ErrNoCI.Error() + "." + why
	}
	names := make([]string, len(e.places))
	for i, place := range e.places {
		names[i] = place.Name()
	}
	return ErrNoCI.Error() + " of " + strings.Join(names, ", ") + "." + why
}

func (e *noCIError) Unwrap() error { return ErrNoCI }

// noCIScreen takes the person to where each repository without a CI can be
// answered. Any other error stays as it is.
func noCIScreen(err error) (func(*model) tea.Cmd, error) {
	missing, ok := errors.AsType[*noCIError](err)
	if !ok {
		return nil, err
	}
	return func(m *model) tea.Cmd {
		m.noCI = map[string]bool{}
		for _, place := range missing.places {
			m.noCI[place.Source] = true
		}
		section := screenRepositories
		if missing.single {
			section = screenPublish
		}
		cmd := m.enter(section)
		m.problem = missing.Error()
		m.pointOut()
		return cmd
	}, nil
}

// checkCIs reads the CI of every repository whose publish waits for it. It
// returns a [*noCIError] only when nothing else is wrong.
func checkCIs(ctx context.Context, check func(context.Context, project.Settings) error, folder string, s project.Settings) error {
	missing := &noCIError{single: len(s.Repositories) == 0}
	for _, place := range s.Published(folder) {
		if place.ChecksOnly {
			continue
		}
		one := s
		one.Repositories, one.Branch, one.CIRepository = nil, place.Branch, place.CIRepository
		err := check(ctx, one)
		switch {
		case errors.Is(err, ErrNoCI):
			missing.places = append(missing.places, place)
		case err != nil && !missing.single:
			return fmt.Errorf("%s: %w", place.Name(), err)
		case err != nil:
			return err
		}
	}
	if len(missing.places) == 0 {
		return nil
	}
	return missing
}

func (m *model) repositoriesKey(key string) tea.Cmd {
	if m.selected(key, len(m.list)+1) {
		return nil
	}
	if m.at == len(m.list) {
		if key == "enter" {
			m.screen = screenRelated
			m.form = form{fields: m.fields(screenRelated)}
		}
		return nil
	}
	switch key {
	case "enter":
		m.which, m.screen = m.at, screenRepository
		m.form = form{fields: m.fields(screenRepository)}
	case "u", "d":
		to := m.at + map[string]int{"u": -1, "d": 1}[key]
		if to >= 0 && to < len(m.list) {
			m.list[m.at], m.list[to] = m.list[to], m.list[m.at]
			m.at = to
		}
	case "x":
		source := m.list[m.at].Source
		if source == m.repo || slices.Contains(detect(m.repo), source) {
			m.problem = "It is in the folder of the project. To leave it out, open it and choose " + project.UseNone + "."
			return nil
		}
		m.list = slices.Delete(m.list, m.at, m.at+1)
	}
	return nil
}

// acceptRepository puts the answers about one repository in the list.
func (m *model) acceptRepository() tea.Cmd {
	r, f := m.list[m.which], m.form
	r.Use, r.Branch, r.Install, r.Checks, r.CIRepository = f.value(keyUse), f.value(keyBranch), f.value(keyInstall), f.value(keyChecks), f.value(keyRepository)
	r.ChecksOnly = f.value(keyConfirm) == confirmChecks
	if m.problem = r.Problem(); m.problem != "" {
		return nil
	}
	m.list[m.which] = r
	delete(m.noCI, r.Source) // it is looked at again
	m.screen, m.at = screenRepositories, m.which
	m.offerContinue()
	return nil
}

// addRelated adds a repository that is not in the folder of the project, or
// all of those in another folder.
func (m *model) addRelated() tea.Cmd {
	if m.problem = m.form.problem(); m.problem != "" {
		return nil
	}
	folder, err := config.ExpandPath(m.form.value(keyFolder), false)
	if err != nil {
		m.problem = err.Error()
		return nil
	}
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(m.repo, folder)
	}
	ctx, list := m.ctx, m.list
	return m.do("Reading the repository...", func() (func(*model) tea.Cmd, error) {
		top, err := Folder(ctx, folder)
		if err != nil {
			return nil, err
		}
		sources := []string{top}
		if !isRepository(top) {
			sources = detect(top)
		}
		var added []project.Repository
		for _, source := range sources {
			if indexOf(list, source) < 0 {
				added = append(added, proposed(ctx, source, project.UseEdit))
			}
		}
		if len(added) == 0 {
			return nil, fmt.Errorf("%s is already on the list", top)
		}
		return func(m *model) tea.Cmd {
			m.screen, m.at, m.navigation = screenRepositories, len(m.list), 0
			m.list = append(m.list, added...)
			m.notice = "Added. Open it to say how it is used."
			return nil
		}, nil
	})
}

func (m model) sectionTitle() string {
	switch m.screen {
	case screenRepository:
		return "Repository " + m.list[m.which].Source
	case screenRelated:
		return "Add another folder"
	}
	return sectionNames[m.screen]
}

// summary names the repositories in use, in order.
func summary(list []project.Repository) string {
	var names []string
	for _, r := range list {
		switch r.Use {
		case project.UseEdit:
			names = append(names, r.Name()+" to "+r.Branch)
		case project.UseRead:
			names = append(names, r.Name()+" ("+r.Use+")")
		}
	}
	return strings.Join(names, ", ")
}
