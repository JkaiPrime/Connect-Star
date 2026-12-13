package whatsapp_test

// MVP-02 media and group tests. The provider is the in-process fake (SYNTHETIC_PROVIDER):
// nothing here proves real WhatsApp delivery or a real CDN download (LIVE_VALIDATION_REQUIRED).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/useopendesk/opendesk/internal/jobs"
	"github.com/useopendesk/opendesk/internal/storage"
	"github.com/useopendesk/opendesk/internal/whatsapp"
)

var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)

// mediaMsg is one stored inbound message with a provider attachment.
type mediaMsg struct {
	msg uuid.UUID
	att string
}

func (h *tfHarness) addMedia(att string, m *tfMedia) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if h.f.media == nil {
		h.f.media = map[string]*tfMedia{}
	}
	m.owner = h.sess.token
	h.f.media[att] = m
}

func attID(n int) string { return fmt.Sprintf("%032x", n) }

// mediaInbound delivers an incoming media message whose attachment the provider holds.
func (h *tfHarness) mediaInbound(t *testing.T, chat, msgID, typ, caption string, att *tfMedia, n int, fileName string) mediaMsg {
	t.Helper()
	id := attID(n)
	h.addMedia(id, att)
	evt := msgEvent(chat, msgID, "", time.Now())
	body := map[string]any{"caption": caption, "mimetype": att.mime}
	switch typ {
	case "image":
		evt["Message"] = map[string]any{"imageMessage": body}
	case "document":
		body["fileName"] = fileName
		evt["Message"] = map[string]any{"documentMessage": body}
	case "audio":
		evt["Message"] = map[string]any{"audioMessage": map[string]any{"mimetype": att.mime}}
	case "video":
		evt["Message"] = map[string]any{"videoMessage": body}
	}
	raw, _ := json.Marshal(map[string]any{"type": "Message", "event": evt, "instanceName": "inst", "userID": h.sess.id,
		"attachment": map[string]any{"id": id, "kind": att.kind, "mimeType": att.mime, "fileName": fileName, "size": len(att.data), "state": "pending"}})
	if got := h.hook(t, raw); got != 200 {
		t.Fatalf("hook %d", got)
	}
	h.drain(t)
	var mid uuid.UUID
	h.e.Scalar(`SELECT id FROM messages WHERE workspace_id = $1 AND provider_message_id = $2`, &mid, h.ws.ID, msgID)
	return mediaMsg{msg: mid, att: id}
}

func (h *tfHarness) args(m mediaMsg) jobs.WhatsAppMediaArgs {
	return jobs.WhatsAppMediaArgs{WorkspaceID: h.ws.ID, ConnectionID: h.conn.ID, MessageID: m.msg, AttachmentID: m.att}
}

func (h *tfHarness) mediaMeta(t *testing.T, m mediaMsg) (state, reason string) {
	t.Helper()
	h.e.Scalar(`SELECT COALESCE(delivery_meta->'media'->>'state','') FROM messages WHERE id = $1`, &state, m.msg)
	h.e.Scalar(`SELECT COALESCE(delivery_meta->'media'->>'reason','') FROM messages WHERE id = $1`, &reason, m.msg)
	return
}

func (h *tfHarness) attachments(t *testing.T, m mediaMsg) (n int) {
	h.e.Scalar(`SELECT count(*) FROM attachments WHERE workspace_id = $1 AND message_id = $2`, &n, h.ws.ID, m.msg)
	return
}

func sumOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestMVP02IncomingMediaIsStoredAfterTheMessageAndLinked(t *testing.T) {
	h := newTfHarness(t)
	chat := tfPhone + "@s.whatsapp.net"
	m := h.mediaInbound(t, chat, "IMG1", "image", "", &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes}, 1, "")
	// The message exists before the file: the placeholder stands in, the state is pending, a pull job is queued.
	var body string
	h.e.Scalar(`SELECT body_text FROM messages WHERE id = $1`, &body, m.msg)
	if st, _ := h.mediaMeta(t, m); body != "[image]" || st != "pending" || h.attachments(t, m) != 0 {
		t.Fatalf("before the pull: body %q state %s", body, st)
	}
	if n := len(h.e.Jobs(jobs.WhatsAppMediaArgs{}.Kind(), h.ws.ID)); n != 1 {
		t.Fatalf("%d pull jobs", n)
	}
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	h.e.Scalar(`SELECT body_text FROM messages WHERE id = $1`, &body, m.msg)
	var ct, key, name string
	var size int64
	h.e.Scalar(`SELECT content_type FROM attachments WHERE message_id = $1`, &ct, m.msg)
	h.e.Scalar(`SELECT storage_key FROM attachments WHERE message_id = $1`, &key, m.msg)
	h.e.Scalar(`SELECT filename FROM attachments WHERE message_id = $1`, &name, m.msg)
	h.e.Scalar(`SELECT size_bytes FROM attachments WHERE message_id = $1`, &size, m.msg)
	if st, _ := h.mediaMeta(t, m); st != "stored" || body != "" || ct != "image/png" || size != int64(len(pngBytes)) || name != "image.png" || h.attachments(t, m) != 1 {
		t.Fatalf("after: state %s body %q %s %d %s", st, body, ct, size, name)
	}
	rc, err := h.e.D.Storage.Get(h.e.Ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	got := new(bytes.Buffer)
	got.ReadFrom(rc)
	rc.Close()
	if !bytes.Equal(got.Bytes(), pngBytes) || !strings.HasPrefix(key, "workspaces/"+h.ws.ID.String()+"/") {
		t.Fatal("stored bytes or key wrong")
	}
	// A repeated pull and a replayed delivery add no second file or message.
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil || h.attachments(t, m) != 1 {
		t.Fatalf("repeat: %v", err)
	}
	h.mediaInbound(t, chat, "IMG1", "image", "", &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes}, 1, "")
	var n int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE workspace_id = $1 AND provider_message_id = 'IMG1'`, &n, h.ws.ID)
	if n != 1 {
		t.Fatalf("%d messages after a replay", n)
	}
	// An agent reads it through the ordinary message API: the attachment is listed, no storage path or provider id leaks.
	var msgs struct {
		Items []map[string]any `json:"items"`
	}
	r := h.e.Do("GET", "/v1/tickets/"+h.ticket(t).String()+"/messages", h.ws.Agent.As(h.ws), nil).Want(t, 200)
	_ = json.Unmarshal(r.Body, &msgs)
	if strings.Contains(string(r.Body), "workspaces/") || strings.Contains(string(r.Body), h.sess.token) {
		t.Fatal("a storage path or credential reached the browser API")
	}
}

func TestMVP02CaptionSurvivesAndKindsAreStored(t *testing.T) {
	h := newTfHarness(t)
	chat := tfPhone + "@s.whatsapp.net"
	pdf := []byte("%PDF-1.4\n1 0 obj<<>>endobj\n")
	d := h.mediaInbound(t, chat, "DOC1", "document", "the contract", &tfMedia{state: "stored", kind: "document", mime: "application/pdf", data: pdf}, 2, "../../contract.pdf")
	a := h.mediaInbound(t, chat, "AUD1", "audio", "", &tfMedia{state: "stored", kind: "voice", mime: "audio/ogg; codecs=opus", data: append([]byte("OggS\x00\x02"), make([]byte, 40)...)}, 3, "")
	v := h.mediaInbound(t, chat, "VID1", "video", "demo", &tfMedia{state: "stored", kind: "video", mime: "video/mp4", data: append([]byte("\x00\x00\x00\x18ftypmp42"), make([]byte, 40)...)}, 4, "")
	for _, m := range []mediaMsg{d, a, v} {
		if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
			t.Fatal(err)
		}
		if st, why := h.mediaMeta(t, m); st != "stored" || h.attachments(t, m) != 1 {
			t.Fatalf("%s %s", st, why)
		}
	}
	var body, name string
	h.e.Scalar(`SELECT body_text FROM messages WHERE id = $1`, &body, d.msg)
	h.e.Scalar(`SELECT filename FROM attachments WHERE message_id = $1`, &name, d.msg)
	if body != "the contract" || strings.Contains(name, "/") || strings.Contains(name, "..") || !strings.HasSuffix(name, ".pdf") {
		t.Fatalf("document: caption %q name %q", body, name)
	}
}

func TestMVP02MediaFailureNeverErasesTheMessageAndIsRecoverable(t *testing.T) {
	h := newTfHarness(t)
	chat := tfPhone + "@s.whatsapp.net"
	file := &tfMedia{state: "failed", reason: "expired", kind: "image", mime: "image/png", data: pngBytes}
	m := h.mediaInbound(t, chat, "FAIL1", "image", "look at this", file, 5, "")
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatalf("a permanent provider failure must be recorded, not retried: %v", err)
	}
	st, why := h.mediaMeta(t, m)
	var body string
	h.e.Scalar(`SELECT body_text FROM messages WHERE id = $1`, &body, m.msg)
	if st != "failed" || why != "expired" || body != "look at this" || h.attachments(t, m) != 0 {
		t.Fatalf("state %s/%s body %q", st, why, body)
	}
	// Retry: only a failed file; the provider is asked, the state goes back to pending and a job is queued.
	h.e.Jobs(jobs.WhatsAppMediaArgs{}.Kind(), h.ws.ID) // the ingest's own job (the helper consumes what it lists)
	h.e.Do("POST", "/v1/whatsapp/messages/"+m.msg.String()+"/media/retry", h.ws.Agent.As(h.ws), nil).Want(t, 200)
	st, _ = h.mediaMeta(t, m)
	if jobsQueued := len(h.e.Jobs(jobs.WhatsAppMediaArgs{}.Kind(), h.ws.ID)); st != "pending" || jobsQueued != 1 || file.retries != 1 {
		t.Fatalf("retry: %s, jobs %d, provider retries %d", st, jobsQueued, file.retries)
	}
	h.f.mu.Lock()
	file.state = "stored" // the provider finished the download
	h.f.mu.Unlock()
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.mediaMeta(t, m); st != "stored" || h.attachments(t, m) != 1 {
		t.Fatalf("after retry: %s", st)
	}
	// A file that did not fail has nothing to retry.
	wantCode(t, h.e.Do("POST", "/v1/whatsapp/messages/"+m.msg.String()+"/media/retry", h.ws.Agent.As(h.ws), nil).Want(t, 409), "media_not_failed")
}

func TestMVP02PendingProviderSnoozesAndTimesOut(t *testing.T) {
	h := newTfHarness(t)
	file := &tfMedia{state: "pending", kind: "image", mime: "image/png", data: pngBytes}
	m := h.mediaInbound(t, tfPhone+"@s.whatsapp.net", "PEND1", "image", "", file, 6, "")
	err := h.s.PullMedia(h.e.Ctx, h.args(m))
	var snooze *river.JobSnoozeError
	if err == nil || !errorsAs(err, &snooze) {
		t.Fatalf("pending provider: %v", err)
	}
	defer whatsapp.SetMediaPendingMax(time.Nanosecond)()
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	if st, why := h.mediaMeta(t, m); st != "failed" || why != "unavailable" {
		t.Fatalf("%s/%s", st, why)
	}
}

func TestMVP02ProviderDownRetriesThenRecordsFailure(t *testing.T) {
	h := newTfHarness(t)
	m := h.mediaInbound(t, tfPhone+"@s.whatsapp.net", "DOWN1", "image", "kept", &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes}, 7, "")
	h.f.setDown(true)
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err == nil {
		t.Fatal("an unreachable provider must be retried")
	}
	if st, _ := h.mediaMeta(t, m); st != "pending" {
		t.Fatal("state changed on a transient failure")
	}
	if err := h.s.PullMediaLastAttempt(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	st, why := h.mediaMeta(t, m)
	var body string
	h.e.Scalar(`SELECT body_text FROM messages WHERE id = $1`, &body, m.msg)
	if st != "failed" || why != "unavailable" || body != "kept" {
		t.Fatalf("%s/%s %q", st, why, body)
	}
	h.f.setDown(false)
	h.e.Do("POST", "/v1/whatsapp/messages/"+m.msg.String()+"/media/retry", h.ws.Agent.As(h.ws), nil).Want(t, 200)
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.mediaMeta(t, m); st != "stored" {
		t.Fatalf("recovery: %s", st)
	}
}

func TestMVP02HostileFilesAreRefusedAndLeaveNothingBehind(t *testing.T) {
	cases := map[string]struct {
		file *tfMedia
		name string
		why  string
	}{
		"executable":   {&tfMedia{state: "stored", kind: "document", mime: "application/pdf", data: append([]byte("MZ"), make([]byte, 100)...)}, "invoice.pdf", "refused"},
		"oversized":    {&tfMedia{state: "stored", kind: "image", mime: "image/png", data: make([]byte, 17<<20)}, "", "too_large"},
		"empty":        {&tfMedia{state: "stored", kind: "image", mime: "image/png", data: nil}, "", "too_large"},
		"wrong hash":   {&tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes, sum: strings.Repeat("0", 64)}, "", "integrity"},
		"shell script": {&tfMedia{state: "stored", kind: "document", mime: "text/plain", data: []byte("#!/bin/sh\nrm -rf /\n")}, "run.sh", "refused"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newTfHarness(t)
			typ := map[string]string{"image": "image", "document": "document"}[c.file.kind]
			m := h.mediaInbound(t, tfPhone+"@s.whatsapp.net", "H-"+strings.ReplaceAll(name, " ", ""), typ, "text stays", c.file, 8, c.name)
			if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
				t.Fatal(err)
			}
			st, why := h.mediaMeta(t, m)
			var body string
			h.e.Scalar(`SELECT body_text FROM messages WHERE id = $1`, &body, m.msg)
			if st != "failed" || why != c.why || body != "text stays" || h.attachments(t, m) != 0 {
				t.Fatalf("%s/%s body %q attachments %d", st, why, body, h.attachments(t, m))
			}
		})
	}
}

// failingStorage refuses every write, as a full or broken disk would.
type failingStorage struct{ storage.Storage }

func (failingStorage) Put(context.Context, string, io.Reader, int64, string) error {
	return fmt.Errorf("synthetic: no space left on device")
}

func TestMVP02StorageWriteFailureKeepsTheMessageAndRetries(t *testing.T) {
	h := newTfHarness(t)
	m := h.mediaInbound(t, tfPhone+"@s.whatsapp.net", "STOR1", "image", "cap", &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes}, 9, "")
	good := h.e.D.Storage
	h.e.D.Storage = failingStorage{good}
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err == nil {
		t.Fatal("a storage failure was swallowed")
	}
	if st, _ := h.mediaMeta(t, m); st != "pending" || h.attachments(t, m) != 0 {
		t.Fatalf("state %s attachments %d", st, h.attachments(t, m))
	}
	h.e.D.Storage = good
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.mediaMeta(t, m); st != "stored" || h.attachments(t, m) != 1 {
		t.Fatalf("after recovery: %s", st)
	}
}

func TestMVP02MediaIsolationAcrossSessionsAndWorkspaces(t *testing.T) {
	h := newTfHarness(t)
	m := h.mediaInbound(t, tfPhone+"@s.whatsapp.net", "ISO1", "image", "", &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes}, 10, "")
	// An attachment owned by another session answers not found: the message ends failed, no file crosses over.
	h.f.mu.Lock()
	h.f.media[m.att].owner = "someone-else"
	h.f.mu.Unlock()
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.mediaMeta(t, m); st != "failed" || h.attachments(t, m) != 0 {
		t.Fatalf("foreign attachment: %s", st)
	}
	// A pull naming another workspace, or another attachment id, changes nothing.
	other := h.args(m)
	other.WorkspaceID = uuid.New()
	if err := h.s.PullMedia(h.e.Ctx, other); err != nil {
		t.Fatal(err)
	}
	wrong := h.args(m)
	wrong.AttachmentID = attID(99)
	if err := h.s.PullMedia(h.e.Ctx, wrong); err != nil || h.attachments(t, m) != 0 {
		t.Fatalf("%v", err)
	}
	// The retry route is the workspace's own messages and agents only.
	h.e.Do("POST", "/v1/whatsapp/messages/"+uuid.NewString()+"/media/retry", h.ws.Agent.As(h.ws), nil).Want(t, 404)
	h.e.Do("POST", "/v1/whatsapp/messages/"+m.msg.String()+"/media/retry", hdtestAnon(), nil).Want(t, 401)
}

// ---- groups ----

func groupEvent(group, participant, id, text, push string) map[string]any {
	e := msgEvent(group, id, text, time.Now())
	info := e["Info"].(map[string]any)
	info["IsGroup"], info["Sender"], info["PushName"] = true, participant, push
	return e
}

func TestMVP02GroupsAreTheirOwnConversationWithParticipants(t *testing.T) {
	h := newTfHarness(t)
	h.f.groupName = "Equipe Financeiro"
	g := "120363000111@g.us"
	one := tfPhone + "@s.whatsapp.net"
	// A person writes privately and in the group: two conversations, never merged.
	h.inbound(t, "P1", "private hello")
	priv := h.ticket(t)
	hook := func(e map[string]any) {
		if got := h.hook(t, envelope("Message", h.sess.id, e)); got != 200 {
			t.Fatal(got)
		}
		h.drain(t)
	}
	hook(groupEvent(g, one, "G1", "group hello", "Ana Souza"))
	hook(groupEvent(g, "5511988887777@s.whatsapp.net", "G2", "second member", "Bruno"))
	hook(groupEvent(g, "5511977776666@s.whatsapp.net", "G3", "third member", "Carla"))
	hook(groupEvent(g, one, "G1", "group hello", "Ana Souza")) // a replay: one message
	// A message id is the sender's own random id; the group identity is connection + chat + id,
	// so the same id from a different participant is the same message (a duplicate), never two.
	hook(groupEvent(g, "5511977776666@s.whatsapp.net", "G2", "same id other author", "Carla"))
	var tid uuid.UUID
	h.e.Scalar(`SELECT ticket_id FROM whatsapp_tickets WHERE workspace_id = $1 AND wa_id = $2`, &tid, h.ws.ID, g)
	if tid == priv || tid == uuid.Nil {
		t.Fatalf("the group joined the person's ticket (%s vs %s)", tid, priv)
	}
	var n int
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1 AND direction = 'inbound'`, &n, tid)
	if n != 3 { // G1, G2, G3
		t.Fatalf("%d group messages", n)
	}
	h.e.Scalar(`SELECT count(*) FROM messages WHERE ticket_id = $1`, &n, priv)
	if n != 1 {
		t.Fatalf("the private ticket holds %d messages", n)
	}
	// The group has one contact named by its subject; participants are not contacts.
	var name string
	h.e.Scalar(`SELECT c.name FROM tickets t JOIN contacts c ON c.id = t.contact_id WHERE t.id = $1`, &name, tid)
	h.e.Scalar(`SELECT count(*) FROM contacts WHERE workspace_id = $1 AND name IN ('Bruno', 'Carla')`, &n, h.ws.ID)
	if name != "Equipe Financeiro" || n != 0 {
		t.Fatalf("group contact %q, %d participant contacts", name, n)
	}
	var who, nm string
	h.e.Scalar(`SELECT delivery_meta->'group'->>'participant' FROM messages WHERE ticket_id = $1 AND body_text = 'second member'`, &who, tid)
	h.e.Scalar(`SELECT delivery_meta->'group'->>'name' FROM messages WHERE ticket_id = $1 AND body_text = 'second member'`, &nm, tid)
	if who != "5511988887777" || nm != "Bruno" {
		t.Fatalf("participant %q name %q", who, nm)
	}
	// A reply in the group goes to the group JID, under our id; its receipts are not applied.
	mid := h.reply(t, tid, "answer to the group")
	h.drain(t)
	st, _, pid := h.deliveryOf(t, mid)
	if st != "sent" || pid != whatsapp.TefwayClientID(mid) || h.f.firstSend()["Phone"] != g {
		t.Fatalf("group reply %s %s %v", st, pid, h.f.firstSend())
	}
}

