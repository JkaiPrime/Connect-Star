package kb

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"

	"github.com/useopendesk/opendesk/internal/db"
	"github.com/useopendesk/opendesk/internal/deps"
	"github.com/useopendesk/opendesk/internal/domain"
	"github.com/useopendesk/opendesk/internal/helpdesk/brands"
	"github.com/useopendesk/opendesk/internal/httpx"
)

const (
	featuredLimit     = 6
	publicSearchLimit = 20
	publicPerMinute   = 300
	searchPerMinute   = 60
)

type helpCenterHome struct {
	Title       string         `json:"title"`
	Collections []KbCollection `json:"collections"`
	Featured    []KbArticle    `json:"featured"`
	Locale      string         `json:"locale" doc:"The brand's language, else the workspace's (BCP 47); empty when not set"`
	LogoURL     domain.Avatar  `json:"logo_url" doc:"The brand's help center logo, else its logo, else the workspace logo"`
	FaviconURL  domain.Avatar  `json:"favicon_url"`
}

type helpCenterCollection struct {
	Collection KbCollection `json:"collection"`
	Articles   []KbArticle  `json:"articles"`
}

// rateLimit throttles anonymous help center reads per client address; search has a
// tighter budget of its own.
func rateLimit(d *deps.Deps, key string, perMinute int) func(huma.Context, func(huma.Context)) {
	clientIP := httpx.ClientIP(d.Cfg.TrustProxy, d.Cfg.ProxyHops)
	return func(ctx huma.Context, next func(huma.Context)) {
		r, _ := humachi.Unwrap(ctx)
		ip := clientIP(r)
		if !d.Limiter.Allow(key+":"+ip, perMinute, time.Minute) {
			body, _ := json.Marshal(httpx.RateLimited())
			ctx.SetHeader("Content-Type", "application/problem+json")
			ctx.SetHeader("Retry-After", "60")
			ctx.SetStatus(http.StatusTooManyRequests)
			_, _ = ctx.BodyWriter().Write(body)
			return
		}
		next(ctx)
	}
}

// publicBodies points the files of the articles' bodies at the help center's own address
// (PublicBody), where a published article's images stay for good.
func publicBodies(d *deps.Deps, hc HelpCenter, arts []KbArticle) []KbArticle {
	base := brands.HelpCenterURL(d.Cfg, hc.Slug, hc.ActiveHost)
	for i := range arts {
		arts[i].BodyHTML = PublicBody(arts[i].BodyHTML, base)
	}
	return arts
}

// publicEntries is publicBodies for changelog entries.
func publicEntries(d *deps.Deps, hc HelpCenter, entries []ChangelogEntry) []ChangelogEntry {
	base := brands.HelpCenterURL(d.Cfg, hc.Slug, hc.ActiveHost)
	for i := range entries {
		entries[i].BodyHTML = PublicBody(entries[i].BodyHTML, base)
	}
	return entries
}

// helpCenter resolves a brand slug whose help center is enabled; anything else is 404. The
// default brand's slug is the workspace slug, so workspace help center links keep working.
func helpCenter(ctx context.Context, d *deps.Deps, slug string) (HelpCenter, error) {
	hc, err := HelpCenterBySlug(ctx, d.DB.Pool, slug)
	if db.IsNotFound(err) || (err == nil && !hc.Enabled) {
		return hc, httpx.NotFound("Help center")
	}
	if err != nil {
		return hc, httpx.Wrap(err)
	}
	return hc, nil
}

