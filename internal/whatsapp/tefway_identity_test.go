package whatsapp_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/useopendesk/opendesk/internal/jobs"
	"github.com/useopendesk/opendesk/internal/whatsapp"
)

const (
	lidA   = "123456789012345@lid"
	lidB   = "998877665544332@lid"
	phoneB = "5511999990002"
)

// lidMsg is a message from a LID chat, optionally with the phone WhatsApp supplied (SenderAlt).
func lidMsg(lid, id, text, altPhone, push string) map[string]any {
	e := msgEvent(lid, id, text, time.Now())
	e["Info"].(map[string]any)["PushName"] = push
	if altPhone != "" {
		e["Info"].(map[string]any)["SenderAlt"] = altPhone + "@s.whatsapp.net"
	}
	return e
}

func (h *tfHarness) lidIn(t *testing.T, e map[string]any) {
	t.Helper()
	if got := h.hook(t, envelope("Message", h.sess.id, e)); got != 200 {
		t.Fatalf("hook %d", got)
	}
	h.drain(t)
}

func (h *tfHarness) count(sql string, args ...any) int {
	var n int
	h.e.Scalar(sql, &n, args...)
	return n
}

func (h *tfHarness) failedEvents() int {
	return h.count(`SELECT count(*) FROM whatsapp_inbound_events WHERE workspace_id = $1 AND status = 'failed'`, h.ws.ID)
}

func TestTefwayLIDOnlySenderIsAProvisionalCustomerAndRepliesGoToTheLID(t *testing.T) {
	h := newTfHarness(t)
	h.lidIn(t, lidMsg(lidA, "L1", "hello from a hidden number", "", "Bia"))
	if h.failedEvents() != 0 {
		t.Fatal("a LID-only message must be applied, not failed")
	}
	var tid uuid.UUID
	var phone string
	h.e.Scalar(`SELECT wt.ticket_id FROM whatsapp_tickets wt WHERE wt.workspace_id = $1 AND wt.wa_id = $2`, &tid, h.ws.ID, lidA)
	h.e.Scalar(`SELECT c.phone FROM tickets t JOIN contacts c ON c.id = t.contact_id WHERE t.id = $1`, &phone, tid)
	if phone != "" {
		t.Fatalf("a phone was derived from the LID: %q", phone)
	}
	h.reply(t, tid, "answer")
	h.drain(t)
	if got := h.f.firstSend()["Phone"]; got != lidA {
		t.Fatalf("reply destination %v, want the LID the customer wrote from", got)
	}
	if n := h.count(`SELECT count(*) FROM whatsapp_identity_links WHERE workspace_id = $1`, h.ws.ID); n != 0 {
		t.Fatalf("a link exists without evidence: %d", n)
	}
}

func TestTefwayDelayedSenderAltLinksTheLIDWithoutLosingHistory(t *testing.T) {
	h := newTfHarness(t)
	h.lidIn(t, lidMsg(lidA, "D1", "first, no phone known", "", "Bia"))
	var tid uuid.UUID
	h.e.Scalar(`SELECT ticket_id FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, &tid, h.ws.ID, lidA)
	contacts := h.count(`SELECT count(*) FROM contacts WHERE workspace_id = $1`, h.ws.ID)
	// WhatsApp later supplies the phone: the conversation is that phone's, in the same ticket.
	h.lidIn(t, lidMsg(lidA, "D2", "second, phone supplied", tfPhone, "Bia"))
	var same uuid.UUID
	h.e.Scalar(`SELECT ticket_id FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, &same, h.ws.ID, tfPhone)
	if same != tid {
		t.Fatalf("ticket %s became %s: history was not kept in one conversation", tid, same)
	}
	if n := h.count(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, tid); n != 2 {
		t.Fatalf("%d inbound messages on the ticket, want 2", n)
	}
	if n := h.count(`SELECT count(*) FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, h.ws.ID, lidA); n != 0 {
		t.Fatal("the ticket still points at the LID")
	}
	// The provisional contact became the phone's contact: one contact, with the phone.
	if n := h.count(`SELECT count(*) FROM contacts WHERE workspace_id = $1 AND phone = $2`, h.ws.ID, tfPhone); n != 1 {
		t.Fatalf("%d contacts with the phone", n)
	}
	_ = contacts
	// Idempotent: the same evidence again changes nothing (duplicate association).
	h.lidIn(t, lidMsg(lidA, "D3", "third", tfPhone, "Bia"))
	if n := h.count(`SELECT count(*) FROM whatsapp_identity_links WHERE workspace_id = $1`, h.ws.ID); n != 1 {
		t.Fatalf("%d links after duplicate evidence", n)
	}
	// A later message with no phone still resolves through the link.
	h.lidIn(t, lidMsg(lidA, "D4", "fourth, no alt", "", "Bia"))
	if n := h.count(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, tid); n != 4 {
		t.Fatalf("%d inbound messages after the link, want 4", n)
	}
	// Replies go to the phone now.
	h.reply(t, tid, "reply")
	h.drain(t)
	if got := h.f.firstSend()["Phone"]; got != tfPhone {
		t.Fatalf("reply destination %v, want the linked phone", got)
	}
}

func TestTefwayConflictingEvidenceMergesNothing(t *testing.T) {
	h := newTfHarness(t)
	h.lidIn(t, lidMsg(lidA, "C1", "one", tfPhone, "Bia"))
	h.lidIn(t, lidMsg(lidA, "C2", "two, a different phone", phoneB, "Bia"))
	var phone, state, conflict string
	h.e.Scalar(`SELECT phone FROM whatsapp_identity_links WHERE workspace_id = $1 AND lid = $2`, &phone, h.ws.ID, lidA)
	h.e.Scalar(`SELECT state FROM whatsapp_identity_links WHERE workspace_id = $1 AND lid = $2`, &state, h.ws.ID, lidA)
	h.e.Scalar(`SELECT conflict_phone FROM whatsapp_identity_links WHERE workspace_id = $1 AND lid = $2`, &conflict, h.ws.ID, lidA)
	if phone != tfPhone || state != "conflict" || conflict != phoneB {
		t.Fatalf("link %q %q %q", phone, state, conflict)
	}
	if n := h.count(`SELECT count(*) FROM contacts WHERE workspace_id = $1 AND phone = $2`, h.ws.ID, phoneB); n != 0 {
		t.Fatal("the conflicting phone was adopted")
	}
	if h.failedEvents() != 0 {
		t.Fatal("a conflict must not lose the message")
	}
	// The message is kept, under the LID's own conversation.
	if n := h.count(`SELECT count(*) FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, h.ws.ID, lidA); n != 1 {
		t.Fatalf("%d LID conversations", n)
	}
}