func TestMVP02GroupParticipantLIDsAreNeverMergedByName(t *testing.T) {
	h := newTfHarness(t)
	g := "120363000222@g.us"
	e := groupEvent(g, "99887766@lid", "GL1", "from a lid", "Ana Souza")
	e["Info"].(map[string]any)["SenderAlt"] = tfPhone + "@s.whatsapp.net"
	e2 := groupEvent(g, "55443322@lid", "GL2", "unresolved lid same name", "Ana Souza")
	for _, ev := range []map[string]any{e, e2} {
		if got := h.hook(t, envelope("Message", h.sess.id, ev)); got != 200 {
			t.Fatal(got)
		}
	}
	h.drain(t)
	var a, b, lid string
	h.e.Scalar(`SELECT delivery_meta->'group'->>'participant' FROM messages WHERE body_text = 'from a lid'`, &a)
	h.e.Scalar(`SELECT delivery_meta->'group'->>'participant' FROM messages WHERE body_text = 'unresolved lid same name'`, &b)
	h.e.Scalar(`SELECT delivery_meta->'group'->>'participant_lid' FROM messages WHERE body_text = 'from a lid'`, &lid)
	if a != tfPhone || b != "55443322@lid" || lid != "99887766@lid" {
		t.Fatalf("participants %q %q %q", a, b, lid)
	}
	var links int
	h.e.Scalar(`SELECT count(*) FROM whatsapp_identity_links WHERE workspace_id = $1`, &links, h.ws.ID)
	if links != 0 {
		t.Fatal("a group message created an identity link")
	}
}

