export type PortalConfig = { title: string; logo_url: string; color: string; locale: string; locale_fixed: boolean; help_url: string; auth_mode: "local" | "oidc" | "local_and_oidc" };
export type CustomerTicket = { id: string; number: number; subject: string; status: string; created_at: string; updated_at: string };
export type CustomerAttachment = { id: string; filename: string; content_type: string; size_bytes: number; url: string };
export type CustomerMessage = { id: string; direction: "inbound" | "outbound"; body_text: string; created_at: string; attachments: CustomerAttachment[] };
/** A file uploaded for a request, not yet sent. */
export type CustomerUpload = CustomerAttachment & { inline: boolean };
export type Page<T> = { data: T[]; next_cursor: string | null };
export type CustomerToken = { access_token: string; expires_at: string };
export type CustomerLogin = (CustomerToken & { change_password?: false }) | { change_password: true };
/** The public help center's home (GET /v1/public/help/{slug}): the topics and featured articles the portal's home shows. */
export type HelpHome = {
  title: string;
  collections: { id: string; name: string; slug: string; description: string; article_count: number }[];
  featured: { id: string; title: string; slug: string; excerpt: string; path: string }[];
};
/** A structured service request type and its versioned form (contracts/service-requests.md). */
export type ServiceSummary = { slug: string; name: string; description: string };
export type Cond = { field: string; in: string[] };
export type ServiceField = {
  key: string; label: string; type: "text" | "long_text" | "integer" | "select" | "cnpj" | "cpf" | "email" | "phone" | "month" | "catalog" | "identifier" | "group";
  help?: string; required?: boolean; sensitive?: boolean; options?: { value: string; label: string }[];
  catalog?: { kind: string; product_field?: string; with_field?: string; link_kind?: string; allow_remove?: boolean };
  visible_if?: Cond[]; required_if?: Cond; min?: number; max?: number; max_length?: number; pattern?: string;
  fields?: ServiceField[]; min_rows?: number; max_rows?: number; unique_by?: string; identifier_of?: string; view?: "routing";
};
export type ServiceForm = ServiceSummary & { version: number; schema: { notice?: string; product?: string; fields: ServiceField[] } };
export type CatalogOption = { code: string; label: string; identifiers?: Record<string, string>; identifier_labels?: Record<string, string> };
/** Per brand code, the authorizer codes it may be routed to. */
export type Compatibility = { brands: Record<string, string[]> };
export type ServiceRequestBody = { service: string; version: number; idempotency_key: string; values: Record<string, unknown>; attachment_ids?: string[] };
