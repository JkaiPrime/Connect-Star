package customerportal

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/helpdesk/hdtest"
)

const cpf = "529.982.247-25"

// serviceSession is a customer of a workspace whose Tefway-style catalog and request types are imported.
func serviceSession(t *testing.T) (*hdtest.Env, hdtest.WS, hdtest.Auth, uuid.UUID) {
	t.Helper()
	e, ws, _, auth := ticketSession(t)
	team := uuid.New()
	for _, n := range []string{"Comercial", "Suporte N2", "Financeiro", "Suporte N1", "Atendimento", "Homologação"} {
		id := uuid.New()
		if n == "Comercial" {
			id = team
		}
		e.Exec(`INSERT INTO teams (id, workspace_id, name, private) VALUES ($1, $2, $3, true)`, id, ws.ID, n)
	}
	adm := ws.Admin.As(ws)
	for _, step := range []struct {
		path, route string
		want        int
	}{
		{"../../../deploy/tefway/tef-reference-catalog.json", "/v1/service-catalogs/import", 201},
		{"../../../deploy/tefway/service-definitions.json", "/v1/service-definitions/import", 200},
	} {
		raw, err := os.ReadFile(step.path)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		e.Do("POST", step.route, adm, body).Want(t, step.want)
	}
	return e, ws, auth, team
}

func submit(e *hdtest.Env, ws hdtest.WS, a hdtest.Auth, service string, version int, key string, values map[string]any) *hdtest.Resp {
	return e.Do("POST", "/v1/customer/portal/service-requests", a, map[string]any{"workspace_slug": ws.Slug, "service": service, "version": version, "idempotency_key": key, "values": values})
}

func credValues() map[string]any {
	return map[string]any{"request_type": "novo", "product": "SITEF", "cnpj": "11.222.333/0001-81", "razao_social": "Loja Ltda", "pdvs": 3,
		"responsavel_nome": "Maria Souza", "responsavel_cpf": cpf, "responsavel_email": "maria@example.com", "responsavel_telefone": "(11) 91234-5678",
		"acquirers": []any{map[string]any{"authorizer": "STONE", "estabelecimento": "123456789", "numero_logico": strings.Repeat("a", 32)}, map[string]any{"authorizer": "ADIQ", "numero_logico": "000123"}}}
}