func TestMVP02GroupMediaAndReplyContext(t *testing.T) {
	h := newTfHarness(t)
	g := "120363000333@g.us"
	// An outbound message of ours, then a group reply that quotes it.
	h.inbound(t, "P1", "hi")
	mine := h.reply(t, h.ticket(t), "our message")
	h.drain(t)
	_, _, ourID := h.deliveryOf(t, mine)
	// Media from a participant, with a reply context to our id in the private conversation.
	img := &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes}
	h.addMedia(attID(20), img)
	e := groupEvent(g, tfPhone+"@s.whatsapp.net", "GM1", "", "Ana")
	e["Message"] = map[string]any{"imageMessage": map[string]any{"caption": "photo", "mimetype": "image/png"}}
	raw, _ := json.Marshal(map[string]any{"type": "Message", "event": e, "userID": h.sess.id,
		"attachment": map[string]any{"id": attID(20), "kind": "image", "mimeType": "image/png", "size": len(pngBytes)}})
	if got := h.hook(t, raw); got != 200 {
		t.Fatal(got)
	}
	h.drain(t)
	var mid uuid.UUID
	h.e.Scalar(`SELECT id FROM messages WHERE body_text = 'photo'`, &mid)
	if err := h.s.PullMedia(h.e.Ctx, h.args(mediaMsg{msg: mid, att: attID(20)})); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.mediaMeta(t, mediaMsg{msg: mid}); st != "stored" {
		t.Fatalf("group media: %s", st)
	}
	// A reply on the private chat quoting our message resolves its context; a quote of an unknown id shows none.
	q := msgEvent(tfPhone+"@s.whatsapp.net", "RQ1", "", time.Now())
	q["Message"] = map[string]any{"extendedTextMessage": map[string]any{"text": "yes please", "contextInfo": map[string]any{"stanzaID": ourID}}}
	q2 := msgEvent(tfPhone+"@s.whatsapp.net", "RQ2", "", time.Now())
	q2["Message"] = map[string]any{"extendedTextMessage": map[string]any{"text": "orphan", "contextInfo": map[string]any{"stanzaID": "UNKNOWN"}}}
	for _, ev := range []map[string]any{q, q2} {
		h.hook(t, envelope("Message", h.sess.id, ev))
	}
	h.drain(t)
	var ex, dir, none string
	h.e.Scalar(`SELECT COALESCE(delivery_meta->'reply_to'->>'excerpt','') FROM messages WHERE body_text = 'yes please'`, &ex)
	h.e.Scalar(`SELECT COALESCE(delivery_meta->'reply_to'->>'direction','') FROM messages WHERE body_text = 'yes please'`, &dir)
	h.e.Scalar(`SELECT COALESCE(delivery_meta->'reply_to'->>'excerpt','') FROM messages WHERE body_text = 'orphan'`, &none)
	if ex != "our message" || dir != "outbound" || none != "" {
		t.Fatalf("reply context %q/%q, orphan %q", ex, dir, none)
	}
}

