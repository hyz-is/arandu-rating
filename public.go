package rating

import (
	"context"
	"time"

	"github.com/arandu-io/framework/data"
	"github.com/arandu-io/framework/security"

	"github.com/hyz-is/arandu-rating/internal/platform"
)

// PublicRating is a published rating as anybody reads it: the stars, the text,
// the author's name as the application's Directory gave it when they rated, and
// the dates. It carries no identifier of the author and no tenant, so a page
// drawn from it cannot show whose account it is.
type PublicRating struct {
	// ID names the rating, for a link or a notice about it.
	ID         string
	Score      int
	Body       string
	AuthorName string
	CreatedAt  time.Time
	// EditedAt is when the author last changed the rating, nil while they have
	// not.
	EditedAt *time.Time
}

// PublicRatings is one page of what is published about a subject, with what the
// published ratings add up to.
type PublicRatings struct {
	// Subject is the subject as the application answered it, without its owner.
	Subject Subject
	Summary Summary
	Rows    []PublicRating
	Total   int
	Page    int
	Pages   int
}

// PublicService is what anybody reads of a subject's ratings: what is published,
// across every account, and nothing else. It is for a public page -- a company's,
// a product's -- and for the application's own code that draws it.
//
// The caller is a guest the application declared with security.Guest, or a
// signed-in subject of any tenant; PublicPolicy opens the one action. Handing the
// service out opens nothing but that.
type PublicService struct {
	*core
	policy PublicPolicy
}

// NewPublicService wires the service over the application's database handle.
func NewPublicService(db *data.DB, cfg Config) *PublicService {
	return &PublicService{core: newCore(db, cfg.withDefaults()), policy: PublicPolicy{}}
}

// publicly asks the policy and finds the subject, which has to exist: a
// reference that names nothing is not found.
func (s *PublicService) publicly(ctx context.Context, actor security.Subject, ref Ref) (security.Grant, Subject, error) {
	g, err := security.Authorize(ctx, s.policy, actor, RatingViewPublished, Target{})
	if err != nil {
		return security.Grant{}, Subject{}, err
	}
	if !ref.Valid() {
		return security.Grant{}, Subject{}, ErrNotFound
	}
	subject, err := s.subject(ctx, ref)
	if err != nil {
		return security.Grant{}, Subject{}, err
	}
	subject.OwnerTenant = ""
	return g, subject, nil
}

// Ratings returns the published ratings of a subject, newest first unless the
// query says otherwise: searched, filtered by stars and paged by the server,
// with what they add up to. A rating that is pending, removed or deleted is not
// among them, and neither is anything that says whose account wrote one.
func (s *PublicService) Ratings(ctx context.Context, actor security.Subject, ref Ref, q SubjectQuery) (PublicRatings, error) {
	g, subject, err := s.publicly(ctx, actor, ref)
	if err != nil {
		return PublicRatings{}, err
	}
	column, ok := sortableSubjectRatings[q.Sort]
	if !ok {
		return PublicRatings{}, s.labels.invalid("sort", "sort")
	}
	scores, err := s.scores(q.Scores)
	if err != nil {
		return PublicRatings{}, err
	}
	perPage, page := s.paging(q.PerPage, q.Page)

	filtered := func() *platform.RatingQuery {
		b := platform.Ratings(s.db).Where("subject_type", "=", ref.Type).Where("subject_id", "=", ref.ID).
			Where("status", "=", string(StatusPublished))
		if len(scores) > 0 {
			b = b.WhereIn("score", scores)
		}
		matching(b.Base(), q.Search, "body", "author_name")
		return b
	}
	total, err := filtered().Count(ctx, g)
	if err != nil {
		return PublicRatings{}, err
	}
	rows := filtered()
	if q.Dir == "asc" {
		rows = rows.OrderBy(column)
	} else {
		rows = rows.OrderByDesc(column)
	}
	found, err := rows.OrderByDesc("id").Offset((page-1)*perPage).Limit(perPage).Get(ctx, g, platform.RatingColumns...)
	if err != nil {
		return PublicRatings{}, err
	}
	out := PublicRatings{Subject: subject, Rows: make([]PublicRating, 0, len(found)), Total: int(total), Page: page, Pages: pagesOf(int(total), perPage)}
	for _, r := range found {
		out.Rows = append(out.Rows, PublicRating{
			ID: r.ID, Score: r.Score, Body: r.Body, AuthorName: r.AuthorName, CreatedAt: r.CreatedAt, EditedAt: r.EditedAt,
		})
	}
	if out.Summary, err = s.summary(ctx, g, ref); err != nil {
		return PublicRatings{}, err
	}
	return out, nil
}

// Summary returns how many published ratings a subject has and their average,
// and no text and no name.
func (s *PublicService) Summary(ctx context.Context, actor security.Subject, ref Ref) (Summary, error) {
	g, _, err := s.publicly(ctx, actor, ref)
	if err != nil {
		return Summary{}, err
	}
	return s.summary(ctx, g, ref)
}
