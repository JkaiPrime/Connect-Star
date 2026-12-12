-- A WhatsApp customer is known by a phone number or, when WhatsApp hides it, by an @lid
-- identity. A link says which phone a LID is, and only provider evidence creates one (the
-- phone WhatsApp itself supplied with a message). It is scoped by workspace and by the
-- conversation key of the connection's session, so another workspace or session never
-- reads it. A LID with two different phones is a conflict: the link is ignored, nothing is
-- merged, and the first evidence is kept for an operator.
CREATE TABLE whatsapp_identity_links (
    workspace_id    uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    phone_number_id text NOT NULL,
    lid             text NOT NULL,
    phone           text NOT NULL,
    state           text NOT NULL DEFAULT 'linked' CHECK (state IN ('linked', 'conflict')),
    conflict_phone  text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, phone_number_id, lid)
);
