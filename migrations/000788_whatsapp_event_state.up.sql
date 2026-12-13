-- Where each accepted Meta delivery stands, so retention removes only what was applied or
-- dropped on purpose, and a delivery the worker gave up on stays visible and recoverable.
-- Existing rows start as pending: the recovery sweep applies them again, which is a no-op for
-- a delivery whose messages exist, and marks them applied.
ALTER TABLE whatsapp_inbound_events
    ADD COLUMN status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'applied', 'failed', 'dropped')),
    ADD COLUMN settled_at timestamptz,
    ADD COLUMN last_error text NOT NULL DEFAULT '';
CREATE INDEX whatsapp_inbound_events_status_idx ON whatsapp_inbound_events(status, received_at);
