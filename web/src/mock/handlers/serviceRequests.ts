// Service requests in mock mode (contracts/service-requests.md): one request type and one
// catalog for the settings page; tickets have no structured request.

import type { ServiceCatalog, ServiceDefinition } from "@/lib/api/types";
import { get, notFound, patch } from "../router";
import { nowIso, uuid } from "../util";

const definitions: ServiceDefinition[] = [
  {
    id: uuid(),
    slug: "access-change",
    name: "Access change",
    description: "Ask for access to be added or removed.",
    team_id: null,
    active: true,
    customer_visible: true,
    position: 0,
    version: 1,
    schema: { fields: [{ key: "details", label: "Details", type: "long_text", required: true }] },
    updated_at: nowIso(),
  },
];
const catalogs: ServiceCatalog[] = [{ key: "systems", version: 1, label: "Systems", provenance: { repository: "example/catalogs", commit: "0123456789abcdef" }, counts: { system: 3 }, created_at: nowIso() }];

export function registerServiceRequests() {
  get("/v1/tickets/:id/service-request", () => null);
  get("/v1/service-reveal-grants", () => ({ data: [] }));
  get("/v1/service-definitions", () => ({ data: definitions.map(({ schema: _schema, ...d }) => d), next_cursor: null }));
  get("/v1/service-definitions/:id", (ctx) => {
    const d = definitions.find((x) => x.id === ctx.params.id);
    if (!d) throw notFound("Request type");
    return d;
  });
  patch("/v1/service-definitions/:id", (ctx) => {
    const d = definitions.find((x) => x.id === ctx.params.id);
    if (!d) throw notFound("Request type");
    const { schema, summary: _summary, ...rest } = ctx.body;
    Object.assign(d, rest, { updated_at: nowIso() });
    if (schema !== undefined && JSON.stringify(schema) !== JSON.stringify(d.schema)) {
      d.schema = schema;
      d.version += 1;
    }
    return d;
  });
  get("/v1/service-catalogs", () => ({ data: catalogs, next_cursor: null }));
}
