package whatsapp_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/whatsapp"
)

// parked turns the harness connection into one the migration left without an instance.
func (h *tfHarness) parked(t *testing.T) {
	t.Helper()
	h.e.Exec(`UPDATE whatsapp_connections SET provider_instance = 'unassigned-' || id::text WHERE id = $1`, h.conn.ID)
}

func (h *tfHarness) instanceOf(t *testing.T) (inst string, epoch int64) {
	h.e.Scalar(`SELECT provider_instance FROM whatsapp_connections WHERE id = $1`, &inst, h.conn.ID)
	h.e.Scalar(`SELECT lifecycle_epoch FROM whatsapp_connections WHERE id = $1`, &epoch, h.conn.ID)
	return
}

func TestMVP02ParkedSessionIsAssignedAnOperatorInstanceOnlyWhereTheSessionLives(t *testing.T) {
	h := newTfHarness(t)
	admin, agent := h.ws.Admin.As(h.ws), h.ws.Agent.As(h.ws)
	path := "/v1/whatsapp/connections/" + h.conn.ID.String() + "/instance"
	// An assigned session cannot be reassigned through this route.
	wantCode(t, h.e.Do("POST", path, admin, map[string]any{}).Want(t, 409), "whatsapp_instance_assigned")
	orig, _ := h.instanceOf(t)
	h.parked(t)
	// A parked session has no usable provider: the view says so.
	var list struct {
		Data []whatsapp.ConnectionView `json:"data"`
	}
	r := h.e.Do("GET", "/v1/whatsapp/connections", admin, nil).Want(t, 200)
	if err := json.Unmarshal(r.Body, &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range list.Data {
		if v.ID == h.conn.ID {
			found = v.NeedsInstance
		}
	}
	if !found {
		t.Fatalf("a parked session must say it needs an instance: %s", r.Body)
	}
	// The provider behind the only free instance does not know this session's token: refused, nothing changes.
	other := newFakeTefway()
	srv := httptest.NewServer(other.handler())
	defer srv.Close()
	cl, _ := whatsapp.NewTestTefwayClient(srv.URL, adminTok)
	h.s.SetTefwayInstanceClient("lab-b", cl)
	wantCode(t, h.e.Do("POST", path, admin, map[string]any{"instance": "lab-b"}).Want(t, 422), "whatsapp_instance_mismatch")
	if inst, _ := h.instanceOf(t); !strings.HasPrefix(inst, "unassigned-") {
		t.Fatalf("a refused assignment changed the instance: %s", inst)
	}
	// An instance the operator did not configure, or a URL, is refused: the workspace never names an endpoint.
	for _, bad := range []string{"https://evil.example", "nope", "../x"} {
		h.e.Do("POST", path, admin, map[string]any{"instance": bad}).Want(t, 422)
	}
	// Only a workspace admin assigns.
	h.e.Do("POST", path, agent, map[string]any{}).Want(t, 403)
	h.e.Do("POST", path, hdtestAnon(), map[string]any{}).Want(t, 401)
	// The default instance's provider holds the session: assigned, epoch bumped, audited.
	_, before := h.instanceOf(t)
	h.e.Do("POST", path, admin, map[string]any{"instance": orig}).Want(t, 200)
	inst, epoch := h.instanceOf(t)
	var audits int
	h.e.Scalar(`SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'whatsapp.instance_assigned'`, &audits, h.ws.ID)
	if inst != orig || epoch != before+1 || audits != 1 {
		t.Fatalf("instance %s epoch %d (was %d) audits %d", inst, epoch, before, audits)
	}
	// With no instance named, the free instance whose provider holds the session is found by itself.
	h.parked(t)
	h.e.Do("POST", path, admin, map[string]any{}).Want(t, 200)
	if inst, _ := h.instanceOf(t); strings.HasPrefix(inst, "unassigned-") || inst == "" {
		t.Fatalf("automatic assignment left %q", inst)
	}
	// The session works again (the provider is reachable through the assigned instance).
	h.e.Do("GET", "/v1/whatsapp/connections/"+h.conn.ID.String()+"/session", admin, nil).Want(t, 200)
}

func TestMVP02AnInstanceServesOneConnectionAndOtherWorkspacesCannotAssign(t *testing.T) {
	h := newTfHarness(t)
	orig, _ := h.instanceOf(t)
	h.parked(t)
	path := "/v1/whatsapp/connections/" + h.conn.ID.String() + "/instance"
	// Another workspace's admin sees no such connection.
	ows := h.e.NewWorkspace()
	other := ows.Admin.As(ows)
	h.e.Do("POST", path, other, map[string]any{}).Want(t, 404)
	// A second parked connection cannot take an instance a first one holds.
	h.e.Do("POST", path, h.ws.Admin.As(h.ws), map[string]any{"instance": orig}).Want(t, 200)
	second := uuid.New()
	h.e.Exec(`INSERT INTO whatsapp_connections (id, workspace_id, brand_id, name, provider, session_id, provider_instance, phone_number_id, waba_id, credentials_enc, status)
		SELECT $1::uuid, workspace_id, brand_id, 'second', 'tefway', 'sess-' || $1::uuid::text, 'unassigned-' || $1::uuid::text, 'tw:sess-' || $1::uuid::text, '', credentials_enc, 'connected' FROM whatsapp_connections WHERE id = $2`, second, h.conn.ID)
	h.e.Do("POST", "/v1/whatsapp/connections/"+second.String()+"/instance", h.ws.Admin.As(h.ws), map[string]any{"instance": orig}).Want(t, 422)
	var inst string
	h.e.Scalar(`SELECT provider_instance FROM whatsapp_connections WHERE id = $1`, &inst, second)
	if !strings.HasPrefix(inst, "unassigned-") {
		t.Fatalf("a second session took a held instance: %s", inst)
	}
}
