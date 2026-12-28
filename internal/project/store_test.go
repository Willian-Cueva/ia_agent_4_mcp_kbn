package project

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestSaveAndLoad(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := t.TempDir()
	if _, err := Load(repo); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load without settings = %v", err)
	}
	if port, err := FreePort(); port < 7700 || err != nil {
		t.Errorf("FreePort = %d, %v", port, err)
	}

	want := fullSettings()
	want.Schedule = &Schedule{Days: []string{"mon"}, From: "08:00", To: "18:00"}
	for range 2 {
		if err := Save(repo, want, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Load(repo); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, %v", got, err)
	}
	if info, err := os.Stat(WorkflowPath(repo)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("workflow = %v, %v", info, err)
	}
	if list, err := List(); err != nil || !slices.Equal(list, []string{repo}) {
		t.Errorf("List = %v, %v", list, err)
	}
	if port, err := FreePort(); port <= 7700 || err != nil {
		t.Errorf("FreePort = %d, %v", port, err)
	}

	// A refused workflow changes nothing.
	changed := want
	changed.Branch = "other"
	refused := errors.New("refused")
	if err := Save(repo, changed, func(string) error { return refused }); !errors.Is(err, refused) {
		t.Errorf("Save = %v, want the refusal", err)
	}
	if got, _ := Load(repo); got.Branch != want.Branch {
		t.Error("a refused workflow changed the settings")
	}

	if err := Forget(repo); err != nil {
		t.Fatal(err)
	}
	if list, _ := List(); len(list) != 0 {
		t.Errorf("List after Forget = %v", list)
	}
	if _, err := Load(repo); err != nil {
		t.Errorf("Forget removed the settings: %v", err)
	}
}

func TestIgnore(t *testing.T) {
	t.Parallel()

	entry := "/" + Dir + "/"
	for before, want := range map[string]string{
		"":                    entry + "\n",
		"node_modules":        "node_modules\n" + entry + "\n",
		"a\r\nb\r\n":          "a\r\nb\r\n" + entry + "\r\n",
		"a\n" + Dir + "\nb\n": "a\n" + Dir + "\nb\n",
		entry + "\n":          entry + "\n",
	} {
		repo := t.TempDir()
		if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(repo, ".gitignore")
		if before != "" {
			if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := ignore(repo); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("ignore over %q = %q, want %q", before, got, want)
		}
	}

	folder := t.TempDir()
	if err := ignore(folder); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a folder outside of Git got a .gitignore: %v", err)
	}
}

func TestID(t *testing.T) {
	t.Parallel()

	a, b := ID("/srv/one/my app.v2"), ID("/srv/two/my app.v2")
	if a == b || !strings.HasPrefix(a, "my_app_v2-") {
		t.Errorf("ID = %q and %q", a, b)
	}
}
