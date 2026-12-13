-- Who may reveal the sealed personal data of a structured request. It is a permission of its own: reaching a
-- ticket, even to change it, never grants it. Leaving the workspace removes the grant with the membership.
CREATE TABLE service_reveal_grants (
    workspace_id uuid        NOT NULL,
    user_id      uuid        NOT NULL,
    granted_by   uuid        REFERENCES users(id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, user_id),
    FOREIGN KEY (workspace_id, user_id) REFERENCES members(workspace_id, user_id) ON DELETE CASCADE
);
