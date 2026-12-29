package publish

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/redact"
)

const testNote = "Qué cambió: el resumen usa datos reales.\n\nNo se requieren cambios en frontend."

// newNoted is a scene whose agent left a delivery note and whose work is
// pushed.
func newNoted(t *testing.T, note string) (*scene, AutomaticPublisher, string) {
	t.Helper()
	s, p := newAutomatic(t, "true")
	p.Config.DeliveryNote = true
	if note != "" {
		s.write(s.worktree, NotePath(), note)
	}
	merge, err := p.Push(t.Context(), s.tracker.issue, "")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if len(s.tracker.comments) != 0 {
		t.Fatalf("comments before the publish is confirmed = %+v", s.tracker.comments)
	}
	return s, p, merge
}

// wantComment finishes the publish and checks that it left one comment.
func (s *scene) wantComment(p AutomaticPublisher, merge, want string) {
	s.t.Helper()
	if err := p.Finish(s.t.Context(), s.tracker.issue, merge); err != nil {
		s.t.Fatalf("Finish: %v", err)
	}
	if len(s.tracker.comments) != 1 || s.tracker.comments[0].Body != want || s.tracker.issue.State != "Review" {
		s.t.Errorf("comments = %+v, state = %q, want one comment %q", s.tracker.comments, s.tracker.issue.State, want)
	}
}

func TestDeliveryNote_IsTheComment(t *testing.T) {
	s, p, merge := newNoted(t, "\r\n"+strings.ReplaceAll(testNote, "\n", "\r\n")+"\x1b\n\n")
	s.wantComment(p, merge, testNote)
	if files := s.files(); files != "app.txt new.txt" {
		t.Errorf("published files = %q", files)
	}
}

func TestDeliveryNote_IsTheLastOneAfterACorrection(t *testing.T) {
	s, p, first := newNoted(t, "before the correction")
	s.write(s.worktree, "new.txt", "fixed\n")
	s.write(s.worktree, NotePath(), testNote)
	merge, err := p.Push(t.Context(), s.tracker.issue, first)
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	s.wantComment(p, merge, testNote)
}

func TestDeliveryNote_StandardCommentWithoutOne(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, prepare := range map[string]func(s *scene, p *AutomaticPublisher){
		"no note":    func(*scene, *AutomaticPublisher) {},
		"empty note": func(s *scene, _ *AutomaticPublisher) { s.write(s.worktree, NotePath(), " \n") },
		"switched off": func(s *scene, p *AutomaticPublisher) {
			s.write(s.worktree, NotePath(), testNote)
			p.Config.DeliveryNote = false
		},
		"a link": func(s *scene, _ *AutomaticPublisher) {
			if err := os.Symlink(outside, filepath.Join(s.worktree, NotePath())); err != nil {
				s.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, p, merge := newNoted(t, "")
			prepare(s, &p)
			s.wantComment(p, merge, "Published to staging in commit "+short(merge)+".")
		})
	}
}

// The move fails after the comment, and Sortie starts again. The tracker may
// return the comment with other spaces, or with its markup changed.
func TestDeliveryNote_IsNotPostedTwice(t *testing.T) {
	for name, stored := range map[string]string{
		"as it was":    testNote,
		"other spaces": strings.ReplaceAll(testNote, "\n\n", "\n") + "\n",
		"other markup": "<p>Qué cambió</p>",
		"interrupted":  strings.ReplaceAll(testNote, "\n\n", "\n"),
		"not listed":   "",
	} {
		t.Run(name, func(t *testing.T) {
			s, p, merge := newNoted(t, testNote)
			s.tracker.transitionErr = errors.New("tracker down")
			if err := p.Finish(t.Context(), s.tracker.issue, merge); err == nil {
				t.Fatal("Finish = nil, want the tracker's error")
			}
			if len(s.tracker.comments) != 1 {
				t.Fatalf("comments = %+v", s.tracker.comments)
			}
			s.tracker.comments = []domain.Comment{{ID: "c", Body: stored}}
			if name == "interrupted" { // before the comment was recorded
				if err := os.Remove(filepath.Join(s.worktree, ".sortie", notedFile)); err != nil {
					t.Fatal(err)
				}
				s.write(s.worktree, NotePath(), testNote)
			}
			s.tracker.transitionErr = nil
			s.wantComment(p, merge, stored)
		})
	}
}

// A worktree that is kept must not give its note to the next publish.
func TestDeliveryNote_IsUsedOnce(t *testing.T) {
	s, p, merge := newNoted(t, testNote)
	s.publisher.Config = p.Config
	j := p.newJob(s.tracker.issue, s.tracker.issue.State)
	if err := j.locate(t.Context()); err != nil {
		t.Fatal(err)
	}
	j.trees[0].merge, j.trees[0].head = merge, s.git(s.worktree, "rev-parse", "HEAD")
	if err := j.tell(t.Context()); err != nil {
		t.Fatalf("tell: %v", err)
	}
	if note := j.note(); note != "" {
		t.Errorf("note after the publish = %q", note)
	}
}

func TestDeliveryNote_MaskedAndBounded(t *testing.T) {
	const secret = "note-secret-value-0123456789"
	redact.Add("test", secret)
	t.Cleanup(func() { redact.Remove(secret) })
	s, p, merge := newNoted(t, "token "+secret+" "+strings.Repeat("ñ", maxNoteBytes))
	if err := p.Finish(t.Context(), s.tracker.issue, merge); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	body := s.tracker.comments[0].Body
	if strings.Contains(body, secret) || !strings.HasPrefix(body, "token ") {
		t.Errorf("note = %.60q, want the secret masked", body)
	}
	if len(body) > maxNoteBytes+len(noteCut) || !strings.HasSuffix(body, "ñ"+noteCut) {
		t.Errorf("note of %d bytes ends in %q", len(body), body[len(body)-20:])
	}
}

func TestParseConfig_DeliveryNote(t *testing.T) {
	block := automaticBlock(nil)
	block["delivery_note"] = true
	if cfg, err := ParseConfig(block, automaticStates); err != nil || !cfg.DeliveryNote {
		t.Errorf("ParseConfig = %v, %v", cfg.DeliveryNote, err)
	}
	block["delivery_note"] = "yes"
	if _, err := ParseConfig(block, automaticStates); err == nil || !strings.Contains(err.Error(), "publish.delivery_note") {
		t.Errorf("error = %v", err)
	}
}

// The workspace of several repositories is not a repository itself.
func TestDeliveryNote_OfSeveralRepositories(t *testing.T) {
	m := newManyScene(t, func(block map[string]any) { block["delivery_note"] = true })
	m.write(m.tree("api"), "new.txt", "api\n")
	m.write(m.workspace, NotePath(), testNote)
	merge := m.push("")
	m.publisher.Tracker = m.tracker
	m.wantComment(m.publisher, merge, testNote)
}

func TestDeliveryNote_SecretAcrossTheCut(t *testing.T) {
	const secret = "straddling-value-0123456789"
	redact.Add("test", secret)
	t.Cleanup(func() { redact.Remove(secret) })
	s, p, merge := newNoted(t, strings.Repeat("a", maxNoteBytes-5)+secret)
	s.wantComment(p, merge, strings.Repeat("a", maxNoteBytes-5)+noteCut)
}
