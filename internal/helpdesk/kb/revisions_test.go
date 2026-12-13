package kb_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/helpdesk/hdtest"
	"github.com/useopendesk/opendesk/internal/helpdesk/kb"
)

type rev struct {
	Number       int     `json:"number"`
	Status       string  `json:"status"`
	Summary      string  `json:"summary"`
	Note         string  `json:"note"`
	BodyHTML     *string `json:"body_html"`
	RestoredFrom *int    `json:"restored_from"`
}

func revs(t *testing.T, e *hdtest.Env, a hdtest.Auth, id string) []rev {
	t.Helper()
	var l struct{ Data []rev }
	e.Do("GET", "/v1/kb/articles/"+id+"/revisions", a, nil).Want(t, 200).JSON(t, &l)
	return l.Data
}

func TestArticleRevisionsAndPublicHistory(t *testing.T) {
	e := hdtest.New(t, kb.Register)
	ws := e.NewWorkspace()
	agent := ws.Agent.As(ws)
	e.Exec(`UPDATE brands SET help_center_enabled = true WHERE id = $1`, ws.BrandID)

	art := createArticle(t, e, agent, map[string]any{"title": "Boleto", "body_html": "<p>v1</p>", "status": "published"})
	if r := revs(t, e, agent, art.ID); len(r) != 1 || r[0].Number != 1 || r[0].Status != "published" {
		t.Fatalf("first revision: %+v", r)
	}
	patch := func(v int, body map[string]any) int {
		body["version"] = v
		return e.Do("PATCH", "/v1/kb/articles/"+art.ID, agent, body).Status
	}
	if s := patch(1, map[string]any{"body_html": "<p>v2</p>", "revision_summary": "Valores atualizados", "revision_note": "pedido do financeiro"}); s != 200 {
		t.Fatalf("patch %d", s)
	}
	// An edit that started from an older version is refused, never merged silently.
	if s := patch(1, map[string]any{"body_html": "<p>stale</p>"}); s != 409 {
		t.Fatalf("stale edit: %d", s)
	}
	// A draft stretch, then published again.
	patch(2, map[string]any{"status": "draft", "body_html": "<p>rascunho secreto</p>", "revision_summary": "interno"})
	patch(3, map[string]any{"status": "published", "body_html": "<p>v3</p>", "revision_summary": "Publicado de novo"})
	all := revs(t, e, agent, art.ID)
	if len(all) != 4 || all[0].Number != 4 {
		t.Fatalf("revisions: %+v", all)
	}

	var h struct {
		CurrentRevision int    `json:"current_revision"`
		OriginalAuthor  string `json:"original_author"`
		Revisions       []struct {
			Number     int    `json:"number"`
			Summary    string `json:"summary"`
			AuthorName string `json:"author_name"`
		}
	}
	url := "/v1/public/help/" + ws.Slug + "/articles/" + art.Slug + "/history-placeholder"
	url = "/v1/public/help/" + ws.Slug + "/articles/" + art.Slug + "/revisions"
	r := e.Do("GET", url, hdtest.Auth{}, nil).Want(t, 200)
	r.JSON(t, &h)
	if h.CurrentRevision != 4 || len(h.Revisions) != 3 || h.Revisions[0].Summary != "Publicado de novo" || h.OriginalAuthor != "Anna Agent" {
		t.Fatalf("public history: %s", r.Body)
	}
	for _, rv := range h.Revisions {
		if rv.Number == 3 {
			t.Fatal("a draft revision is public")
		}
	}
	for _, leak := range []string{"rascunho secreto", "pedido do financeiro", "interno", ws.Agent.ID.String(), ws.Agent.Email, "body_html", "note"} {
		if strings.Contains(string(r.Body), leak) {
			t.Fatalf("public history leaks %q: %s", leak, r.Body)
		}
	}
	// The public article carries no employee id or email either.
	pa := e.Do("GET", "/v1/public/help/"+ws.Slug+"/articles/"+art.Slug, hdtest.Auth{}, nil).Want(t, 200)
	for _, leak := range []string{ws.Agent.ID.String(), ws.Agent.Email} {
		if strings.Contains(string(pa.Body), leak) {
			t.Fatalf("public article leaks %q", leak)
		}
	}

	// Restoring revision 1 adds revision 5; 1 to 4 stay as they were.
	before := revs(t, e, agent, art.ID)
	e.Do("POST", "/v1/kb/articles/"+art.ID+"/revisions/1/restore", agent, map[string]any{}).Want(t, 200)
	after := revs(t, e, agent, art.ID)
	if len(after) != 5 || after[0].Number != 5 || after[0].RestoredFrom == nil || *after[0].RestoredFrom != 1 {
		t.Fatalf("restore: %+v", after)
	}
	for i := range before {
		if before[i] != after[i+1] && (before[i].Number != after[i+1].Number || before[i].Summary != after[i+1].Summary || before[i].Note != after[i+1].Note) {
			t.Fatalf("history rewritten at %d", before[i].Number)
		}
	}
	var one rev
	e.Do("GET", "/v1/kb/articles/"+art.ID+"/revisions/5", agent, nil).Want(t, 200).JSON(t, &one)
	if one.BodyHTML == nil || !strings.Contains(*one.BodyHTML, "v1") {
		t.Fatalf("restored body: %v", one.BodyHTML)
	}
	// A restore is a draft: the help center stops serving the article and the restored text never reaches a customer
	// until an editor publishes it, which is its own revision.
	var st string
	e.Scalar(`SELECT status FROM kb_articles WHERE id = $1`, &st, art.ID)
	if st != "draft" || after[0].Status != "draft" {
		t.Fatalf("restored article status %q, revision %q", st, after[0].Status)
	}
	e.Do("GET", "/v1/public/help/"+ws.Slug+"/articles/"+art.Slug, hdtest.Auth{}, nil).Want(t, 404)
	if body := e.Do("GET", url, hdtest.Auth{}, nil).Body; strings.Contains(string(body), `"number":5`) {
		t.Fatalf("restored draft in the public history: %s", body)
	}
	e.Do("PATCH", "/v1/kb/articles/"+art.ID, agent, map[string]any{"status": "published", "revision_summary": "Republicado"}).Want(t, 200)
	if again := revs(t, e, agent, art.ID); len(again) != 6 || again[0].Status != "published" {
		t.Fatalf("publication is not its own revision: %+v", again)
	}
	pa = e.Do("GET", "/v1/public/help/"+ws.Slug+"/articles/"+art.Slug, hdtest.Auth{}, nil).Want(t, 200)
	if !strings.Contains(string(pa.Body), "v1") {
		t.Fatalf("republished body: %s", pa.Body)
	}
	e.Do("POST", "/v1/kb/articles/"+art.ID+"/revisions/99/restore", agent, map[string]any{}).Want(t, 404)
	// Reading history is for employees who edit the knowledge base.
	e.Do("GET", "/v1/kb/articles/"+art.ID+"/revisions", ws.Viewer.As(ws), nil).Want(t, 403)

	// A help center that hides authors shows none.
	e.Exec(`UPDATE brands SET kb_author_display = 'hidden' WHERE id = $1`, ws.BrandID)
	r = e.Do("GET", url, hdtest.Auth{}, nil).Want(t, 200)
	if strings.Contains(string(r.Body), "Anna Agent") {
		t.Fatalf("author shown: %s", r.Body)
	}
	if pa = e.Do("GET", "/v1/public/help/"+ws.Slug+"/articles/"+art.Slug, hdtest.Auth{}, nil).Want(t, 200); strings.Contains(string(pa.Body), "Anna Agent") {
		t.Fatal("author shown on the article")
	}
	// A suspended or removed-from-view author keeps their attribution in the history.
	e.Exec(`UPDATE members SET suspended_at = now() WHERE user_id = $1`, ws.Agent.ID)
	var name string
	e.Scalar(`SELECT u.name FROM kb_article_revisions r JOIN users u ON u.id = r.author_id WHERE r.article_id = $1 AND r.number = 1`, &name, art.ID)
	if name != "Anna Agent" {
		t.Fatal("attribution lost")
	}
}

