package kb

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/useopendesk/opendesk/internal/audit"
	"github.com/useopendesk/opendesk/internal/auth"
	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/deps"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/events"
	"github.com/useopendesk/opendesk/internal/helpdesk/hd"
	"github.com/useopendesk/opendesk/internal/httpx"
)

// ArticleService is the request type a public article offers: its slug and name, nothing else.
type ArticleService struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// ArticleRevision is one saved state of an article. History starts when revisions were introduced;
// earlier edits were never recorded and none are reconstructed. The note is for employees only.
type ArticleRevision struct {
	ID           uuid.UUID       `json:"id"`
	Number       int             `json:"number"`
	Title        string          `json:"title"`
	Excerpt      string          `json:"excerpt"`
	BodyHTML     *string         `json:"body_html,omitempty"`
	Status       string          `json:"status" enum:"draft,published"`
	Author       *domain.UserRef `json:"author"`
	Summary      string          `json:"summary"`
	Note         string          `json:"note"`
	RestoredFrom *int            `json:"restored_from"`
	CreatedAt    time.Time       `json:"created_at"`
}

// recordArticleRevision appends a revision in the editing transaction. Revisions are never changed.
func recordArticleRevision(ctx context.Context, tx pgx.Tx, p *auth.Principal, id uuid.UUID, a KbArticle, summary, note string, restoredFrom *int) error {
	_, err := tx.Exec(ctx, `INSERT INTO kb_article_revisions (workspace_id, article_id, number, title, excerpt, body_html, status, author_id, summary, note, restored_from)
		SELECT $1::uuid, $2::uuid, COALESCE(max(number), 0) + 1, $3::text, $4::text, $5::text, $6::text, $7::uuid, $8::text, $9::text, $10::int FROM kb_article_revisions WHERE article_id = $2`,
		p.WorkspaceID, id, a.Title, a.Excerpt, a.BodyHTML, a.Status, p.ActorUserID(), summary, note, restoredFrom)
	return err
}

// setArticleService links an article to an active request type of its workspace, by id.
func setArticleService(ctx context.Context, tx pgx.Tx, wid, id uuid.UUID, v hd.Nullable[string]) error {
	var def *uuid.UUID
	if !v.Null {
		sid, err := hd.ParseID(v.Value, "Request type")
		if err != nil {
			return err
		}
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service_definitions WHERE workspace_id = $1 AND id = $2 AND active)`, wid, sid).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return httpx.NotFound("Request type")
		}
		def = &sid
	}
	_, err := tx.Exec(ctx, `UPDATE kb_articles SET service_definition_id = $3 WHERE workspace_id = $1 AND id = $2`, wid, id, def)
	return err
}

const revSelect = `SELECT r.id, r.number, r.title, r.excerpt, r.status, r.summary, r.note, r.restored_from, r.created_at, u.id, u.name, u.email, u.avatar_url`

func scanRevision(row pgx.Row, body *string) (ArticleRevision, error) {
	var r ArticleRevision
	var uID *uuid.UUID
	var uName, uEmail, uAvatar *string
	dest := []any{&r.ID, &r.Number, &r.Title, &r.Excerpt, &r.Status, &r.Summary, &r.Note, &r.RestoredFrom, &r.CreatedAt, &uID, &uName, &uEmail, &uAvatar}
	if body != nil {
		dest = append(dest, body)
	}
	if err := row.Scan(dest...); err != nil {
		return r, err
	}
	if uID != nil {
		r.Author = &domain.UserRef{ID: *uID, Name: deref(uName), Email: deref(uEmail), AvatarURL: domain.Avatar(deref(uAvatar))}
	}
	return r, nil
}

// PublicRevision is a published revision as a reader sees it: when, a public summary and an approved name.
type PublicRevision struct {
	Number      int       `json:"number"`
	PublishedAt time.Time `json:"published_at"`
	Summary     string    `json:"summary"`
	AuthorName  string    `json:"author_name,omitempty"`
}

// PublicHistory is what the help center shows under "Revision history".
type PublicHistory struct {
	CurrentRevision int              `json:"current_revision" doc:"0 when the article was published before revisions were recorded"`
	PublishedAt     *time.Time       `json:"published_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
	OriginalAuthor  string           `json:"original_author,omitempty"`
	Revisions       []PublicRevision `json:"revisions"`
}

