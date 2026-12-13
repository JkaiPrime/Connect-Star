package email

import (
	"strings"
	"testing"
)

// A redelivery is deduped; a different message that reuses a Message-ID is kept (it is not the
// same message) and the pair is audited. The same id at another mailbox is its own message.
func TestMessageIDReuseIsKeptAndAudited(t *testing.T) {
	w := newWorld(t)
	m := w.mailbox(InboundForwarding, OutboundSystem, nil)
	from := "pat@customer.test"
	raw := fixture(t, "new_plain.eml", "{{FROM}}", from, "{{TO}}", w.forwardAddr(m, ""), "{{ID}}", "reused")
	if _, dup, err := w.s.ingest(w.ctx, m, []byte(raw), "", nil, viaMailbox); err != nil || dup {
		t.Fatalf("first: dup=%v err=%v", dup, err)
	}
	if _, dup, _ := w.s.ingest(w.ctx, m, []byte(raw), "", nil, viaMailbox); !dup {
		t.Fatal("exact redelivery must dedupe")
	}
	changed := strings.Replace(raw, "Printer is on fire", "Printer is on fire again", 1)
	if _, dup, err := w.s.ingest(w.ctx, m, []byte(changed), "", nil, viaMailbox); err != nil || dup {
		t.Fatalf("same Message-ID with different content was dropped: dup=%v err=%v", dup, err)
	}
	var n int
	if err := w.d.DB.Pool.QueryRow(w.ctx, `SELECT count(*) FROM audit_logs WHERE workspace_id = $1 AND action = 'email.message_id_conflict'`, m.WorkspaceID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("conflict audit rows: %d %v", n, err)
	}
}