func TestTefwayEqualNamesNeverMergeCustomers(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "N1", "from the phone contact") // push name "Ana Souza"
	before := h.count(`SELECT count(*) FROM contacts WHERE workspace_id = $1`, h.ws.ID)
	h.lidIn(t, lidMsg(lidB, "N2", "same display name, hidden number", "", "Ana Souza"))
	if after := h.count(`SELECT count(*) FROM contacts WHERE workspace_id = $1`, h.ws.ID); after != before+1 {
		t.Fatalf("contacts %d -> %d: the LID must be its own customer", before, after)
	}
	if n := h.count(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, h.ticket(t)); n != 1 {
		t.Fatalf("the phone contact's ticket has %d messages, want its own 1", n)
	}
}

func TestTefwayLIDIdentitiesAreScopedByWorkspaceAndSession(t *testing.T) {
	h := newTfHarness(t)
	h.lidIn(t, lidMsg(lidA, "S1", "linked here", tfPhone, "Bia"))
	// Another session of the same workspace has not learned the link.
	c2 := h.connect(t)
	s2 := h.f.byID[h.sessionID(t, c2.ID)]
	body := envelope("Message", s2.id, lidMsg(lidA, "S2", "other session", "", "Bia"))
	if got := h.post(t, c2.ID, tfHook, body, tfSign(body, s2.secret)); got != 200 {
		t.Fatal(got)
	}
	h.drain(t)
	if n := h.count(`SELECT count(*) FROM whatsapp_tickets WHERE workspace_id = $1 AND phone_number_id = $2 AND wa_id = $3`, h.ws.ID, "tw:"+s2.id, lidA); n != 1 {
		t.Fatalf("the other session did not keep the LID as its own conversation (%d)", n)
	}
	// Another workspace, with its own session, receives the same LID without the phone: it stays the
	// LID's own customer there and never resolves to the phone workspace one learned.
	ws2 := h.e.NewWorkspace()
	var pv whatsapp.ProvidersView
	h.e.Do("GET", "/v1/whatsapp/providers", ws2.Admin.As(ws2), nil).Want(t, 200).JSON(t, &pv)
	var c3 whatsapp.ConnectionView
	h.e.Do("POST", "/v1/whatsapp/tefway/connections", ws2.Admin.As(ws2), map[string]any{"name": "Other", "instance": pv.TefwayInstances[0]}).Want(t, 201).JSON(t, &c3)
	s3 := h.f.byID[h.sessionID(t, c3.ID)]
	body3 := envelope("Message", s3.id, lidMsg(lidA, "S3", "other workspace", "", "Bia"))
	if got := h.post(t, c3.ID, tfHook, body3, tfSign(body3, s3.secret)); got != 200 {
		t.Fatal(got)
	}
	for _, raw := range h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), ws2.ID) {
		var a jobs.WhatsAppInboundArgs
		_ = json.Unmarshal(raw, &a)
		if err := h.s.ProcessInbound(h.e.Ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if n := h.count(`SELECT count(*) FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, ws2.ID, lidA); n != 1 {
		t.Fatalf("the other workspace did not keep the LID as its own conversation (%d)", n)
	}
	if n := h.count(`SELECT count(*) FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, ws2.ID, tfPhone); n != 0 {
		t.Fatal("a LID resolved to another workspace's phone")
	}
	if n := h.count(`SELECT count(*) FROM whatsapp_identity_links WHERE workspace_id = $1`, ws2.ID); n != 0 {
		t.Fatal("links leaked across workspaces")
	}
}

func TestTefwayConcurrentLIDMessagesShareOneCustomerAndTicket(t *testing.T) {
	h := newTfHarness(t)
	for i := 0; i < 8; i++ {
		e := lidMsg(lidA, "K"+itoa(i), "burst "+itoa(i), "", "Bia")
		if got := h.hook(t, envelope("Message", h.sess.id, e)); got != 200 {
			t.Fatal(got)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for _, raw := range h.e.Jobs(jobs.WhatsAppInboundArgs{}.Kind(), h.ws.ID) {
		var a jobs.WhatsAppInboundArgs
		_ = json.Unmarshal(raw, &a)
		wg.Add(1)
		go func() { defer wg.Done(); errs <- h.s.ProcessInbound(h.e.Ctx, a) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent apply: %v", err)
		}
	}
	h.drain(t)
	if n := h.count(`SELECT count(*) FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, h.ws.ID, lidA); n != 1 {
		t.Fatalf("%d tickets for one LID", n)
	}
	if n := h.count(`SELECT count(*) FROM whatsapp_contacts WHERE workspace_id = $1 AND wa_id = $2`, h.ws.ID, lidA); n != 1 {
		t.Fatal("more than one contact row for one LID")
	}
	if n := h.count(`SELECT count(*) FROM messages WHERE workspace_id = $1 AND direction = 'inbound'`, h.ws.ID); n != 8 {
		t.Fatalf("%d messages, want 8", n)
	}
}

func TestTefwayEventsFailedByTheOldAdapterRecoverOnRetry(t *testing.T) {
	h := newTfHarness(t)
	// What the previous adapter stored for an unlinked LID: failed, never queued.
	payload := `{"object":"whatsapp_business_account","entry":[{"id":"` + h.sess.id + `","changes":[{"field":"messages","value":{"messaging_product":"whatsapp","metadata":{"phone_number_id":"tw:` + h.sess.id + `"},"messages":[{"from":"` + lidA + `","id":"OLD1","timestamp":"` + itoa(int(time.Now().Unix())) + `","type":"text","text":{"body":"stuck"}}]}}]}]}`
	evID := uuid.New()
	h.e.Exec(`INSERT INTO whatsapp_inbound_events (id, workspace_id, connection_id, external_event_id, payload, status, last_error)
		VALUES ($1,$2,$3,'old-1',$4::jsonb,'failed','unlinked')`, evID, h.ws.ID, h.conn.ID, payload)
	h.e.Do("POST", "/v1/whatsapp/events/"+evID.String()+"/retry", h.ws.Admin.As(h.ws), nil).Want(t, 202)
	h.drain(t)
	var status string
	h.e.Scalar(`SELECT status FROM whatsapp_inbound_events WHERE id = $1`, &status, evID)
	if status != "applied" {
		t.Fatalf("recovered event is %q", status)
	}
	if n := h.count(`SELECT count(*) FROM messages WHERE workspace_id = $1 AND body_text = 'stuck'`, h.ws.ID); n != 1 {
		t.Fatalf("%d messages", n)
	}
}

func TestTefwayRefusedFoldLeavesBothCustomersAndNoLink(t *testing.T) {
	h := newTfHarness(t)
	h.lidIn(t, lidMsg(lidA, "R1", "before the block", "", "Bia"))
	// An agent blocked the LID's customer; the phone's contact is not blocked: the contacts' rules refuse that fold.
	h.e.Exec(`UPDATE contacts SET blocked = true WHERE id = (SELECT contact_id FROM whatsapp_contacts WHERE workspace_id = $1 AND wa_id = $2)`, h.ws.ID, lidA)
	h.lidIn(t, lidMsg(lidA, "R2", "the phone arrives", tfPhone, "Bia"))
	if n := h.count(`SELECT count(*) FROM whatsapp_identity_links WHERE workspace_id = $1`, h.ws.ID); n != 0 {
		t.Fatalf("a refused fold left %d links", n)
	}
	if n := h.count(`SELECT count(*) FROM contacts WHERE workspace_id = $1 AND phone <> ''`, h.ws.ID); n != 0 {
		t.Fatalf("%d phone contacts were left behind by the refused fold", n)
	}
	if n := h.count(`SELECT count(*) FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, h.ws.ID, lidA); n != 1 {
		t.Fatalf("the LID's conversation changed (%d)", n)
	}
	if h.failedEvents() != 0 {
		t.Fatal("a refused fold must not fail the delivery")
	}
}