func registerRevisions(d *deps.Deps, api huma.API) {
	tags := []string{"Knowledge base"}
	type revPath struct {
		ID     string `path:"id"`
		Number int    `path:"number" minimum:"1"`
	}
	huma.Register(api, huma.Operation{OperationID: "list-kb-article-revisions", Method: http.MethodGet, Path: "/v1/kb/articles/{id}/revisions",
		Summary: "List an article's revisions", Description: "Newest first, without bodies. History starts with the first edit after revisions were introduced.", Tags: tags},
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
		}) (*struct{ Body httpx.Page[ArticleRevision] }, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleAgent, auth.ScopeKBRead)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			id, err := hd.ParseID(in.ID, "Article")
			if err != nil {
				return nil, err
			}
			rows, err := d.DB.Pool.Query(ctx, revSelect+` FROM kb_article_revisions r LEFT JOIN users u ON u.id = r.author_id
				WHERE r.workspace_id = $1 AND r.article_id = $2 ORDER BY r.number DESC LIMIT 200`, p.WorkspaceID, id)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ArticleRevision, error) { return scanRevision(r, nil) })
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			if out == nil {
				out = []ArticleRevision{}
			}
			return &struct{ Body httpx.Page[ArticleRevision] }{httpx.Page[ArticleRevision]{Data: out}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "get-kb-article-revision", Method: http.MethodGet, Path: "/v1/kb/articles/{id}/revisions/{number}",
		Summary: "Get one revision with its content", Tags: tags},
		func(ctx context.Context, in *revPath) (*struct{ Body ArticleRevision }, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleAgent, auth.ScopeKBRead)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			id, err := hd.ParseID(in.ID, "Article")
			if err != nil {
				return nil, err
			}
			var body string
			r, err := scanRevision(d.DB.Pool.QueryRow(ctx, revSelect+`, r.body_html FROM kb_article_revisions r LEFT JOIN users u ON u.id = r.author_id
				WHERE r.workspace_id = $1 AND r.article_id = $2 AND r.number = $3`, p.WorkspaceID, id, in.Number), &body)
			if db.IsNotFound(err) {
				return nil, httpx.NotFound("Revision")
			}
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			r.BodyHTML = &body
			return &struct{ Body ArticleRevision }{r}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "restore-kb-article-revision", Method: http.MethodPost, Path: "/v1/kb/articles/{id}/revisions/{number}/restore",
		Summary: "Restore a revision", Description: "Puts the revision's title, summary text and body back as a new draft revision and takes the article off the help center until someone publishes it again. Nothing in the history is changed.", Tags: tags},
		func(ctx context.Context, in *struct {
			ID     string `path:"id"`
			Number int    `path:"number" minimum:"1"`
			Body   struct {
				Version *int `json:"version,omitempty" minimum:"1"`
			}
		}) (*articleOut, error) {
			p, err := auth.RequireWorkspace(ctx, auth.RoleAgent, auth.ScopeKBWrite)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			id, err := hd.ParseID(in.ID, "Article")
			if err != nil {
				return nil, err
			}
			var a KbArticle
			err = d.DB.Tx(ctx, func(tx pgx.Tx) error {
				cur, err := scanArticle(tx.QueryRow(ctx, articleSelect+` WHERE a.workspace_id = $1 AND a.id = $2 FOR UPDATE OF a`, p.WorkspaceID, id))
				if db.IsNotFound(err) {
					return httpx.NotFound("Article")
				}
				if err != nil {
					return err
				}
				if in.Body.Version != nil && *in.Body.Version != cur.Version {
					return httpx.Conflict("This article was changed by someone else. Reload it before restoring.")
				}
				var title, excerpt, body string
				err = tx.QueryRow(ctx, `SELECT title, excerpt, body_html FROM kb_article_revisions WHERE workspace_id = $1 AND article_id = $2 AND number = $3`,
					p.WorkspaceID, id, in.Number).Scan(&title, &excerpt, &body)
				if db.IsNotFound(err) {
					return httpx.NotFound("Revision")
				}
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE kb_articles SET title = $3, excerpt = $4, body_html = $5, status = 'draft', version = version + 1, updated_at = now()
					WHERE workspace_id = $1 AND id = $2`, p.WorkspaceID, id, title, excerpt, body); err != nil {
					return err
				}
				cur.Title, cur.Excerpt, cur.BodyHTML, cur.Status = title, excerpt, body, "draft"
				n := in.Number
				if err := recordArticleRevision(ctx, tx, p, id, cur, "", "", &n); err != nil {
					return err
				}
				if err := holdFiles(ctx, tx, p, hd.ArticleFiles, id, body); err != nil {
					return err
				}
				if err := hd.EnqueueAIEmbed(ctx, tx, d.Jobs, d.Cfg, p.WorkspaceID, "article", id); err != nil {
					return err
				}
				if a, err = loadArticle(ctx, tx, p.WorkspaceID, id); err != nil {
					return err
				}
				if err := audit.Log(ctx, tx, p, p.WorkspaceID, "kb_article.revision_restored", "kb_article", &id, map[string]any{"revision": in.Number}); err != nil {
					return err
				}
				_, err = events.Publish(ctx, tx, events.Event{WorkspaceID: p.WorkspaceID, Type: "kb_article.updated", Data: map[string]any{"kb_article": a}})
				return err
			})
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &articleOut{a}, nil
		})

	limited := huma.Middlewares{rateLimit(d, "kb-public", publicPerMinute)}
	huma.Register(api, huma.Operation{OperationID: "public-help-article-history", Method: http.MethodGet,
		Path: "/v1/public/help/{workspace_slug}/articles/{slug}/revisions", Summary: "Public revision history of a help center article",
		Description: "Published revisions only: number, date, public summary and an approved name. No content, drafts, notes, ids or emails.",
		Tags:        []string{"Help center"}, Security: []map[string][]string{}, Middlewares: limited},
		func(ctx context.Context, in *struct {
			WSSlug     string `path:"workspace_slug"`
			Slug       string `path:"slug"`
			Collection string `query:"collection" maxLength:"200"`
		}) (*struct{ Body PublicHistory }, error) {
			hc, err := helpCenter(ctx, d, in.WSSlug)
			if err != nil {
				return nil, err
			}
			var a KbArticle
			if in.Collection != "" {
				a, err = ArticleIn(ctx, d.DB.Pool, hc, in.Collection, in.Slug)
			} else {
				a, err = ArticleBySlug(ctx, d.DB.Pool, hc, in.Slug)
			}
			if db.IsNotFound(err) {
				return nil, httpx.NotFound("Article")
			}
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			h, err := ArticleHistory(ctx, d.DB.Pool, hc, a)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body PublicHistory }{h}, nil
		})
}

// ArticleHistory is the public revision history of a published article of the help center: published
// revisions only, with an approved name unless the help center hides authors.
func ArticleHistory(ctx context.Context, q db.Querier, hc HelpCenter, a KbArticle) (PublicHistory, error) {
	h := PublicHistory{PublishedAt: a.PublishedAt, UpdatedAt: a.UpdatedAt, Revisions: []PublicRevision{}}
	if a.Author != nil {
		h.OriginalAuthor = a.Author.Name
	}
	rows, err := q.Query(ctx, `SELECT r.number, r.created_at, r.summary, CASE WHEN $3 THEN '' ELSE COALESCE(u.name, '') END
		FROM kb_article_revisions r LEFT JOIN users u ON u.id = r.author_id
		WHERE r.workspace_id = $1 AND r.article_id = $2 AND r.status = 'published' ORDER BY r.number DESC LIMIT 50`, hc.WorkspaceID, a.ID, hc.AuthorHidden)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var r PublicRevision
		if err := rows.Scan(&r.Number, &r.PublishedAt, &r.Summary, &r.AuthorName); err != nil {
			return h, err
		}
		h.Revisions = append(h.Revisions, r)
	}
	if len(h.Revisions) > 0 {
		h.CurrentRevision = h.Revisions[0].Number
	}
	return h, rows.Err()
}

// ArticleOffer is the active request type an article offers, or nil (see articleService).
func ArticleOffer(ctx context.Context, q db.Querier, hc HelpCenter, article uuid.UUID) (*ArticleService, error) {
	var s ArticleService
	err := q.QueryRow(ctx, `SELECT s.slug, s.name FROM kb_articles a JOIN service_definitions s ON s.workspace_id = a.workspace_id AND s.id = a.service_definition_id
		WHERE a.workspace_id = $1 AND a.id = $2 AND s.active AND s.customer_visible AND s.current_version > 0`, hc.WorkspaceID, article).Scan(&s.Slug, &s.Name)
	if db.IsNotFound(err) {
		return nil, nil
	}
	return &s, err
}
