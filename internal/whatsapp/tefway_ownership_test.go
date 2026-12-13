package whatsapp_test

import (
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/config"
	"github.com/useopendesk/opendesk/internal/whatsapp"
)

func (h *tfHarness) lifecycle(t *testing.T, conn uuid.UUID, action string) int {
	t.Helper()
	body := map[string]any{}
	if action == "logout" {
		body["confirm"] = true
	}
	return h.e.Do("POST", "/v1/whatsapp/connections/"+conn.String()+"/session/"+action, h.ws.Admin.As(h.ws), body).Status
}

func TestTefwayLifecycleOperationsNeverRunTogetherAndALapsedLeaseRecovers(t *testing.T) {
	h := newTfHarness(t)
	h.e.Exec(`UPDATE whatsapp_connections SET lifecycle_lease_until = now() + interval '60 seconds', lifecycle_op = 'start' WHERE id = $1`, h.conn.ID)
	for _, a := range []string{"start", "stop", "logout"} {
		if got := h.lifecycle(t, h.conn.ID, a); got != http.StatusConflict {
			t.Fatalf("%s while another operation runs: %d, want 409", a, got)
		}
	}
	if got := h.e.Do("DELETE", "/v1/whatsapp/connections/"+h.conn.ID.String(), h.ws.Admin.As(h.ws), nil).Status; got != http.StatusConflict {
		t.Fatalf("delete while an operation runs: %d, want 409", got)
	}
	if h.f.byID[h.sess.id] == nil {
		t.Fatal("the session was touched while the lease was held")
	}
	// The owner died (restart): its lease lapses and the session is manageable again.
	h.e.Exec(`UPDATE whatsapp_connections SET lifecycle_lease_until = now() - interval '1 second' WHERE id = $1`, h.conn.ID)
	if got := h.lifecycle(t, h.conn.ID, "stop"); got != http.StatusOK {
		t.Fatalf("stop after the lease lapsed: %d", got)
	}
	var held bool
	h.e.Scalar(`SELECT lifecycle_lease_until IS NOT NULL FROM whatsapp_connections WHERE id = $1`, &held, h.conn.ID)
	if held {
		t.Fatal("a finished operation kept its lease")
	}
}

func TestTefwayConcurrentLifecycleRequestsAreSerialized(t *testing.T) {
	h := newTfHarness(t)
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- h.lifecycle(t, h.conn.ID, "stop") }()
	}
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	if ok == 0 {
		t.Fatal("no operation ran")
	}
}

func TestTefwayStaleWriterCannotOverwriteANewerOperation(t *testing.T) {
	h := newTfHarness(t)
	var epoch int64
	h.e.Scalar(`UPDATE whatsapp_connections SET lifecycle_epoch = lifecycle_epoch + 1 WHERE id = $1 RETURNING lifecycle_epoch`, &epoch, h.conn.ID)
	// A writer that read before the newer operation took the lease is refused silently.
	if err := h.s.SetSessionStateAt(h.e.Ctx, h.ws.ID, h.conn.ID, "connected", epoch-1); err != nil {
		t.Fatal(err)
	}
	var state string
	h.e.Scalar(`SELECT session_state FROM whatsapp_connections WHERE id = $1`, &state, h.conn.ID)
	if state == "connected" {
		t.Fatal("a stale writer changed the state")
	}
	if err := h.s.SetSessionStateAt(h.e.Ctx, h.ws.ID, h.conn.ID, "connected", epoch); err != nil {
		t.Fatal(err)
	}
	h.e.Scalar(`SELECT session_state FROM whatsapp_connections WHERE id = $1`, &state, h.conn.ID)
	if state != "connected" {
		t.Fatalf("the current writer was refused: %q", state)
	}
}

func TestTefwayProviderInstanceIsOperatorAssignedAndExclusive(t *testing.T) {
	h := newTfHarness(t)
	var taken string
	h.e.Scalar(`SELECT provider_instance FROM whatsapp_connections WHERE id = $1`, &taken, h.conn.ID)
	// A taken instance, an unknown one and a URL in its place are all refused.
	for _, inst := range []string{taken, "nope", "https://evil.example"} {
		code := h.e.Do("POST", "/v1/whatsapp/tefway/connections", h.ws.Admin.As(h.ws), map[string]any{"instance": inst}).Status
		if code != http.StatusUnprocessableEntity && code != http.StatusBadRequest {
			t.Fatalf("instance %q: %d, want a refusal", inst, code)
		}
	}
	// An instance reserved to other workspaces is invisible and unassignable here.
	other := uuid.NewString()
	h.e.D.Cfg.TefwayWhatsAppInstances = []config.TefwayInstance{{ID: "reserved", URL: "http://x", AdminToken: "x", Workspaces: []string{other}}}
	h.s.SetTefwayClient(h.s.TestClient(taken), taken, "reserved")
	if got := h.e.Do("POST", "/v1/whatsapp/tefway/connections", h.ws.Admin.As(h.ws), map[string]any{"instance": "reserved"}).Status; got != http.StatusUnprocessableEntity {
		t.Fatalf("a reserved instance was assignable: %d", got)
	}
	var pv struct {
		Instances []string `json:"tefway_instances"`
	}
	h.e.Do("GET", "/v1/whatsapp/providers", h.ws.Admin.As(h.ws), nil).Want(t, 200).JSON(t, &pv)
	for _, id := range pv.Instances {
		if id == "reserved" || id == taken {
			t.Fatalf("offered %q", id)
		}
	}
}

func TestTefwayConnectWithNoInstanceNamedTakesAFreeOneWhenSeveralAreConfigured(t *testing.T) {
	h := newTfHarness(t) // several free instances, no "default": the UI never names one
	var c whatsapp.ConnectionView
	h.e.Do("POST", "/v1/whatsapp/tefway/connections", h.ws.Admin.As(h.ws), map[string]any{"name": "No instance named"}).Want(t, 201).JSON(t, &c)
	var inst string
	h.e.Scalar(`SELECT provider_instance FROM whatsapp_connections WHERE id = $1`, &inst, c.ID)
	if inst == "" || inst == "default" {
		t.Fatalf("instance %q", inst)
	}
	var pv whatsapp.ProvidersView
	h.e.Do("GET", "/v1/whatsapp/providers", h.ws.Admin.As(h.ws), nil).Want(t, 200).JSON(t, &pv)
	if !pv.Tefway {
		t.Fatal("the provider reads as off while connections hold every free instance")
	}
}
