DROP INDEX IF EXISTS whatsapp_connections_session_uq;
ALTER TABLE whatsapp_connections
    DROP COLUMN IF EXISTS reconcile_status, DROP COLUMN IF EXISTS reconciled_at,
    DROP COLUMN IF EXISTS session_state_at, DROP COLUMN IF EXISTS session_state_reason,
    DROP COLUMN IF EXISTS session_state, DROP COLUMN IF EXISTS session_id, DROP COLUMN IF EXISTS provider;