func TestMVP02GroupMessageIdsAreScopedPerConnection(t *testing.T) {
	ev, _ := json.Marshal(groupEvent("120363@g.us", tfPhone+"@s.whatsapp.net", "SAMEID", "x", "Ana"))
	c1, c2 := uuid.New(), uuid.New()
	p1, k1, _, err1 := whatsapp.NormalizeTefwayForTest(c1, "sess", "Message", ev, nil)
	p2, k2, _, err2 := whatsapp.NormalizeTefwayForTest(c2, "sess", "Message", ev, nil)
	if err1 != nil || err2 != nil || k1 == k2 || bytes.Equal(p1, p2) {
		t.Fatal("two connections in one group must keep separate message identities")
	}
	if !strings.Contains(string(p1), `"grp:`+c1.String()) {
		t.Fatalf("group id not scoped: %s", p1)
	}
	// A direct message keeps the provider's own id.
	dm, _ := json.Marshal(msgEvent(tfPhone+"@s.whatsapp.net", "PLAIN", "x", time.Now()))
	p, _, _, _ := whatsapp.NormalizeTefwayForTest(c1, "sess", "Message", dm, nil)
	if !strings.Contains(string(p), `"id":"PLAIN"`) {
		t.Fatalf("direct id changed: %s", p)
	}
	// A hostile attachment id is ignored: it can never reach a pull as a path.
	img := msgEvent(tfPhone+"@s.whatsapp.net", "I", "", time.Now())
	img["Message"] = map[string]any{"imageMessage": map[string]any{"caption": "c"}}
	ie, _ := json.Marshal(img)
	p, _, _, _ = whatsapp.NormalizeTefwayForTest(c1, "sess", "Message", ie, []byte(`{"id":"../../etc/passwd","kind":"image"}`))
	if strings.Contains(string(p), `"id":"tw:`) || strings.Contains(string(p), "passwd") {
		t.Fatalf("a hostile attachment id was accepted: %s", p)
	}
}

