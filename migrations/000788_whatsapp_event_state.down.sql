DROP INDEX IF EXISTS whatsapp_inbound_events_status_idx;
ALTER TABLE whatsapp_inbound_events DROP COLUMN IF EXISTS last_error, DROP COLUMN IF EXISTS settled_at, DROP COLUMN IF EXISTS status;
