-- Service catalog and structured requests. Generic: a workspace imports its reference catalogs
-- and defines its own request types; nothing here names a business. A request is always a
-- canonical ticket (service_requests.ticket_id); its values live here, never in tickets.fields,
-- so general search does not index them.

-- A versioned reference catalog (products, brands, authorizers...). A new import is a new version.
CREATE TABLE service_catalogs (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    key          text NOT NULL CHECK (key ~ '^[a-z0-9][a-z0-9_-]{0,39}$'),
    version      integer NOT NULL CHECK (version > 0),
    label        text NOT NULL,
    provenance   jsonb NOT NULL DEFAULT '{}',
    created_by   uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, key, version),
    UNIQUE (workspace_id, id)
);

CREATE TABLE service_catalog_items (
    catalog_id   uuid NOT NULL REFERENCES service_catalogs(id) ON DELETE CASCADE,
    kind         text NOT NULL,
    code         text NOT NULL,
    label        text NOT NULL,
    attrs        jsonb NOT NULL DEFAULT '{}',
    position     integer NOT NULL DEFAULT 0,
    PRIMARY KEY (catalog_id, kind, code)
);

CREATE TABLE service_catalog_links (
    catalog_id   uuid NOT NULL REFERENCES service_catalogs(id) ON DELETE CASCADE,
    kind         text NOT NULL,
    from_code    text NOT NULL,
    to_code      text NOT NULL,
    product      text NOT NULL DEFAULT '',
    source       text NOT NULL DEFAULT '',
    PRIMARY KEY (catalog_id, kind, from_code, to_code, product)
);

-- A request type. The team is its department; the customer never names one.
CREATE TABLE service_definitions (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id     uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    slug             text NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,59}$'),
    name             text NOT NULL,
    description      text NOT NULL DEFAULT '',
    team_id          uuid REFERENCES teams(id) ON DELETE SET NULL,
    active           boolean NOT NULL DEFAULT true,
    customer_visible boolean NOT NULL DEFAULT true,
    position         integer NOT NULL DEFAULT 0,
    current_version  integer NOT NULL DEFAULT 0,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, slug),
    UNIQUE (workspace_id, id)
);

-- Every save of the form is a new, immutable version.
CREATE TABLE service_definition_versions (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id   uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    definition_id  uuid NOT NULL,
    version        integer NOT NULL CHECK (version > 0),
    schema         jsonb NOT NULL,
    catalog_id     uuid,
    summary        text NOT NULL DEFAULT '',
    created_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (definition_id, version),
    FOREIGN KEY (workspace_id, definition_id) REFERENCES service_definitions(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, catalog_id) REFERENCES service_catalogs(workspace_id, id) ON DELETE RESTRICT
);

-- What a customer submitted. display is the labelled snapshot agents read (sensitive values masked);
-- sensitive_enc holds the sensitive values sealed with d.Box.
CREATE TABLE service_requests (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    ticket_id       uuid NOT NULL,
    definition_id   uuid NOT NULL,
    definition_name text NOT NULL,
    version         integer NOT NULL,
    contact_id      uuid,
    idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 8 AND 80),
    submitted       jsonb NOT NULL,
    display         jsonb NOT NULL,
    sensitive_enc   bytea,
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (ticket_id),
    UNIQUE (workspace_id, contact_id, idempotency_key),
    FOREIGN KEY (workspace_id, ticket_id) REFERENCES tickets(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, definition_id) REFERENCES service_definitions(workspace_id, id) ON DELETE RESTRICT
);
CREATE INDEX service_requests_definition_idx ON service_requests(workspace_id, definition_id);

-- A help-center article can offer one active request type (by definition id, never a URL).
ALTER TABLE kb_articles ADD COLUMN service_definition_id uuid;
ALTER TABLE kb_articles ADD CONSTRAINT kb_articles_service_fk FOREIGN KEY (workspace_id, service_definition_id)
    REFERENCES service_definitions(workspace_id, id);  -- definitions are deactivated, never deleted