func TestServiceRequestFlow(t *testing.T) {
	e, ws, a, team := serviceSession(t)
	var cards struct {
		Data []struct{ Slug string }
	}
	e.Do("GET", "/v1/customer/portal/services", a, nil).Want(t, 200).JSON(t, &cards)
	got := map[string]bool{}
	for _, c := range cards.Data {
		got[c.Slug] = true
	}
	if !got["credenciamento"] || !got["segunda-via-boleto"] || got["pix"] || got["homologacao"] || len(cards.Data) != 6 {
		t.Fatalf("offered: %v", got)
	}
	var form struct{ Version int }
	e.Do("GET", "/v1/customer/portal/services/credenciamento", a, nil).Want(t, 200).JSON(t, &form)
	e.Do("GET", "/v1/customer/portal/services/pix", a, nil).Want(t, 404)

	// Compatible choices come from the catalog; another product has none.
	var opts struct{ Data []struct{ Code string } }
	e.Do("GET", "/v1/customer/portal/services/credenciamento/options?field=acquirers.authorizer&product=SITEF", a, nil).Want(t, 200).JSON(t, &opts)
	if len(opts.Data) < 16 {
		t.Fatalf("sitef authorizers: %d", len(opts.Data))
	}
	e.Do("GET", "/v1/customer/portal/services/credenciamento/options?field=acquirers.authorizer&product=DTEF", a, nil).Want(t, 200).JSON(t, &opts)
	if len(opts.Data) != 0 {
		t.Fatalf("dtef offered %d authorizers", len(opts.Data))
	}

	// A valid request: one ticket in the definition's department, CPF nowhere in the clear.
	var tk struct {
		ID      uuid.UUID
		Subject string
	}
	submit(e, ws, a, "credenciamento", form.Version, "key-12345678", credValues()).Want(t, 201).JSON(t, &tk)
	if !strings.Contains(tk.Subject, "11.222.333/0001-81") || strings.Contains(tk.Subject, "529") {
		t.Fatalf("subject: %s", tk.Subject)
	}
	var tid uuid.UUID
	e.Scalar(`SELECT team_id FROM tickets WHERE id = $1`, &tid, tk.ID)
	if tid != team {
		t.Fatalf("team %s, want Comercial", tid)
	}
	var leaks int
	e.Scalar(`SELECT (SELECT count(*) FROM messages WHERE body_text ILIKE '%529%982%' OR body_html ILIKE '%52998224725%')
		+ (SELECT count(*) FROM tickets WHERE subject ILIKE '%52998224725%' OR fields::text LIKE '%52998224725%')
		+ (SELECT count(*) FROM service_requests WHERE submitted::text LIKE '%52998224725%' OR display::text LIKE '%52998224725%' OR display::text LIKE '%529.982%' OR position('52998224725'::bytea IN sensitive_enc) > 0)`, &leaks)
	if leaks != 0 {
		t.Fatalf("cpf stored in the clear in %d places", leaks)
	}

	// Retry and refresh: same key, same ticket, one row.
	var again struct{ ID uuid.UUID }
	submit(e, ws, a, "credenciamento", form.Version, "key-12345678", credValues()).Want(t, 201).JSON(t, &again)
	if again.ID != tk.ID {
		t.Fatal("a retry created another ticket")
	}
	// An equivalent request with a new key is a legitimate second request.
	var second struct{ ID uuid.UUID }
	submit(e, ws, a, "credenciamento", form.Version, "key-87654321", credValues()).Want(t, 201).JSON(t, &second)
	if second.ID == tk.ID {
		t.Fatal("a new key was treated as a retry")
	}
	var n int
	e.Scalar(`SELECT count(*) FROM service_requests WHERE workspace_id = $1`, &n, ws.ID)
	if n != 2 {
		t.Fatalf("%d stored requests", n)
	}

	// Rejections: the field and code, never the value.
	bad := credValues()
	bad["cnpj"], bad["pdvs"] = "11222333000182", 0
	var prob struct {
		Errors []struct{ Message, Location string }
	}
	r := submit(e, ws, a, "credenciamento", form.Version, "key-bad-0001", bad).Want(t, 422)
	r.JSON(t, &prob)
	if len(prob.Errors) != 2 || strings.Contains(string(r.Body), "11222333000182") {
		t.Fatalf("errors: %s", r.Body)
	}
	submit(e, ws, a, "credenciamento", form.Version+1, "key-ver-0001", credValues()).Want(t, 409)
	submit(e, ws, a, "pix", 1, "key-pix-0001", map[string]any{}).Want(t, 404)

	// Employees: the department reads masked values and may reveal; a global reader reads but cannot reveal.
	comercial := e.AddUser(ws, "agent", "Camila Comercial")
	global := e.AddUser(ws, "agent", "Diego Global")
	other := e.AddUser(ws, "agent", "Olga Outra")
	gt := uuid.New()
	e.Exec(`INSERT INTO teams (id, workspace_id, name, private, global_read) VALUES ($1, $2, 'Desenvolvimento', true, true)`, gt, ws.ID)
	e.Exec(`INSERT INTO team_members (team_id, user_id) VALUES ($1, $2), ($3, $4)`, team, comercial.ID, gt, global.ID)
	path := "/v1/tickets/" + tk.ID.String() + "/service-request"
	var sr struct {
		DefinitionName    string `json:"definition_name"`
		SvcRequestDisplay struct{ Rows []struct{ Key, Value string } }
	}
	rr := e.Do("GET", path, comercial.As(ws), nil).Want(t, 200)
	rr.JSON(t, &sr)
	if sr.DefinitionName != "Credenciamento" || strings.Contains(string(rr.Body), "52998224725") || !strings.Contains(string(rr.Body), "•••.•••.•••-25") {
		t.Fatalf("agent view: %s", rr.Body)
	}
	e.Do("GET", path, global.As(ws), nil).Want(t, 200)
	e.Do("GET", path, other.As(ws), nil).Want(t, 404)
	// Reaching and changing the ticket is not the permission to reveal: it is granted to a person by an administrator.
	var rev struct{ Values map[string]string }
	e.Do("POST", path+"/reveal", comercial.As(ws), nil).Want(t, 403)
	canReveal := func(a hdtest.Auth) bool {
		var v struct {
			CanReveal bool `json:"can_reveal"`
		}
		if r := e.Do("GET", path, a, nil); r.Status == 200 {
			r.JSON(t, &v)
		}
		return v.CanReveal
	}
	if canReveal(comercial.As(ws)) {
		t.Fatal("can_reveal without the permission")
	}
	grant := func(u uuid.UUID) string { return "/v1/service-reveal-grants/" + u.String() }
	e.Do("PUT", grant(comercial.ID), comercial.As(ws), nil).Want(t, 403) // an agent cannot grant itself
	e.Do("PUT", grant(global.ID), ws.Admin.As(ws), nil).Want(t, 204)
	e.Do("PUT", grant(comercial.ID), ws.Admin.As(ws), nil).Want(t, 204)
	e.Do("PUT", grant(comercial.ID), ws.Admin.As(ws), nil).Want(t, 204) // idempotent
	e.Do("PUT", grant(ws.Viewer.ID), ws.Admin.As(ws), nil).Want(t, 404) // a viewer reads only
	e.Do("PUT", grant(uuid.New()), ws.Admin.As(ws), nil).Want(t, 404)   // not a member
	if !canReveal(comercial.As(ws)) || canReveal(other.As(ws)) || canReveal(ws.Viewer.As(ws)) {
		t.Fatal("can_reveal does not follow the permission")
	}
	e.Do("POST", path+"/reveal", comercial.As(ws), nil).Want(t, 200).JSON(t, &rev)
	if rev.Values["responsavel_cpf"] != "52998224725" {
		t.Fatalf("reveal: %v", rev.Values)
	}
	// Even with the permission, a global reader cannot change the ticket, so it cannot reveal.
	e.Do("POST", path+"/reveal", global.As(ws), nil).Want(t, 404)
	e.Do("POST", path+"/reveal", other.As(ws), nil).Want(t, 404)
	if canReveal(global.As(ws)) {
		t.Fatal("global reader sees can_reveal")
	}
	var audited int
	e.Scalar(`SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'service_request.sensitive_revealed'`, &audited, ws.ID)
	if audited != 1 {
		t.Fatalf("audit entries: %d", audited)
	}
	var detail string
	e.Scalar(`SELECT coalesce(string_agg(data::text, ''), '') FROM audit_logs WHERE workspace_id = $1`, &detail, ws.ID)
	if strings.Contains(detail, "52998224725") {
		t.Fatal("a revealed value reached the audit log")
	}
	// Repeated reveals are bounded per person.
	limited := false
	for i := 0; i < 40 && !limited; i++ {
		limited = e.Do("POST", path+"/reveal", comercial.As(ws), nil).Status == 429
	}
	if !limited {
		t.Fatal("reveals are not rate limited")
	}
	// A ticket without a structured request is a 404, not a server error.
	e.Exec(`DELETE FROM service_requests WHERE ticket_id = $1`, tk.ID)
	e.Do("POST", path+"/reveal", comercial.As(ws), nil).Want(t, 404)
	// Revocation takes effect at once; so does leaving the workspace.
	e.Do("DELETE", grant(comercial.ID), ws.Admin.As(ws), nil).Want(t, 204)
	e.Do("POST", path+"/reveal", comercial.As(ws), nil).Want(t, 403)
	e.Exec(`DELETE FROM members WHERE workspace_id = $1 AND user_id = $2`, ws.ID, global.ID)
	var left int
	e.Scalar(`SELECT count(*) FROM service_reveal_grants WHERE workspace_id = $1`, &left, ws.ID)
	if left != 0 {
		t.Fatalf("grants after removal: %d", left)
	}
}

