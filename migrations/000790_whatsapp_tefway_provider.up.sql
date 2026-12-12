-- A WhatsApp connection is either Meta's Cloud API (the default, every existing row) or a
-- Tefway WhatsApp QR session (contracts/whatsapp.md "Tefway WhatsApp"). A QR session keeps
-- its sealed token and webhook secret in credentials_enc, like the Meta credentials, and
-- its own state: the provider's session id, the state the provider reported last and what
-- the last history reconciliation found.
ALTER TABLE whatsapp_connections
    ADD COLUMN provider              text NOT NULL DEFAULT 'meta' CHECK (provider IN ('meta', 'tefway')),
    ADD COLUMN session_id            text NOT NULL DEFAULT '',
    ADD COLUMN session_state         text NOT NULL DEFAULT '' CHECK (session_state IN
        ('', 'starting', 'awaiting_qr', 'connected', 'reconnecting', 'disconnected', 'revoked', 'failed', 'stopped', 'unknown')),
    ADD COLUMN session_state_reason  text NOT NULL DEFAULT '',
    ADD COLUMN session_state_at      timestamptz,
    ADD COLUMN reconciled_at         timestamptz,
    ADD COLUMN reconcile_status      text NOT NULL DEFAULT '' CHECK (reconcile_status IN ('', 'running', 'complete', 'partial', 'failed'));
-- One provider session belongs to one connection, whichever workspace asks.
CREATE UNIQUE INDEX whatsapp_connections_session_uq ON whatsapp_connections(session_id) WHERE provider = 'tefway';
