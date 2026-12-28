package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sortie-ai/sortie/internal/config"
	"github.com/sortie-ai/sortie/internal/workspacekit"
)

// What the issues of a project may do with one of its repositories.
const (
	UseEdit = "editable"
	UseRead = "read-only"
	UseNone = "not used"
)

// Repository is one of several repositories an issue can span. Published
// repositories are pushed in the order of the list.
type Repository struct {
	Source       string `json:"source"` // absolute path of its folder on this computer
	Use          string `json:"use"`
	Branch       string `json:"branch,omitempty"` // shared branch on origin
	Install      string `json:"install,omitempty"`
	Checks       string `json:"checks,omitempty"`
	CIRepository string `json:"ci_repository,omitempty"` // owner/name
	ChecksOnly   bool   `json:"checks_only,omitempty"`   // a publish does not wait for CI
}

// Name returns the name of the repository's folder.
func (r Repository) Name() string { return filepath.Base(r.Source) }

// Problem says what the repository still needs, or returns an empty text.
func (r Repository) Problem() string {
	switch {
	case r.Use == UseNone:
	case r.Branch == "":
		return "fill in Shared branch"
	case r.Use == UseEdit && r.Checks == "":
		return "fill in Checks"
	}
	return ""
}

// Place is a repository and its folder in the workspace of an issue.
type Place struct {
	Repository
	Path string // slash-separated
}

// ReadOnly reports whether the agent may only read the repository.
func (p Place) ReadOnly() bool { return p.Use == UseRead }

// Places returns the repositories the issues use. They lie to each other in a
// workspace as they do on this computer, so that a path from one to another
// is the same in both. folder is the one the project is configured in.
func (s Settings) Places(folder string) []Place {
	var used []Repository
	base := folder
	for _, r := range s.Repositories {
		if r.Use == UseNone {
			continue
		}
		used = append(used, r)
		if r.Source == base {
			base = filepath.Dir(base) // a repository needs a folder of its own
		}
	}
	for _, r := range used {
		for !inside(base, r.Source) && base != filepath.Dir(base) {
			base = filepath.Dir(base)
		}
	}
	places := make([]Place, len(used))
	for i, r := range used {
		path, err := filepath.Rel(base, r.Source)
		if err != nil {
			path = r.Name() // both are absolute, so there is always a way
		}
		places[i] = Place{r, filepath.ToSlash(path)}
	}
	return places
}

// Published returns the repositories the project publishes to, in order. A
// project of one repository has that one.
func (s Settings) Published(folder string) []Place {
	if len(s.Repositories) == 0 {
		return []Place{{Repository: Repository{Source: folder, Use: UseEdit, Branch: s.Branch, Install: s.Install, Checks: s.Checks, CIRepository: s.CIRepository, ChecksOnly: s.ChecksOnly}}}
	}
	var published []Place
	for _, place := range s.Places(folder) {
		if place.Use == UseEdit {
			published = append(published, place)
		}
	}
	return published
}

// inside reports whether path is below folder.
func inside(folder, path string) bool {
	rel, err := filepath.Rel(folder, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// RepositoriesProblem says what keeps the repositories from making a
// workflow, or returns an empty text.
func RepositoriesProblem(repositories []Repository) string {
	editable := false
	for i, r := range repositories {
		if r.Use == UseNone {
			continue
		}
		if problem := r.Problem(); problem != "" {
			return r.Name() + ": " + problem + ", or choose another use"
		}
		editable = editable || r.Use == UseEdit
		for _, other := range repositories[:i] {
			if other.Use != UseNone && (other.Source == r.Source || inside(other.Source, r.Source) || inside(r.Source, other.Source)) {
				return fmt.Sprintf("%s and %s: one cannot contain the other; choose %s for one of them", other.Source, r.Source, UseNone)
			}
		}
	}
	if !editable {
		return "at least one repository must be " + UseEdit
	}
	return ""
}

// WorkspaceRoot returns where the workspaces of the project in folder are.
func WorkspaceRoot(folder string) (string, error) {
	return config.ExpandPath("~/"+workspacekit.SortieDir+"/workspaces/"+ID(folder), false)
}

// OpenWork returns the names of the workspaces that would no longer fit the
// project if its settings changed from old to s: they hold other repositories,
// or the same ones in other places.
func (s Settings) OpenWork(folder string, old Settings) ([]string, error) {
	if s.shape(folder) == old.shape(folder) {
		return nil, nil
	}
	root, err := WorkspaceRoot(folder)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			names = append(names, entry.Name())
		}
	}
	return names, err
}

func (s Settings) shape(folder string) string {
	lines := map[string]bool{}
	for _, place := range s.Places(folder) {
		lines[fmt.Sprintf("%q %q %v", place.Path, place.Source, place.ReadOnly())] = true
	}
	return fmt.Sprint(lines) // maps print in the order of their keys
}