func TestServiceCatalogVersionsAndIsolation(t *testing.T) {
	e, ws, a, _ := serviceSession(t)
	var form struct{ Version int }
	e.Do("GET", "/v1/customer/portal/services/segunda-via-boleto", a, nil).Want(t, 200).JSON(t, &form)
	ok := map[string]any{"cnpj": "11222333000181", "referencia": "2026-11"}
	var first struct{ ID uuid.UUID }
	submit(e, ws, a, "segunda-via-boleto", form.Version, "boleto-0001", ok).Want(t, 201).JSON(t, &first)
	// A request without repeated groups lists no tables as an empty array, never null.
	var tk uuid.UUID
	e.Scalar(`SELECT ticket_id FROM service_requests WHERE ticket_id = $1`, &tk, first.ID)
	reader := e.AddUser(ws, "agent", "Bia Boleto")
	e.Exec(`INSERT INTO team_members (team_id, user_id) SELECT team_id, $1 FROM tickets WHERE id = $2`, reader.ID, tk)
	if body := e.Do("GET", "/v1/tickets/"+tk.String()+"/service-request", reader.As(ws), nil).Want(t, 200).Body; !strings.Contains(string(body), `"tables":[]`) {
		t.Fatalf("display: %s", body)
	}

	// The administrator changes the form: a new version; the old ticket keeps what it was.
	var defs struct{ Data []struct{ ID, Slug string } }
	e.Do("GET", "/v1/service-definitions", ws.Admin.As(ws), nil).Want(t, 200).JSON(t, &defs)
	var id string
	for _, d := range defs.Data {
		if d.Slug == "segunda-via-boleto" {
			id = d.ID
		}
	}
	e.Do("PATCH", "/v1/service-definitions/"+id, ws.Admin.As(ws), map[string]any{"summary": "novo campo", "schema": map[string]any{"fields": []any{
		map[string]any{"key": "cnpj", "label": "CNPJ", "type": "cnpj", "required": true},
		map[string]any{"key": "referencia", "label": "Mês", "type": "month", "required": true},
		map[string]any{"key": "valor", "label": "Valor", "type": "text"}}}}).Want(t, 200)
	submit(e, ws, a, "segunda-via-boleto", form.Version, "boleto-0002", ok).Want(t, 409)
	var v2 struct{ Version int }
	e.Do("GET", "/v1/customer/portal/services/segunda-via-boleto", a, nil).Want(t, 200).JSON(t, &v2)
	if v2.Version != form.Version+1 {
		t.Fatalf("version %d", v2.Version)
	}
	var stored int
	e.Scalar(`SELECT version FROM service_requests WHERE ticket_id = $1`, &stored, first.ID)
	if stored != form.Version {
		t.Fatalf("history rewritten: %d", stored)
	}
	var kept int
	e.Scalar(`SELECT count(*) FROM service_definition_versions WHERE definition_id = $1`, &kept, id)
	if kept != 2 {
		t.Fatalf("versions: %d", kept)
	}
	// Deactivated: gone for customers, history untouched.
	e.Do("PATCH", "/v1/service-definitions/"+id, ws.Admin.As(ws), map[string]any{"active": false}).Want(t, 200)
	e.Do("GET", "/v1/customer/portal/services/segunda-via-boleto", a, nil).Want(t, 404)
	submit(e, ws, a, "segunda-via-boleto", v2.Version, "boleto-0003", ok).Want(t, 404)
	// Agents and viewers cannot administer.
	e.Do("GET", "/v1/service-definitions", ws.Agent.As(ws), nil).Want(t, 403)
	e.Do("PATCH", "/v1/service-definitions/"+id, ws.Agent.As(ws), map[string]any{"active": true}).Want(t, 403)

	// A second workspace has its own definitions: ids never cross, a slug of another workspace is no help.
	e2, ws2, b, _ := serviceSession(t)
	var id2 string
	e2.Scalar(`SELECT id::text FROM service_definitions WHERE workspace_id = $1 AND slug = 'segunda-via-boleto'`, &id2, ws2.ID)
	if id2 == id {
		t.Fatal("definition shared across workspaces")
	}
	e2.Do("GET", "/v1/service-definitions/"+id, ws2.Admin.As(ws2), nil).Want(t, 404)
	submit(e2, ws, b, "segunda-via-boleto", 1, "boleto-0009", ok).Want(t, 404)
}