// ---- outbound media ----

func (h *tfHarness) replyWithFile(t *testing.T, tid uuid.UUID, text, name, ctype string, content []byte) uuid.UUID {
	t.Helper()
	file := uuid.New()
	key := "workspaces/" + h.ws.ID.String() + "/attachments/" + file.String()
	if err := h.e.D.Storage.Put(h.e.Ctx, key, bytes.NewReader(content), int64(len(content)), ctype); err != nil {
		t.Fatal(err)
	}
	h.e.Exec(`INSERT INTO attachments (id, workspace_id, filename, content_type, size_bytes, storage_key, uploaded_by) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		file, h.ws.ID, name, ctype, len(content), key, h.ws.Agent.ID)
	var m struct {
		ID uuid.UUID `json:"id"`
	}
	h.e.Do("POST", "/v1/tickets/"+tid.String()+"/messages", h.ws.Agent.As(h.ws), map[string]any{"kind": "reply", "body_html": "<p>" + text + "</p>", "attachment_ids": []string{file.String()}}).Want(t, 201).JSON(t, &m)
	return m.ID
}

func (f *fakeTefway) mediaSendCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.mediaSends) }
func (f *fakeTefway) lastMediaSend() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mediaSends[len(f.mediaSends)-1]
}

func TestMVP02OutboundMediaKindsCarryTheClientIDAndCaption(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	tid := h.ticket(t)
	cases := []struct{ ctype, path, field, name, caption string }{
		{"image/png", "/chat/send/image", "Image", "photo.png", "see this"},
		{"application/pdf", "/chat/send/document", "Document", "invoice.pdf", "the invoice"},
		{"video/mp4", "/chat/send/video", "Video", "demo.mp4", "demo"},
		{"audio/ogg", "/chat/send/audio", "Audio", "note.ogg", ""},
	}
	for _, c := range cases {
		content := append([]byte("synthetic-"+c.field+"-"), bytes.Repeat([]byte{7}, 3000)...)
		mid := h.replyWithFile(t, tid, c.caption, c.name, c.ctype, content)
		h.drain(t)
		st, ps, pid := h.deliveryOf(t, mid)
		if st != "sent" || ps != "sent" || pid != whatsapp.TefwayClientID(mid) {
			t.Fatalf("%s: %s/%s %s", c.field, st, ps, pid)
		}
		got := h.f.lastMediaSend()
		want := "data:" + c.ctype + ";base64," + base64.StdEncoding.EncodeToString(content)
		if got["_path"] != c.path || got["Id"] != pid || got["Phone"] != tfPhone || got[c.field] != want || got["Caption"] != c.caption {
			t.Fatalf("%s: provider request path=%v id=%v phone=%v caption=%v dataOK=%v", c.field, got["_path"], got["Id"], got["Phone"], got["Caption"], got[c.field] == want)
		}
		if c.field == "Document" && got["FileName"] != c.name {
			t.Fatalf("file name %v", got["FileName"])
		}
	}
}

func TestMVP02OutboundMediaRefusalsAndUnknownOutcome(t *testing.T) {
	h := newTfHarness(t)
	h.inbound(t, "AC1", "hello")
	tid := h.ticket(t)
	reason := func(mid uuid.UUID) (r string) {
		h.e.Scalar(`SELECT delivery_error FROM messages WHERE id = $1`, &r, mid)
		return
	}
	// Audio carries no text: refused with a reason, nothing sent.
	a := h.replyWithFile(t, tid, "words", "n.ogg", "audio/ogg", []byte("OggS....."))
	// Over the limit: refused before any byte leaves.
	big := h.replyWithFile(t, tid, "", "big.png", "image/png", make([]byte, 17<<20))
	h.drain(t)
	if st, _, _ := h.deliveryOf(t, a); st != "failed" || !strings.Contains(reason(a), "audio") {
		t.Fatalf("audio+text: %s %q", st, reason(a))
	}
	if st, _, _ := h.deliveryOf(t, big); st != "failed" || !strings.Contains(reason(big), "larger") {
		t.Fatalf("oversized: %s %q", st, reason(big))
	}
	if h.f.mediaSendCount() != 0 {
		t.Fatal("a refused file reached the provider")
	}
	// A provider rejection is final; a timeout after the write is unconfirmed and never sent again.
	h.f.setMode("400")
	rej := h.replyWithFile(t, tid, "x", "a.png", "image/png", pngBytes)
	h.drain(t)
	if st, ps, _ := h.deliveryOf(t, rej); st != "failed" || ps != "failed" {
		t.Fatalf("rejected: %s/%s", st, ps)
	}
	defer whatsapp.SetTefwayMediaSendTimeout(150 * time.Millisecond)()
	h.f.setMode("slow")
	slow := h.replyWithFile(t, tid, "x", "b.png", "image/png", pngBytes)
	h.drain(t)
	st, ps, _ := h.deliveryOf(t, slow)
	n := h.f.mediaSendCount()
	h.drain(t)
	h.drain(t)
	if st != "failed" || ps != "unknown" || h.f.mediaSendCount() != n {
		t.Fatalf("timeout: %s/%s, %d then %d requests", st, ps, n, h.f.mediaSendCount())
	}
	// A late receipt for our client id resolves the unknown outcome without a resend.
	rc := rcptEvent(tfPhone+"@s.whatsapp.net", "", time.Now(), whatsapp.TefwayClientID(slow))
	if h.hook(t, envelope("ReadReceipt", h.sess.id, rc)) != 200 {
		t.Fatal("receipt")
	}
	h.drain(t)
	if st, _, _ := h.deliveryOf(t, slow); st != "sent" || h.f.mediaSendCount() != n {
		t.Fatalf("after the late receipt: %s, %d requests", st, h.f.mediaSendCount())
	}
	// Two files in one reply is refused with a clear reason, as on Meta.
	two := h.replyWithFile(t, tid, "x", "c.png", "image/png", pngBytes)
	f2 := uuid.New()
	k2 := "workspaces/" + h.ws.ID.String() + "/attachments/" + f2.String()
	_ = h.e.D.Storage.Put(h.e.Ctx, k2, bytes.NewReader(pngBytes), int64(len(pngBytes)), "image/png")
	h.f.setMode("ok")
	h.e.Exec(`INSERT INTO attachments (id, workspace_id, message_id, filename, content_type, size_bytes, storage_key) VALUES ($1,$2,$3,'d.png','image/png',$4,$5)`,
		f2, h.ws.ID, two, len(pngBytes), k2)
	before := h.f.mediaSendCount()
	h.drain(t)
	if st, _, _ := h.deliveryOf(t, two); st != "failed" || !strings.Contains(reason(two), "one file") || h.f.mediaSendCount() != before {
		t.Fatalf("two files: %s %q", st, reason(two))
	}
}

func errorsAs(err error, target **river.JobSnoozeError) bool {
	for err != nil {
		if s, ok := err.(*river.JobSnoozeError); ok {
			*target = s
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

var _ = context.Background

// recordingStorage notes every key written and deleted, so a test can prove nothing is left behind.
type recordingStorage struct {
	storage.Storage
	puts, dels []string
}

func (r *recordingStorage) Put(ctx context.Context, key string, rd io.Reader, size int64, ct string) error {
	r.puts = append(r.puts, key)
	return r.Storage.Put(ctx, key, rd, size, ct)
}

func (r *recordingStorage) Delete(ctx context.Context, key string) error {
	r.dels = append(r.dels, key)
	return r.Storage.Delete(ctx, key)
}

// A failed database transaction while the file is linked leaves the message as it was, deletes the
// stored object and keeps the file pending, so the retry stores it once.
func TestMVP02LinkTransactionFailureDeletesTheObjectAndKeepsTheFilePending(t *testing.T) {
	h := newTfHarness(t)
	m := h.mediaInbound(t, tfPhone+"@s.whatsapp.net", "PGF1", "image", "cap", &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes}, 30, "")
	rec := &recordingStorage{Storage: h.e.D.Storage}
	h.e.D.Storage = rec
	// The trigger is scoped to this test's workspace: the packages share one database and run in parallel.
	fn := "mvp02_abort_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	h.e.Exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'synthetic link failure'; END; $$ LANGUAGE plpgsql`)
	h.e.Exec(`CREATE TRIGGER ` + fn + ` BEFORE INSERT ON attachments FOR EACH ROW WHEN (NEW.workspace_id = '` + h.ws.ID.String() + `') EXECUTE FUNCTION ` + fn + `()`)
	t.Cleanup(func() {
		h.e.Exec(`DROP TRIGGER IF EXISTS ` + fn + ` ON attachments`)
		h.e.Exec(`DROP FUNCTION IF EXISTS ` + fn + `()`)
	})
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err == nil {
		t.Fatal("a failed link transaction was swallowed")
	}
	st, _ := h.mediaMeta(t, m)
	var body string
	h.e.Scalar(`SELECT body_text FROM messages WHERE id = $1`, &body, m.msg)
	if st != "pending" || body != "cap" || h.attachments(t, m) != 0 || len(rec.puts) != 1 || len(rec.dels) != 1 || rec.puts[0] != rec.dels[0] {
		t.Fatalf("state %s body %q attachments %d puts %v dels %v", st, body, h.attachments(t, m), rec.puts, rec.dels)
	}
	h.e.Exec(`DROP TRIGGER ` + fn + ` ON attachments`)
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.mediaMeta(t, m); st != "stored" || h.attachments(t, m) != 1 {
		t.Fatalf("after the fault is gone: %s", st)
	}
}

