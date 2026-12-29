package publish

import (
	"errors"
	"io"
	"io/fs"
	"strings"
	"unicode"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/redact"
	"github.com/sortie-ai/sortie/internal/workspacekit"
)

const (
	noteFile  = "delivery-note.md"
	notedFile = "delivery-noted" // the merges whose note is on the issue

	// maxNoteBytes keeps a note below the comment limit of every tracker.
	maxNoteBytes = 12 << 10
	noteCut      = "\n[...]"
)

// NotePath returns the file, relative to a workspace, in which the agent
// describes its work for the people who continue from it.
func NotePath() string { return workspacekit.SortieDir + "/" + noteFile }

// note returns the text the agent left for the issue, masked and bounded, or
// "" when the standard comment is to be used.
func (j *job) note() string {
	if !j.Config.DeliveryNote {
		return ""
	}
	text, err := readNote(j.root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		j.say("delivery note not used: %s", err)
	}
	return text
}

func readNote(root string) (string, error) {
	f, err := workspacekit.OpenSortieFile(root, noteFile)
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // only read
	data, err := io.ReadAll(io.LimitReader(f, maxNoteBytes+1))
	if err != nil {
		return "", err
	}
	cut := len(data) > maxNoteBytes
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(data[:min(len(data), maxNoteBytes)]), ""))
	if !cut {
		return strings.TrimSpace(redact.Mask(text)), nil
	}
	return strings.TrimSpace(redact.MaskTruncated(text)) + noteCut, nil
}

// noted reports whether the note of these merges is already on the issue. A
// note need not name a commit, so the workspace remembers it. The text finds
// the one posted right before an interruption; trackers change its spaces.
func (j *job) noted(note string, comments []domain.Comment) bool {
	data, err := workspacekit.ReadSortieFile(j.root, notedFile, 1<<16)
	if err == nil && string(data) == j.merges().text() {
		return true
	}
	words := strings.Join(strings.Fields(note), " ")
	for _, comment := range comments {
		if words != "" && strings.Join(strings.Fields(comment.Body), " ") == words {
			return true
		}
	}
	return false
}

// keepNoted remembers that the note is on the issue, and removes it so that a
// later publish of the same workspace does not repeat it.
func (j *job) keepNoted() error {
	dir, err := workspacekit.OpenSortieDir(j.root, false)
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // nothing is buffered in a directory handle
	if err := workspacekit.ReplaceFile(dir, notedFile, []byte(j.merges().text())); err != nil {
		return err
	}
	return workspacekit.RemoveFile(dir, noteFile)
}
