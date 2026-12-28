package commentfeed

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/sortie-ai/sortie/internal/domain"
	"github.com/sortie-ai/sortie/internal/storage"
)

// ownerID is the author of the answers the project's owner gave outside the
// tracker. No account of a tracker has it.
const ownerID = "sortie:owner"

// AnswerComments returns answers as comments of the project's owner, so an
// agent is given each one as it is given what people write on the issue.
func AnswerComments(answers []storage.IssueAnswer) []domain.Comment {
	comments := make([]domain.Comment, len(answers))
	for i, answer := range answers {
		comments[i] = domain.Comment{
			ID:         ownerID + ":" + strconv.FormatInt(answer.ID, 10),
			Author:     "Project owner",
			AuthorID:   ownerID,
			AuthorKind: domain.CommentAuthorPerson,
			Body:       answer.Body,
			CreatedAt:  answer.AnsweredAt,
		}
	}
	return comments
}

// WithAnswers returns source with the answers of the issue after its comments.
func WithAnswers(source Source, store Store) Source {
	return answeredSource{Source: source, store: store}
}

type answeredSource struct {
	Source
	store Store
}

func (s answeredSource) Read(ctx context.Context, issueID string, since domain.CommentReadPoint) (SourceRead, error) {
	answers, err := s.store.ListIssueAnswers(ctx, issueID)
	if err != nil {
		return SourceRead{}, fmt.Errorf("list the answers for issue %s: %w", issueID, err)
	}
	read, err := s.Source.Read(ctx, issueID, since)
	if err != nil {
		return SourceRead{}, err
	}
	read.Comments = slices.Concat(read.Comments, AnswerComments(answers))
	return read, nil
}

func (s answeredSource) Member(ctx context.Context, c domain.Comment) (bool, error) {
	if c.AuthorID == ownerID {
		return true, nil
	}
	return s.Source.Member(ctx, c)
}
