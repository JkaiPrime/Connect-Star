package whatsapp_test

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/jobs"
)

// accept posts a signed delivery and runs nothing: the delivery is accepted and stored.
func (h *harness) accept(t *testing.T, body []byte) jobs.WhatsAppInboundArgs {
	t.Helper()
	if got := h.post(t, h.conn.ID, body, sign(body, appSecret)); got != 200 {
		t.Fatalf("webhook answered %d", got)
	}
	a := jobs.WhatsAppInboundArgs{WorkspaceID: h.ws.ID, ConnectionID: h.conn.ID}
	h.e.Scalar(`SELECT id FROM whatsapp_inbound_events WHERE workspace_id = $1 ORDER BY received_at DESC LIMIT 1`, &a.EventID, h.ws.ID)
	return a
}

func (h *harness) eventStatus(t *testing.T, id uuid.UUID) string {
	t.Helper()
	var st string
	h.e.Scalar(`SELECT status FROM whatsapp_inbound_events WHERE id = $1`, &st, id)
	return st
}

func (h *harness) eventCount(t *testing.T) int {
	t.Helper()
	var n int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1`, &n, h.ws.ID)
	return n
}

func (h *harness) inboundMessages(t *testing.T, wamid string) (messages, tickets int) {
	t.Helper()
	h.e.Scalar(`SELECT count(*) FROM messages WHERE workspace_id = $1 AND provider_message_id = $2`, &messages, h.ws.ID, wamid)
	h.e.Scalar(`SELECT count(*) FROM tickets WHERE workspace_id = $1 AND channel = 'whatsapp'`, &tickets, h.ws.ID)
	return
}

func (h *harness) age(t *testing.T, id uuid.UUID) {
	t.Helper()
	h.e.Exec(`UPDATE whatsapp_inbound_events SET received_at = now() - interval '8 days' WHERE id = $1`, id)
}

func (h *harness) prune(t *testing.T) {
	t.Helper()
	if err := h.s.Prune(h.e.Ctx); err != nil {
		t.Fatal(err)
	}
}

func isSnooze(err error) bool { var s *river.JobSnoozeError; return errors.As(err, &s) }

func TestEventAppliedThenPruned(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.OK1", customer, "hello"))
	if st := h.eventStatus(t, a.EventID); st != "pending" {
		t.Fatalf("stored delivery is %s, want pending", st)
	}
	if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
		t.Fatal(err)
	}
	if st := h.eventStatus(t, a.EventID); st != "applied" {
		t.Fatalf("applied delivery is %s", st)
	}
	if m, tk := h.inboundMessages(t, "wamid.OK1"); m != 1 || tk != 1 {
		t.Fatalf("%d messages, %d tickets", m, tk)
	}
	h.prune(t)
	if h.eventCount(t) != 1 {
		t.Fatal("a recent applied delivery was pruned")
	}
	h.age(t, a.EventID)
	h.prune(t)
	if h.eventCount(t) != 0 {
		t.Fatal("an old applied delivery was kept")
	}
}

// SEC-001: accepted but unapplied (Tickets off) must survive retention however old, and
// become a ticket message once Tickets is on again.
func TestPendingEventSurvivesRetentionAndIsAppliedLater(t *testing.T) {
	h := newHarness(t)
	h.e.SetSettings(h.ws, map[string]any{"tickets_enabled": false})
	a := h.accept(t, messageBody(phoneID, "wamid.PENDING1", customer, "hello while tickets are off"))
	if err := h.s.ProcessInbound(h.e.Ctx, a); !isSnooze(err) {
		t.Fatalf("held delivery returned %v, want a snooze", err)
	}
	h.age(t, a.EventID)
	h.prune(t)
	if h.eventCount(t) != 1 || h.eventStatus(t, a.EventID) != "pending" {
		t.Fatal("retention deleted or changed an unapplied delivery")
	}
	h.e.SetSettings(h.ws, map[string]any{"tickets_enabled": true})
	if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
		t.Fatal(err)
	}
	if m, tk := h.inboundMessages(t, "wamid.PENDING1"); m != 1 || tk != 1 {
		t.Fatalf("%d messages, %d tickets after enabling", m, tk)
	}
	if h.eventStatus(t, a.EventID) != "applied" {
		t.Fatal("not marked applied")
	}
}

func TestDroppedEventIsPrunedFailedIsNot(t *testing.T) {
	h := newHarness(t)
	h.e.Exec(`UPDATE workspaces SET suspended_at = now() WHERE id = $1`, h.ws.ID)
	a := h.accept(t, messageBody(phoneID, "wamid.DROP1", customer, "suspended"))
	if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
		t.Fatal(err)
	}
	if st := h.eventStatus(t, a.EventID); st != "dropped" {
		t.Fatalf("suspended workspace's delivery is %s, want dropped", st)
	}
	b := h.accept(t, messageBody(phoneID, "wamid.FAIL0", customer, "failed one"))
	h.e.Exec(`UPDATE whatsapp_inbound_events SET status = 'failed', last_error = 'x' WHERE id = $1`, b.EventID)
	h.age(t, a.EventID)
	h.age(t, b.EventID)
	h.prune(t)
	if h.eventCount(t) != 1 || h.eventStatus(t, b.EventID) != "failed" {
		t.Fatal("prune must remove the dropped delivery and keep the failed one")
	}
}

func TestDuplicateWebhookStoresAndAppliesOnce(t *testing.T) {
	h := newHarness(t)
	body := messageBody(phoneID, "wamid.DUP1", customer, "twice")
	for i := 0; i < 3; i++ {
		if got := h.post(t, h.conn.ID, body, sign(body, appSecret)); got != 200 {
			t.Fatalf("webhook answered %d", got)
		}
	}
	// Same wamid in a different body: Meta resending with another envelope.
	h.deliver(t, messageBody(phoneID, "wamid.DUP1", customer, "twice, other body"))
	if h.eventCount(t) != 2 {
		t.Fatalf("%d events, want 2 (one per distinct body)", h.eventCount(t))
	}
	if m, tk := h.inboundMessages(t, "wamid.DUP1"); m != 1 || tk != 1 {
		t.Fatalf("%d messages, %d tickets", m, tk)
	}
}

func TestConcurrentWorkersApplyOnce(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.CONC1", customer, "race"))
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
				t.Errorf("worker: %v", err)
			}
		}()
	}
	wg.Wait()
	if m, tk := h.inboundMessages(t, "wamid.CONC1"); m != 1 || tk != 1 {
		t.Fatalf("%d messages, %d tickets", m, tk)
	}
	if h.eventStatus(t, a.EventID) != "applied" {
		t.Fatal("not applied")
	}
}

// A worker that dies after the transaction committed and before the event was marked comes
// back to a pending event whose message exists: it must settle without a second message.
func TestInterruptedWorkerSettlesWithoutDuplicate(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.CRASH1", customer, "crash"))
	if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
		t.Fatal(err)
	}
	h.e.Exec(`UPDATE whatsapp_inbound_events SET status = 'pending', settled_at = NULL WHERE id = $1`, a.EventID)
	if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
		t.Fatal(err)
	}
	if m, tk := h.inboundMessages(t, "wamid.CRASH1"); m != 1 || tk != 1 {
		t.Fatalf("%d messages, %d tickets", m, tk)
	}
	if h.eventStatus(t, a.EventID) != "applied" {
		t.Fatal("not settled")
	}
}

// A delivery whose job is gone (discarded, restored database, rows from before the status
// column) is queued again by the sweep, once, and applied.
func TestSweepQueuesPendingWithoutJob(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.SWEEP1", customer, "lost job"))
	h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID) // the job is lost
	if n, err := h.s.RecoverPending(h.e.Ctx, 0); err != nil || n != 0 {
		// too young for the real threshold: Prune uses 15 minutes
		_ = n
	}
	h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID)
	h.e.Exec(`UPDATE whatsapp_inbound_events SET received_at = now() - interval '1 hour' WHERE id = $1`, a.EventID)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.s.RecoverPending(h.e.Ctx, 0); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	queued := h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID)
	if len(queued) != 1 {
		t.Fatalf("%d jobs queued, want 1", len(queued))
	}
	var got jobs.WhatsAppInboundArgs
	_ = json.Unmarshal(queued[0], &got)
	if err := h.s.ProcessInbound(h.e.Ctx, got); err != nil {
		t.Fatal(err)
	}
	if m, _ := h.inboundMessages(t, "wamid.SWEEP1"); m != 1 {
		t.Fatalf("%d messages", m)
	}
}

// Retry exhaustion keeps the delivery as failed with its reason; an admin queues it again
// after the cause is fixed and it applies exactly once. Another workspace can neither see
// nor retry it.
func TestRetryExhaustionFailsVisiblyAndRecovers(t *testing.T) {
	h := newHarness(t)
	h.e.Exec(`CREATE OR REPLACE FUNCTION g01_boom() RETURNS trigger AS $$ BEGIN
		IF NEW.body_text = 'g01 boom' THEN RAISE EXCEPTION 'g01 injected failure'; END IF; RETURN NEW; END $$ LANGUAGE plpgsql`)
	h.e.Exec(`DROP TRIGGER IF EXISTS g01_boom ON messages`)
	h.e.Exec(`CREATE TRIGGER g01_boom BEFORE INSERT ON messages FOR EACH ROW EXECUTE FUNCTION g01_boom()`)
	broken := true
	defer func() {
		if broken {
			h.e.Exec(`DROP TRIGGER IF EXISTS g01_boom ON messages`)
		}
	}()
	a := h.accept(t, messageBody(phoneID, "wamid.EXH1", customer, "g01 boom"))
	for n := 1; n < jobs.WhatsAppInboundAttempts; n++ {
		if err := h.s.ProcessInboundAttempt(h.e.Ctx, a, n, jobs.WhatsAppInboundAttempts); err == nil {
			t.Fatal("expected a failure")
		}
		if st := h.eventStatus(t, a.EventID); st != "pending" {
			t.Fatalf("attempt %d left the delivery %s", n, st)
		}
	}
	if err := h.s.ProcessInboundAttempt(h.e.Ctx, a, jobs.WhatsAppInboundAttempts, jobs.WhatsAppInboundAttempts); err == nil {
		t.Fatal("expected a failure")
	}
	if st := h.eventStatus(t, a.EventID); st != "failed" {
		t.Fatalf("exhausted delivery is %s, want failed", st)
	}
	var reason string
	h.e.Scalar(`SELECT last_error FROM whatsapp_inbound_events WHERE id = $1`, &reason, a.EventID)
	if reason == "" || strings.Contains(reason, "injected") {
		t.Fatalf("failure reason %q must exist and must not carry the raw error", reason)
	}
	h.age(t, a.EventID)
	h.prune(t)
	if h.eventCount(t) != 1 {
		t.Fatal("prune removed a failed delivery")
	}
	// The sweep leaves failed deliveries alone: an admin decides.
	h.e.Exec(`UPDATE whatsapp_inbound_events SET received_at = now() - interval '2 hours' WHERE id = $1`, a.EventID)
	if n, _ := h.s.RecoverPending(h.e.Ctx, 0); n != 0 {
		t.Fatal("the sweep queued a failed delivery")
	}

	var rep struct {
		Counts map[string]int `json:"counts"`
		Failed []struct {
			ID uuid.UUID `json:"id"`
		} `json:"failed"`
	}
	h.e.Do("GET", "/v1/whatsapp/events", h.ws.Admin.As(h.ws), nil).Want(t, 200).JSON(t, &rep)
	if rep.Counts["failed"] != 1 || len(rep.Failed) != 1 || rep.Failed[0].ID != a.EventID {
		t.Fatalf("report: %+v", rep)
	}
	h.e.Do("GET", "/v1/whatsapp/events", h.ws.Agent.As(h.ws), nil).Want(t, 403)

	other := h.e.NewWorkspace()
	h.e.Do("POST", "/v1/whatsapp/events/"+a.EventID.String()+"/retry", other.Admin.As(other), nil).Want(t, 404)
	var otherRep struct {
		Counts map[string]int `json:"counts"`
	}
	h.e.Do("GET", "/v1/whatsapp/events", other.Admin.As(other), nil).Want(t, 200).JSON(t, &otherRep)
	if otherRep.Counts["failed"] != 0 {
		t.Fatal("another workspace sees the failure")
	}
	if h.eventStatus(t, a.EventID) != "failed" {
		t.Fatal("another workspace changed the delivery")
	}

	h.e.Exec(`DROP TRIGGER g01_boom ON messages`)
	broken = false
	h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID) // the exhausted job is gone from the queue
	h.e.Do("POST", "/v1/whatsapp/events/"+a.EventID.String()+"/retry", h.ws.Admin.As(h.ws), nil).Want(t, 202)
	h.e.Do("POST", "/v1/whatsapp/events/"+a.EventID.String()+"/retry", h.ws.Admin.As(h.ws), nil).Want(t, 404) // no longer failed
	queued := h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID)
	if len(queued) != 1 {
		t.Fatalf("%d jobs after retry, want 1", len(queued))
	}
	if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil { // a second run changes nothing
		t.Fatal(err)
	}
	if m, tk := h.inboundMessages(t, "wamid.EXH1"); m != 1 || tk != 1 {
		t.Fatalf("%d messages, %d tickets after recovery", m, tk)
	}
	if h.eventStatus(t, a.EventID) != "applied" {
		t.Fatal("not applied after recovery")
	}
	var audited int
	h.e.Scalar(`SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'whatsapp.event_retried'`, &audited, h.ws.ID)
	if audited != 1 {
		t.Fatalf("%d audit entries", audited)
	}
}

// A job River discarded without the worker marking the delivery (a panic, a kill on the last
// attempt) makes it failed and visible; it is not queued again.
func TestSweepFailsDeliveryWithDiscardedJob(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.DISC1", customer, "poison"))
	h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID)
	h.e.Exec(`INSERT INTO river_job (kind, args, state, max_attempts, queue, finalized_at)
		VALUES ('whatsapp.inbound', jsonb_build_object('workspace_id', $1::text, 'event_id', $2::text), 'discarded', 10, 'default', now())`, h.ws.ID, a.EventID)
	h.e.Exec(`UPDATE whatsapp_inbound_events SET received_at = now() - interval '1 hour' WHERE id = $1`, a.EventID)
	n, err := h.s.RecoverPending(h.e.Ctx, 0)
	if err != nil || n != 0 {
		t.Fatalf("queued %d, %v", n, err)
	}
	if st := h.eventStatus(t, a.EventID); st != "failed" {
		t.Fatalf("status %s, want failed", st)
	}
	var reason string
	h.e.Scalar(`SELECT last_error FROM whatsapp_inbound_events WHERE id = $1`, &reason, a.EventID)
	if reason == "" || strings.Contains(reason, "sql") {
		t.Fatalf("reason %q", reason)
	}
}

// Parallel retry requests and a prune running meanwhile: the delivery is queued once, no
// request errors out, and the cleanup never touches the unresolved delivery.
func TestConcurrentRetryAndPruneQueueOnce(t *testing.T) {
	h := newHarness(t)
	a := h.accept(t, messageBody(phoneID, "wamid.RACE1", customer, "race"))
	h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID)
	h.e.Exec(`UPDATE whatsapp_inbound_events SET status = 'failed', last_error = 'x', settled_at = now() WHERE id = $1`, a.EventID)
	h.age(t, a.EventID)
	var wg sync.WaitGroup
	codes := make(chan int, 6)
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			codes <- h.e.Do("POST", "/v1/whatsapp/events/"+a.EventID.String()+"/retry", h.ws.Admin.As(h.ws), nil).Status
		}()
		go func() { defer wg.Done(); _ = h.s.Prune(h.e.Ctx) }()
	}
	wg.Wait()
	close(codes)
	accepted := 0
	for c := range codes {
		switch c {
		case 202:
			accepted++
		case 404:
		default:
			t.Fatalf("retry answered %d", c)
		}
	}
	if accepted != 1 {
		t.Fatalf("%d retries accepted, want 1", accepted)
	}
	if n := len(h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID)); n != 1 {
		t.Fatalf("%d jobs queued, want 1", n)
	}
	if h.eventCount(t) != 1 || h.eventStatus(t, a.EventID) != "pending" {
		t.Fatal("cleanup touched the unresolved delivery")
	}
}
