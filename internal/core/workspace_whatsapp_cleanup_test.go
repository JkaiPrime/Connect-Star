package core

import (
	"context"
	"testing"
)

// Deleting a workspace is the owner's authorized erasure: the provider sessions of its Tefway
// WhatsApp numbers are queued for destruction with the explicit discard of what they still hold,
// while a connection removed any other way is queued without it.
func TestWorkspaceDeletionQueuesProviderSessionsWithDiscard(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := e.d.DB.Pool.Exec(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	owner, _ := e.signup("owner")
	wid := owner.newWorkspace("Acme Support")
	exec(`INSERT INTO whatsapp_connections (workspace_id, brand_id, name, provider, session_id, provider_instance, phone_number_id, waba_id, credentials_enc, status)
		SELECT $1::uuid, id, 'n', 'tefway', 'sess-ws-del', 'inst-ws-del', 'tw:sess-ws-del', '', '\x00', 'connected' FROM brands WHERE workspace_id = $1 LIMIT 1`, wid)
	exec(`INSERT INTO whatsapp_connections (workspace_id, brand_id, name, provider, session_id, provider_instance, phone_number_id, waba_id, credentials_enc, status)
		SELECT $1::uuid, id, 'm', 'tefway', 'sess-single', 'inst-single', 'tw:sess-single', '', '\x00', 'connected' FROM brands WHERE workspace_id = $1 LIMIT 1`, wid)
	exec(`DELETE FROM whatsapp_connections WHERE session_id = 'sess-single'`)
	var single bool
	if err := e.d.DB.Pool.QueryRow(ctx, `SELECT discard_unresolved FROM whatsapp_session_cleanups WHERE session_id = 'sess-single'`).Scan(&single); err != nil || single {
		t.Fatalf("a plain removal carried a discard: %v %v", single, err)
	}
	if r := owner.do("DELETE", "/v1/workspace", map[string]any{"confirm_name": "Acme Support"}); r.Status != 204 {
		t.Fatalf("delete workspace: %d %s", r.Status, r.Raw)
	}
	var discard bool
	if err := e.d.DB.Pool.QueryRow(ctx, `SELECT discard_unresolved FROM whatsapp_session_cleanups WHERE session_id = 'sess-ws-del'`).Scan(&discard); err != nil || !discard {
		t.Fatalf("the workspace deletion did not queue the session with the explicit discard: %v %v", discard, err)
	}
}
