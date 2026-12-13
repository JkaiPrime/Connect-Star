# Service requests

A workspace defines request types ("service definitions") and imports reference catalogs; a customer fills a form in the portal and the answer is one ordinary ticket. Nothing in the engine names a business: types, fields, catalogs and departments are data.

## Model (migration 000796)

- `service_catalogs` (key, version, provenance) with `service_catalog_items` (kind, code, label, attrs) and `service_catalog_links` (kind, from, to, product). Every import is a new version.
- `service_definitions` (slug, name, team_id, active, customer_visible) with immutable `service_definition_versions` (schema, catalog_id). A save that changes the schema or the catalog adds a version; the form a customer fills is pinned to a version and a stale one answers 409.
- `service_requests` (ticket_id unique, version, submitted, display, sensitive_enc, idempotency_key): the values live here, never in `tickets.fields`, so ticket search does not index them. `display` is the labelled snapshot employees read; `sensitive_enc` is sealed (`d.Box`, registered in `sealed.Columns`).

## Rules

- The department is the definition's `team_id`, passed to `routing.Resolve`; a customer never names one. The subject and first message carry labelled values only, sensitive ones masked (CPF as `•••.•••.•••-NN`). Validation errors name a field path and a code, never a value.
- A catalog field is checked against the catalog: an item is allowed for a product when it is marked for it (`attrs.global_products`) or a link ties it to the sibling item; a product with no data allows nothing. `attrs.meaning = remove` is allowed only when the field says so. An `identifier` field exists only where the chosen item carries a rule (`attrs.identifiers.<key>`, an anchored pattern), or is required with a generic shape.
- One key per form opened: a retry or refresh with the same `idempotency_key` returns the same ticket before any limit counts; a new key is a new request.
- Sensitive values are read through `POST /v1/tickets/{id}/service-request/reveal`, for someone who may change the ticket (the visibility of a write, so a global reader is refused), and every reveal is audit-logged.
- Submitted values are not edited by employees; a correction is a message on the ticket.

## API

Admin (`RoleAdmin`): `POST /v1/service-catalogs/import`, `GET /v1/service-catalogs`, `POST /v1/service-definitions/import`, `GET|PATCH /v1/service-definitions[/{id}]`.
Employees: `GET /v1/tickets/{id}/service-request`, `POST /v1/tickets/{id}/service-request/reveal`.
Customer: `GET /v1/customer/portal/services[/{slug}]`, `GET .../services/{slug}/options?field=&product=&with=`, `POST /v1/customer/portal/service-requests`.

## Help center

An article offers one active, customer-visible request type by id (`kb_articles.service_definition_id`); the public page links to `/portal/<slug>/request/<service slug>`, an address the portal resolves for the signed-in customer, never a free URL, and an inactive or removed type simply shows no action. Article history (migration 000797): see `kb_article_revisions`; `GET /v1/public/help/{slug}/articles/{article}/revisions` and the page's "Revision history" list published revisions only: number, date, public summary, an approved name unless the brand hides authors.

## Revealing sealed values

Sealed values (CPF and any field marked sensitive) are revealed by `POST /v1/tickets/{id}/service-request/reveal`. The permission is its own and is never implied by reaching the ticket: an administrator grants it to a member (`PUT /v1/service-reveal-grants/{user_id}`, withdrawn with `DELETE`; `GET` lists), the member must be an agent or above, and the grant ends with the membership. A reveal also needs a ticket the caller may change (a global reader never reveals), a person as the principal (not an API key, AI client or assistant), and stays within 30 reveals an hour per person. Each reveal is audit-logged with field keys only. `GET .../service-request` reports `can_reveal` for the caller. Revealed values are never written to logs, search, notifications or exports.

## Imports

Imports of one workspace run one at a time. A catalog import carrying the content of its latest version adds no version. A request type that exists keeps its availability, customer visibility and department when it is imported again; an import refreshes its text, order and form, and sets a department only where none is configured. A competing write answers `409`, never a server error. A CPF field is optional in the shipped definition and becomes required only by the administrator's configuration.
