package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/sortie-ai/sortie/internal/commentfeed"
	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/workspacekit"
)

const (
	attachmentsDir = "attachments"

	// maxAttachmentBytes is the largest attached file that is saved.
	maxAttachmentBytes = 20 << 20

	// maxAttachments is how many files of one issue are saved, newest first.
	maxAttachments = 50

	// attachmentsTimeout bounds what the files of one turn can delay it.
	attachmentsTimeout = 2 * time.Minute

	// maxAttachmentNameRunes keeps a saved name under the limit of file systems.
	maxAttachmentNameRunes = 50
)

var errAttachmentSize = errors.New("the content does not have the size the tracker reported")

// attachedFiles saves the files attached to an issue inside the workspace of
// one run and tells the agent about each of them once. A nil value has none.
type attachedFiles struct {
	reader    domain.AttachmentReader
	feed      *commentfeed.Run
	issueID   string
	workspace string
	logger    *slog.Logger
	told      map[string]struct{}
}

// newAttachedFiles returns nil when the tracker reads no files, when the
// comment feed, whose author rules the files follow, is off, or when the
// workspace is on another host.
func newAttachedFiles(issueID, workspacePath string, feed *commentfeed.Run, deps WorkerDeps, logger *slog.Logger) *attachedFiles {
	reader, ok := deps.TrackerAdapter.(domain.AttachmentReader)
	if !ok || feed == nil || deps.SSHHost != "" {
		return nil
	}
	return &attachedFiles{reader: reader, feed: feed, issueID: issueID, workspace: workspacePath, logger: logger, told: map[string]struct{}{}}
}

// next saves the files the agent does not know yet and returns the part of
// the prompt that names them, empty when there are none. A failure is logged
// and never ends the run.
func (a *attachedFiles) next(ctx context.Context) string {
	if a == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, attachmentsTimeout)
	defer cancel()

	files, err := a.reader.ListAttachments(ctx, a.issueID)
	if err != nil {
		a.logger.Warn("failed to list the files attached to the issue", slog.Any("error", err))
		return ""
	}
	if len(files) > maxAttachments {
		files = files[len(files)-maxAttachments:]
	}

	var lines strings.Builder
	for _, file := range files {
		if _, known := a.told[file.ID]; known {
			continue
		}
		admitted, err := a.feed.Admits(ctx, domain.Comment{ID: file.ID, AuthorID: file.AuthorID, AuthorKind: file.AuthorKind})
		if err != nil {
			a.logger.Warn("failed to check the author of an attached file", slog.String("attachment_id", file.ID), slog.Any("error", err))
			continue
		}
		if !admitted {
			continue
		}
		a.told[file.ID] = struct{}{}

		name := attachmentName(file)
		about := plainText(file.MediaType, 100) + ", " + plainText(file.CreatedAt, 40)
		if file.Size > maxAttachmentBytes {
			fmt.Fprintf(&lines, "- %s: not saved, it is too large (%s)\n", name, about)
			continue
		}
		if err := a.save(ctx, file, name); err != nil {
			a.logger.Warn("failed to save an attached file", slog.String("attachment_id", file.ID), slog.Any("error", err))
			fmt.Fprintf(&lines, "- %s: not saved, it could not be downloaded (%s)\n", name, about)
			continue
		}
		fmt.Fprintf(&lines, "- %s (%s)\n", path.Join(workspacekit.SortieDir, attachmentsDir, name), about)
	}
	if lines.Len() == 0 {
		return ""
	}
	return "\n\n## Files attached to the issue\n\n" +
		"People attached these files to the issue or to its comments. Open the ones that matter for the work: an image can hold a whole answer. " +
		"Paths start at the directory you started in. If one that you need could not be saved, or you cannot read it, say so instead of guessing what it holds.\n\n" +
		strings.TrimSuffix(lines.String(), "\n")
}

// save writes file under name unless an earlier run already did.
func (a *attachedFiles) save(ctx context.Context, file domain.Attachment, name string) error {
	sortieDir, err := workspacekit.OpenSortieDir(a.workspace, true)
	if err != nil {
		return err
	}
	defer sortieDir.Close() //nolint:errcheck // the handle is not needed once the file is written
	if err := workspacekit.ReplaceFile(sortieDir, ".gitignore", []byte("*\n")); err != nil {
		return err
	}
	dir, err := workspacekit.OpenSubdir(sortieDir, attachmentsDir, true)
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // the handle is not needed once the file is written

	if info, err := dir.Lstat(name); err == nil && info.Mode().IsRegular() && info.Size() == file.Size {
		return nil
	}
	return a.reader.ReadAttachment(ctx, file, func(body io.Reader) error {
		data, err := io.ReadAll(io.LimitReader(body, maxAttachmentBytes+1))
		if err != nil {
			return err
		}
		if int64(len(data)) != file.Size {
			return errAttachmentSize
		}
		return workspacekit.ReplaceFile(dir, name, data)
	})
}

// attachmentName returns the name file is saved under: its identity, so two
// files with one name stay apart, and the end of its own name, which holds
// the extension.
func attachmentName(file domain.Attachment) string {
	name := []rune(file.Name)
	if len(name) > maxAttachmentNameRunes {
		name = name[len(name)-maxAttachmentNameRunes:]
	}
	return strings.NewReplacer("/", "_", ":", "_", "+", "_").Replace(plainText(file.ID, 40) + "-" + plainText(string(name), maxAttachmentNameRunes))
}

// plainText keeps the first limit runes of a tracker's text and replaces what
// could end a line, leave a directory, or read as markup in a prompt.
func plainText(s string, limit int) string {
	runes := []rune(s)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-/:+", r) {
			runes[i] = '_'
		}
	}
	return string(runes)
}