func TestConcurrentArticleEdits(t *testing.T) {
	e := hdtest.New(t, kb.Register)
	ws := e.NewWorkspace()
	agent := ws.Agent.As(ws)
	art := createArticle(t, e, agent, map[string]any{"title": "Race", "body_html": "<p>x</p>"})
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := e.Do("PATCH", "/v1/kb/articles/"+art.ID, agent, map[string]any{"version": 1, "body_html": "<p>edit</p>"}).Status
			mu.Lock()
			codes[s]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[200] != 1 || codes[409] != 5 {
		t.Fatalf("concurrent edits: %v", codes)
	}
	if n := len(revs(t, e, agent, art.ID)); n != 2 {
		t.Fatalf("%d revisions", n)
	}
}

func TestArticleServiceLink(t *testing.T) {
	e := hdtest.New(t, kb.Register)
	ws := e.NewWorkspace()
	agent := ws.Agent.As(ws)
	e.Exec(`UPDATE brands SET help_center_enabled = true WHERE id = $1`, ws.BrandID)
	art := createArticle(t, e, agent, map[string]any{"title": "Segunda via", "body_html": "<p>x</p>", "status": "published"})
	def := uuid.New()
	e.Exec(`INSERT INTO service_definitions (id, workspace_id, slug, name, current_version) VALUES ($1, $2, 'segunda-via-boleto', 'Segunda via de boleto', 1)`, def, ws.ID)
	e.Do("PATCH", "/v1/kb/articles/"+art.ID, agent, map[string]any{"service_definition_id": def.String()}).Want(t, 200)
	get := func() string {
		return string(e.Do("GET", "/v1/public/help/"+ws.Slug+"/articles/"+art.Slug, hdtest.Auth{}, nil).Want(t, 200).Body)
	}
	if b := get(); !strings.Contains(b, `"slug":"segunda-via-boleto"`) || strings.Contains(b, def.String()) {
		t.Fatalf("offer: %s", b)
	}
	// Inactive: fails safe, no offer and no error.
	e.Exec(`UPDATE service_definitions SET active = false WHERE id = $1`, def)
	if b := get(); strings.Contains(b, "segunda-via-boleto") {
		t.Fatalf("inactive offered: %s", b)
	}
	// Another workspace's definition cannot be linked.
	other := e.NewWorkspace()
	foreign := uuid.New()
	e.Exec(`INSERT INTO service_definitions (id, workspace_id, slug, name, current_version) VALUES ($1, $2, 'x', 'X', 1)`, foreign, other.ID)
	e.Do("PATCH", "/v1/kb/articles/"+art.ID, agent, map[string]any{"service_definition_id": foreign.String()}).Want(t, 404)
	e.Do("PATCH", "/v1/kb/articles/"+art.ID, agent, map[string]any{"service_definition_id": nil}).Want(t, 200)
}