func TestServiceReviewHardening(t *testing.T) {
	e, ws, a, _ := serviceSession(t)
	adm := ws.Admin.As(ws)
	var defs struct{ Data []struct{ ID, Slug string } }
	e.Do("GET", "/v1/service-definitions", adm, nil).Want(t, 200).JSON(t, &defs)
	id := map[string]string{}
	for _, d := range defs.Data {
		id[d.Slug] = d.ID
	}
	// Re-importing a bundle that does not state availability or department keeps the administrator's choices.
	e.Do("PATCH", "/v1/service-definitions/"+id["segunda-via-boleto"], adm, map[string]any{"active": false}).Want(t, 200)
	raw, _ := os.ReadFile("../../../deploy/tefway/service-definitions.json")
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	for _, d := range body["definitions"].([]any) {
		m := d.(map[string]any)
		delete(m, "active")
		delete(m, "team")
	}
	e.Do("POST", "/v1/service-definitions/import", adm, body).Want(t, 200)
	var act bool
	var team *string
	e.Scalar(`SELECT active FROM service_definitions WHERE id = $1`, &act, id["segunda-via-boleto"])
	e.Scalar(`SELECT team_id::text FROM service_definitions WHERE id = $1`, &team, id["credenciamento"])
	if act || team == nil {
		t.Fatalf("re-import reset the administrator's state: active=%v team=%v", act, team)
	}
	// A catalog whose identifier pattern is not anchored is refused at import.
	e.Do("POST", "/v1/service-catalogs/import", adm, map[string]any{"key": "bad", "label": "Bad", "items": []any{
		map[string]any{"kind": "authorizer", "code": "X", "label": "X", "attrs": map[string]any{"identifiers": map[string]any{"id": "abc"}}}}}).Want(t, 422)
	// An API key with tickets:write never reveals personal data.
	var form struct{ Version int }
	e.Do("GET", "/v1/customer/portal/services/credenciamento", a, nil).Want(t, 200).JSON(t, &form)
	var tk struct{ ID uuid.UUID }
	submit(e, ws, a, "credenciamento", form.Version, "review-key-0001", credValues()).Want(t, 201).JSON(t, &tk)
	key := hdtest.Auth{Bearer: e.APIKey(ws, "tickets:read", "tickets:write"), Workspace: ws.ID}
	e.Do("POST", "/v1/tickets/"+tk.ID.String()+"/service-request/reveal", key, nil).Want(t, 403)
	// A retry still answers after the form was republished.
	e.Do("PATCH", "/v1/service-definitions/"+id["credenciamento"], adm, map[string]any{"summary": "x", "schema": map[string]any{"fields": []any{
		map[string]any{"key": "cnpj", "label": "CNPJ", "type": "cnpj", "required": true}}}}).Want(t, 200)
	var again struct{ ID uuid.UUID }
	submit(e, ws, a, "credenciamento", form.Version, "review-key-0001", credValues()).Want(t, 201).JSON(t, &again)
	if again.ID != tk.ID {
		t.Fatal("a retry after a republished form was not answered with the same ticket")
	}
	// The workspace, with its definitions, requests, article links and catalog versions, can be deleted.
	e.Exec(`DELETE FROM workspaces WHERE id = $1`, ws.ID)
}