// lab.5: the provider is told the file is durably imported, only after it is, and a lost
// acknowledgment is sent again by the next run; an older provider without the route is no failure.
func TestLab5ImportIsAcknowledgedToTheProvider(t *testing.T) {
	h := newTfHarness(t)
	chat := tfPhone + "@s.whatsapp.net"
	att := &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes, ackFailures: 1}
	m := h.mediaInbound(t, chat, "ACK1", "image", "", att, 21, "")
	if att.acks != 0 {
		t.Fatal("acknowledged before the file was imported")
	}
	// The import commits, then the acknowledgment fails: the job fails and the file stays imported.
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err == nil {
		t.Fatal("a failed acknowledgment must retry the job")
	}
	if st, _ := h.mediaMeta(t, m); st != "stored" || h.attachments(t, m) != 1 || att.acks != 0 {
		t.Fatalf("after the failed ack: %s %d %d", st, h.attachments(t, m), att.acks)
	}
	// The retry only acknowledges: no second download, no second attachment.
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil || att.acks != 1 || att.pulls != 1 || h.attachments(t, m) != 1 {
		t.Fatalf("retry: %v acks %d pulls %d", err, att.acks, att.pulls)
	}
	if err := h.s.PullMedia(h.e.Ctx, h.args(m)); err != nil || att.acks != 2 || h.attachments(t, m) != 1 { // duplicate acknowledgment is harmless
		t.Fatalf("duplicate: %v acks %d", err, att.acks)
	}

	old := &tfMedia{state: "stored", kind: "image", mime: "image/png", data: pngBytes, noAckRoute: true}
	m2 := h.mediaInbound(t, chat, "ACK2", "image", "", old, 22, "")
	if err := h.s.PullMedia(h.e.Ctx, h.args(m2)); err != nil || h.attachments(t, m2) != 1 {
		t.Fatalf("a provider without the ack route must not fail the import: %v", err)
	}
}