func registerPublic(d *deps.Deps, api huma.API) {
	limited := huma.Middlewares{rateLimit(d, "kb-public", publicPerMinute)}
	tags := []string{"Help center"}
	public1 := []map[string][]string{}

	huma.Register(api, huma.Operation{OperationID: "public-help-home", Method: http.MethodGet, Path: "/v1/public/help/{workspace_slug}",
		Summary: "Help center home", Tags: tags, Security: public1, Middlewares: limited},
		func(ctx context.Context, in *struct {
			Slug string `path:"workspace_slug"`
		}) (*struct{ Body helpCenterHome }, error) {
			hc, err := helpCenter(ctx, d, in.Slug)
			if err != nil {
				return nil, err
			}
			cols, err := Collections(ctx, d.DB.Pool, hc)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			featured, err := Featured(ctx, d.DB.Pool, hc, featuredLimit)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			home := helpCenterHome{Title: hc.Title, Collections: cols, Featured: publicBodies(d, hc, featured), Locale: hc.Locale,
				LogoURL: hc.Logo, FaviconURL: hc.Favicon}
			return &struct{ Body helpCenterHome }{home}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "public-help-collection", Method: http.MethodGet,
		Path: "/v1/public/help/{workspace_slug}/collections/{slug}", Summary: "Help center collection", Tags: tags,
		Security: public1, Middlewares: limited},
		func(ctx context.Context, in *struct {
			WSSlug string `path:"workspace_slug"`
			Slug   string `path:"slug"`
		}) (*struct{ Body helpCenterCollection }, error) {
			hc, err := helpCenter(ctx, d, in.WSSlug)
			if err != nil {
				return nil, err
			}
			c, arts, err := CollectionBySlug(ctx, d.DB.Pool, hc, in.Slug)
			if db.IsNotFound(err) {
				return nil, httpx.NotFound("Collection")
			}
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body helpCenterCollection }{helpCenterCollection{Collection: c, Articles: publicBodies(d, hc, arts)}}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "public-help-article", Method: http.MethodGet,
		Path: "/v1/public/help/{workspace_slug}/articles/{slug}", Summary: "Help center article",
		Description: "Counts a view. Slugs are unique per collection: `collection` picks the article in that collection; without it, the article in no collection, else the oldest with that slug.",
		Tags:        tags, Security: public1, Middlewares: limited},
		func(ctx context.Context, in *struct {
			WSSlug     string `path:"workspace_slug"`
			Slug       string `path:"slug"`
			Collection string `query:"collection" maxLength:"200" doc:"The slug of the article's collection"`
		}) (*articleOut, error) {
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
			if err := d.DB.Pool.QueryRow(ctx, `UPDATE kb_articles SET views = views + 1 WHERE workspace_id = $1 AND id = $2 RETURNING views`,
				hc.WorkspaceID, a.ID).Scan(&a.Views); err != nil && !db.IsNotFound(err) {
				return nil, httpx.Wrap(err)
			}
			if svc, err := articleService(ctx, d, hc, a.ID); err != nil {
				return nil, httpx.Wrap(err)
			} else {
				a.Service = svc
			}
			return &articleOut{publicBodies(d, hc, []KbArticle{a})[0]}, nil
		})

	huma.Register(api, huma.Operation{OperationID: "public-help-search", Method: http.MethodGet,
		Path: "/v1/public/help/{workspace_slug}/search", Summary: "Search the help center", Tags: tags, Security: public1,
		Middlewares: huma.Middlewares{rateLimit(d, "kb-search", searchPerMinute)}},
		func(ctx context.Context, in *struct {
			WSSlug string `path:"workspace_slug"`
			Q      string `query:"q" maxLength:"200"`
		}) (*struct{ Body []KbArticle }, error) {
			hc, err := helpCenter(ctx, d, in.WSSlug)
			if err != nil {
				return nil, err
			}
			arts, err := SearchHelpCenter(ctx, d.DB.Pool, hc, in.Q)
			if err != nil {
				return nil, httpx.Wrap(err)
			}
			return &struct{ Body []KbArticle }{publicBodies(d, hc, arts)}, nil
		})

	registerPublicChangelog(d, api, limited, public1)
}

// articleService is the active, customer-visible request type an article offers, or nil. An inactive,
// hidden or removed one reads as no offer.
func articleService(ctx context.Context, d *deps.Deps, hc HelpCenter, article uuid.UUID) (*ArticleService, error) {
	var s ArticleService
	err := d.DB.Pool.QueryRow(ctx, `SELECT s.slug, s.name FROM kb_articles a JOIN service_definitions s ON s.workspace_id = a.workspace_id AND s.id = a.service_definition_id
		WHERE a.workspace_id = $1 AND a.id = $2 AND s.active AND s.customer_visible AND s.current_version > 0`, hc.WorkspaceID, article).Scan(&s.Slug, &s.Name)
	if db.IsNotFound(err) {
		return nil, nil
	}
	return &s, err
}