// Administrators importing together both succeed in turn: versions are numbered one import at a time, a repeated
// import adds no version, and what an administrator configured (availability, department) survives a re-import.
func TestConcurrentImportsAreSerializedAndIdempotent(t *testing.T) {
	e, ws, _, team := serviceSession(t)
	adm := ws.Admin.As(ws)
	bundle := func(label string) map[string]any {
		return map[string]any{"key": "conc", "label": label, "items": []any{map[string]any{"kind": "product", "code": "SITEF", "label": "SiTef"}}}
	}
	run := func(n int, body func(i int) (string, any)) map[int]int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		codes := map[int]int{}
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				path, b := body(i)
				c := e.Do("POST", path, adm, b).Status
				mu.Lock()
				codes[c]++
				mu.Unlock()
			}()
		}
		wg.Wait()
		return codes
	}
	versions := func() int {
		var n int
		e.Scalar(`SELECT count(*) FROM service_catalogs WHERE workspace_id = $1 AND key = 'conc'`, &n, ws.ID)
		return n
	}
	if c := run(8, func(i int) (string, any) { return "/v1/service-catalogs/import", bundle("Mesmo conteúdo") }); c[201] != 8 || versions() != 1 {
		t.Fatalf("identical imports: %v, %d versions", c, versions())
	}
	if c := run(8, func(i int) (string, any) {
		return "/v1/service-catalogs/import", bundle("Conteúdo " + string(rune('A'+i)))
	}); c[201] != 8 || versions() != 9 {
		t.Fatalf("distinct imports: %v, %d versions", c, versions())
	}
	var distinct int
	e.Scalar(`SELECT count(DISTINCT version) FROM service_catalogs WHERE workspace_id = $1 AND key = 'conc'`, &distinct, ws.ID)
	if distinct != 9 {
		t.Fatalf("versions are not unique: %d", distinct)
	}

	// The administrator turns a type off and moves it; concurrent re-imports of the shipped bundle change neither.
	var defs struct{ Data []struct{ ID, Slug string } }
	e.Do("GET", "/v1/service-definitions", adm, nil).Want(t, 200).JSON(t, &defs)
	var id string
	for _, d := range defs.Data {
		if d.Slug == "numero-logico" {
			id = d.ID
		}
	}
	e.Do("PATCH", "/v1/service-definitions/"+id, adm, map[string]any{"active": false, "team_id": team.String()}).Want(t, 200)
	raw, err := os.ReadFile("../../../deploy/tefway/service-definitions.json")
	if err != nil {
		t.Fatal(err)
	}
	var shipped map[string]any
	_ = json.Unmarshal(raw, &shipped)
	if c := run(6, func(i int) (string, any) { return "/v1/service-definitions/import", shipped }); c[200] != 6 {
		t.Fatalf("definition imports: %v", c)
	}
	var active bool
	var kept uuid.UUID
	var versionsOfDef int
	e.Scalar(`SELECT active FROM service_definitions WHERE id = $1`, &active, id)
	e.Scalar(`SELECT team_id FROM service_definitions WHERE id = $1`, &kept, id)
	e.Scalar(`SELECT count(*) FROM service_definition_versions WHERE definition_id = $1`, &versionsOfDef, id)
	if active || kept != team || versionsOfDef != 1 {
		t.Fatalf("re-import changed the definition: active=%v team=%v versions=%d", active, kept, versionsOfDef)
	}
}

// The configuration services are SiTef only, decided by the definition: no product travels from the browser, a
// different one is refused, and the options and compatibility the portal reads follow the definition's product.
func TestSiTefOnlyServicesCannotBeBypassed(t *testing.T) {
	e, ws, a, _ := serviceSession(t)
	for _, slug := range []string{"numero-logico", "roteamento-bandeiras"} {
		var form struct {
			Version int
			Schema  struct {
				Product string
				Fields  []struct{ Key string }
			}
		}
		e.Do("GET", "/v1/customer/portal/services/"+slug, a, nil).Want(t, 200).JSON(t, &form)
		if form.Schema.Product != "SITEF" {
			t.Fatalf("%s product: %q", slug, form.Schema.Product)
		}
		for _, f := range form.Schema.Fields {
			if f.Key == "product" {
				t.Fatalf("%s offers a product field", slug)
			}
		}
	}
	var nl struct{ Version int }
	e.Do("GET", "/v1/customer/portal/services/numero-logico", a, nil).Want(t, 200).JSON(t, &nl)
	ok := map[string]any{"cnpj": "11222333000181", "authorizer": "ADIQ", "numero_logico": "000123"}
	for _, p := range []string{"DTEF", "PAYGO", "POS_PIN", "SITEFX"} {
		bad := map[string]any{"cnpj": "11222333000181", "authorizer": "ADIQ", "numero_logico": "000123", "product": p}
		submit(e, ws, a, "numero-logico", nl.Version, "np-"+p+"-0001", bad).Want(t, 422)
	}
	var created struct{ ID uuid.UUID }
	submit(e, ws, a, "numero-logico", nl.Version, "np-ok-0001", ok).Want(t, 201).JSON(t, &created)
	var product string
	e.Scalar(`SELECT submitted->>'product' FROM service_requests WHERE ticket_id = $1`, &product, created.ID)
	if product != "SITEF" {
		t.Fatalf("stored product %q", product)
	}
	// Options and compatibility answer for SiTef even when the browser asks for another product.
	var opts struct{ Data []struct{ Code string } }
	e.Do("GET", "/v1/customer/portal/services/numero-logico/options?field=authorizer&product=DTEF", a, nil).Want(t, 200).JSON(t, &opts)
	if len(opts.Data) < 50 {
		t.Fatalf("authorizers offered for the service's product: %d", len(opts.Data))
	}
	var rb struct{ Version int }
	e.Do("GET", "/v1/customer/portal/services/roteamento-bandeiras", a, nil).Want(t, 200).JSON(t, &rb)
	var compat struct{ Brands map[string][]string }
	e.Do("GET", "/v1/customer/portal/services/roteamento-bandeiras/compatibility?field=routes.authorizer&product=DTEF", a, nil).Want(t, 200).JSON(t, &compat)
	if len(compat.Brands) != 132 {
		t.Fatalf("brands in the matrix: %d", len(compat.Brands))
	}
	routed := 0
	for _, authorizers := range compat.Brands {
		if len(authorizers) > 0 {
			routed++
		}
	}
	if routed != 132 {
		t.Fatalf("every brand has a compatible authorizer: %d", routed)
	}
	// The routing service refuses a product too.
	submit(e, ws, a, "roteamento-bandeiras", rb.Version, "rt-bad-0001", map[string]any{"cnpj": "11222333000181", "product": "DTEF",
		"routes": []any{map[string]any{"brand": "VISA_CREDITO", "authorizer": "ADIQ"}}}).Want(t, 422)
	// The credentialing form offers multibrand routing for SiTef and takes its compatibility from the catalog.
	var cred struct{ Version int }
	e.Do("GET", "/v1/customer/portal/services/credenciamento", a, nil).Want(t, 200).JSON(t, &cred)
	e.Do("GET", "/v1/customer/portal/services/credenciamento/compatibility?field=multibandeiras.authorizer&product=SITEF", a, nil).Want(t, 200)
	v := credValues()
	v["multibandeiras"] = []any{map[string]any{"brand": "VISA_CREDITO", "authorizer": "STONE"}}
	submit(e, ws, a, "credenciamento", cred.Version, "mb-ok-0001", v).Want(t, 201)
}
