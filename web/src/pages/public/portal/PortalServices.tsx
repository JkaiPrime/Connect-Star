// Structured service requests in the customer portal (contracts/service-requests.md): the catalog of
// offered types and the form drawn from a type's versioned schema. The server validates everything;
// this only shows what applies, answers the obvious early and puts the server's refusals under their field.
// Values live in memory only: nothing the customer types is kept in a URL or in browser storage.

import { QueryClient, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronDown, Plus, Trash2 } from "lucide-react";
import { useEffect, useState, type ComponentProps, type FormEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Notice } from "@/components/auth/parts";
import { Button } from "@/components/ui/button";
import { Field, TextInput, Textarea, inputBase } from "@/components/ui/input";
import { Picker } from "@/components/ui/picker";
import { ApiError } from "@/lib/api/client";
import { cn } from "@/lib/cn";
import { customerPortal } from "@/lib/customerPortal/client";
import type { CatalogOption, ServiceField } from "@/lib/customerPortal/types";
import { NewRequest, UploadBox, useUploads } from "../PortalNewRequest";
import { RoutingMatrix } from "./RoutingMatrix";

const publicTextLink = "text-fg-2 underline underline-offset-4 hover:text-fg focus-visible:rounded-sm focus-visible:shadow-[0_0_0_3px_var(--focus)]";

/** The catch-all service opens the free-text form, so the legacy request stays one click away. */
const GENERAL = "outras-solicitacoes";

export function ServiceCatalog({ slug }: { slug: string }) {
  const { t } = useTranslation("public");
  const list = useQuery({ queryKey: ["customerPortal", slug, "services"], queryFn: () => customerPortal.services(slug), retry: false });
  // A workspace without a published catalog keeps the plain request form.
  if (list.data && !list.data.data.length) return <NewRequest slug={slug} />;
  return (
    <div className="mx-auto w-full max-w-3xl">
      <Link to="/portal/$slug" params={{ slug }} className={`mb-5 inline-block text-sm ${publicTextLink}`}>{t("portal.service.back_home")}</Link>
      <h1 className="text-pretty text-2xl font-semibold">{t("portal.service.title")}</h1>
      <p className="mt-1 text-fg-3">{t("portal.service.subtitle")}</p>
      {list.isPending ? <p className="mt-6">{t("portal.loading")}</p>
        : list.isError ? <Notice className="mt-6">{t("portal.error")} <Link to="/portal/$slug/general" params={{ slug }} className={publicTextLink}>{t("portal.new_request")}</Link></Notice>
        : <ul className="mt-6 grid gap-3 sm:grid-cols-2">{list.data.data.map((s) => (
          <li key={s.slug}>
            <Link {...(s.slug === GENERAL ? { to: "/portal/$slug/general", params: { slug } } : { to: "/portal/$slug/request/$service", params: { slug, service: s.slug } })} className="flex h-full flex-col gap-1 rounded-md border border-line p-4 hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">
              <span className="font-medium"><bdi>{s.name}</bdi></span>
              {s.description && <span className="text-sm text-fg-3"><bdi>{s.description}</bdi></span>}
            </Link>
          </li>))}</ul>}
    </div>
  );
}

type Vals = Record<string, unknown>;
const str = (v: unknown) => (typeof v === "string" ? v : "");
/** A condition names a top-level field with a leading "/", else a sibling in the same row. */
const holds = (c: { field: string; in: string[] }, root: Vals, row: Vals) => c.in.includes(str(c.field.startsWith("/") ? root[c.field.slice(1)] : row[c.field]));
const shown = (f: ServiceField, root: Vals, row: Vals) => (f.visible_if ?? []).every((c) => holds(c, root, row));
const needed = (f: ServiceField, root: Vals, row: Vals) => !!f.required || (!!f.required_if && holds(f.required_if, root, row));

/** What narrows a catalog field's options: the product (the row's, else the form's) and the sibling item chosen. */
function narrow(f: ServiceField, root: Vals, row: Vals, fixed?: string) {
  const pf = f.catalog?.product_field;
  // A service that serves one product takes it from its definition, never from a field.
  const product = pf ? fixed ?? str(pf.startsWith("/") ? root[pf.slice(1)] : row[pf] ?? root[pf]) : "";
  const wf = f.catalog?.with_field;
  return { product, withCode: wf ? str(row[wf]) : "" };
}
const optionsKey = (slug: string, service: string, path: string, product: string, withCode: string) => ["customerPortal", slug, "service-options", service, path, product, withCode];
type Ctx = { slug: string; service: string; qc: QueryClient; product?: string };
const isCatalog = (f: ServiceField) => !!f.catalog && (f.type === "catalog" || f.type === "select");

function useOptions(ctx: Ctx, f: ServiceField, path: string, root: Vals, row: Vals) {
  const { product, withCode } = narrow(f, root, row, ctx.product);
  const ready = isCatalog(f) && (!f.catalog?.product_field || !!product) && (!f.catalog?.with_field || !!withCode);
  return useQuery({
    queryKey: optionsKey(ctx.slug, ctx.service, path, product, withCode),
    queryFn: () => customerPortal.serviceOptions(ctx.slug, ctx.service, path, product, withCode),
    enabled: ready, retry: false, staleTime: 5 * 60_000,
  });
}
/** The cached options of a catalog field, for what needs them outside a render (identifier rules, the submit). */
function cachedOptions(ctx: Ctx, f: ServiceField, path: string, root: Vals, row: Vals) {
  const { product, withCode } = narrow(f, root, row, ctx.product);
  return ctx.qc.getQueryData<{ data: CatalogOption[] }>(optionsKey(ctx.slug, ctx.service, path, product, withCode))?.data;
}

/** The identifiers an authorizer needs are its catalog metadata: the pattern an identifier must match ("" for any text), or null when the chosen item does not ask for it. */
function identifierRule(f: ServiceField, siblings: ServiceField[], row: Vals, options: (ref: ServiceField) => CatalogOption[] | undefined): string | null {
  const ref = siblings.find((s) => s.key === f.identifier_of);
  const chosen = ref && str(row[ref.key]);
  if (!ref || !chosen) return null;
  return options(ref)?.find((o) => o.code === chosen)?.identifiers?.[f.key] ?? null;
}
const matches = (pattern: string, value: string) => { try { return new RegExp(`^(?:${pattern})$`).test(value); } catch { return true; } };

type Scan = { ctx: Ctx; root: Vals };
/** The values to send, and the problems that need no server to find: a hidden field is dropped. */
function collect(fields: ServiceField[], row: Vals, scan: Scan, loc: string, qpath: string, errors: Record<string, string>): Vals {
  const out: Vals = {};
  const options = (ref: ServiceField) => cachedOptions(scan.ctx, ref, qpath + ref.key, scan.root, row);
  for (const f of fields) {
    if (!shown(f, scan.root, row)) continue;
    const v = row[f.key];
    const at = loc + f.key;
    if (f.type === "group") {
      const rows = Array.isArray(v) ? (v as Vals[]) : [];
      if (!rows.length && (needed(f, scan.root, row) || (f.min_rows ?? 0) > 0)) errors[at] = "required";
      if (rows.length) out[f.key] = rows.map((r, i) => collect(f.fields ?? [], r, scan, `${at}.${i}.`, `${f.key}.`, errors));
      continue;
    }
    const text = str(v).trim();
    if (f.type === "identifier") {
      const rule = identifierRule(f, fields, row, options);
      if (rule === null) continue;
      if (!text) errors[at] = "required"; else if (rule && !matches(rule, text)) errors[at] = "invalid";
    } else if (!text) {
      const none = isCatalog(f) && cachedOptions(scan.ctx, f, qpath + f.key, scan.root, row)?.length === 0; // a limitation text stands in for the select
      if (needed(f, scan.root, row) && !none) errors[at] = "required";
    }
    if (text) out[f.key] = f.type === "integer" ? Number(text) : text;
  }
  return out;
}

const ERRORS = ["required", "invalid", "invalid_cnpj", "invalid_cpf", "invalid_email", "invalid_phone", "invalid_month", "out_of_range", "unknown_option", "not_allowed", "duplicate", "too_long"] as const;
const errorKey = (code: string) => ERRORS.find((k) => k === code) ?? "invalid";
let rowSeq = 0;

function Choice({ id, value, items, onChange, invalid, describedBy, placeholder }: { id: string; value: string; items: { value: string; label: string }[]; onChange: (v: string) => void; invalid: boolean; describedBy?: string; placeholder: string }) {
  const { t } = useTranslation("public");
  const label = items.find((i) => i.value === value)?.label;
  return (
    <Picker value={value || null} items={items} onSelect={onChange} placeholder={t("portal.service.search")} emptyText={t("portal.service.no_match")} width={320}
      trigger={<button type="button" id={id} aria-haspopup="listbox" aria-invalid={invalid || undefined} aria-describedby={describedBy} className={cn(inputBase, "flex h-9 items-center justify-between gap-2 text-left", !label && "text-fg-4")}>
        <span className="truncate"><bdi>{label ?? placeholder}</bdi></span><ChevronDown className="size-3.5 shrink-0 text-fg-3 motion-reduce:transition-none" aria-hidden />
      </button>} />
  );
}

type Render = (a: { id: string; "aria-describedby"?: string; invalid: boolean }) => ReactNode;
type FieldsProps = { fields: ServiceField[]; row: Vals; onRow: (next: Vals) => void; scan: Scan; errors: Record<string, string>; loc: string; qpath: string };

function Leaf({ f, p }: { f: ServiceField; p: FieldsProps }) {
  const { t } = useTranslation("public");
  const path = p.qpath + f.key;
  const value = str(p.row[f.key]);
  // Changing the authorizer drops what was typed for the identifiers it asked for: they may not apply to the next one.
  const dependents = p.fields.filter((x) => x.type === "identifier" && x.identifier_of === f.key).map((x) => x.key);
  const set = (v: unknown) => p.onRow({ ...p.row, ...Object.fromEntries(dependents.map((k) => [k, ""])), [f.key]: v });
  const options = useOptions(p.scan.ctx, f, path, p.scan.root, p.row);
  const siblingRef = f.type === "identifier" ? p.fields.find((s) => s.key === f.identifier_of) : undefined;
  const sibling = useOptions(p.scan.ctx, siblingRef ?? f, p.qpath + (siblingRef?.key ?? f.key), p.scan.root, p.row);
  const items = isCatalog(f) ? options.data?.data.map((o) => ({ value: o.code, label: o.label })) : f.options?.map((o) => ({ value: o.value, label: o.label }));
  // A product or brand change can leave a chosen item that no longer applies.
  useEffect(() => { if (value && isCatalog(f) && options.data && options.data.data.length && !options.data.data.some((o) => o.code === value)) set(""); });
  const code = p.errors[p.loc + f.key];
  const error = code ? t(`portal.service.error.${errorKey(code)}`) : undefined;
  if (f.type === "identifier" && identifierRule(f, p.fields, p.row, () => sibling.data?.data) === null) return null;
  // A catalog the server has nothing to offer for: the form's own limitation text replaces the select.
  const limited = isCatalog(f) && options.data?.data.length === 0;
  const hint = f.help && !limited ? f.help : f.type === "month" ? t("portal.service.hint_month") : f.type === "cnpj" ? t("portal.service.hint_cnpj") : undefined;
  const text = (extra: Partial<ComponentProps<typeof TextInput>>): Render => (a) =>
    <TextInput {...a} name={f.key} autoComplete={f.sensitive ? "off" : undefined} spellCheck={false} maxLength={f.max_length} value={value} onChange={(e) => set(e.target.value)} {...extra} />;
  const control: Render = limited ? () => <p className="rounded-md border border-line bg-hover p-3 text-sm text-fg-2" role="status">{f.help || t("portal.service.no_options")}</p>
    : items ? (a) => <Choice id={a.id} value={value} items={items} onChange={set} invalid={a.invalid} describedBy={a["aria-describedby"]} placeholder={isCatalog(f) && options.isPending && options.fetchStatus === "idle" ? t("portal.service.pick_first") : t("portal.service.choose")} />
    : f.type === "long_text" ? (a) => <Textarea {...a} name={f.key} autoComplete={f.sensitive ? "off" : undefined} maxLength={f.max_length} value={value} onChange={(e) => set(e.target.value)} />
    : f.type === "integer" ? text({ inputMode: "numeric", onChange: (e) => /^\d*$/.test(e.target.value) && set(e.target.value) })
    : f.type === "cnpj" ? text({ maxLength: 18, autoCapitalize: "characters", onChange: (e) => set(e.target.value.toUpperCase()) })
    : f.type === "cpf" ? text({ inputMode: "numeric", maxLength: 14, placeholder: "000.000.000-00" })
    : f.type === "phone" ? text({ type: "tel", inputMode: "tel", maxLength: 20 })
    : f.type === "email" ? text({ type: "email", maxLength: f.max_length ?? 254 })
    : f.type === "month" ? text({ inputMode: "numeric", maxLength: 7, placeholder: "AAAA-MM" })
    : text({});
  const own = f.type === "identifier" ? sibling.data?.data.find((o) => o.code === str(p.row[f.identifier_of ?? ""]))?.identifier_labels?.[f.key] : undefined;
  const label: ReactNode = <>{own ?? f.label}{(f.type === "identifier" || needed(f, p.scan.root, p.row)) && <span aria-hidden> *</span>}</>;
  return <Field label={label} hint={hint} error={error}>{control}</Field>;
}

function Fields(p: FieldsProps) {
  return <>{p.fields.map((f) => shown(f, p.scan.root, p.row) && (f.type === "group" ? <Group key={f.key} f={f} p={p} /> : <Leaf key={f.key} f={f} p={p} />))}</>;
}

function Group({ f, p }: { f: ServiceField; p: FieldsProps }) {
  const { t } = useTranslation("public");
  const rows = (Array.isArray(p.row[f.key]) ? p.row[f.key] : []) as Vals[];
  const setRows = (next: Vals[]) => p.onRow({ ...p.row, [f.key]: next });
  const min = f.min_rows ?? 0;
  const code = p.errors[p.loc + f.key];
  if (f.view === "routing") {
    const pf = f.fields?.find((c) => c.key === "authorizer")?.catalog?.product_field;
    const product = p.scan.ctx.product ?? str(pf ? p.scan.root[pf] : "");
    const bad = Object.keys(p.errors).some((k) => k.startsWith(`${p.loc}${f.key}.`));
    return <RoutingMatrix f={f} slug={p.scan.ctx.slug} service={p.scan.ctx.service} product={product} rows={rows as never} onRows={(next) => setRows(next as Vals[])} error={code || bad ? t("portal.service.routing.invalid") : undefined} />;
  }
  return (
    <fieldset className="flex flex-col gap-3 rounded-md border border-line p-4">
      <legend className="px-1 text-sm font-medium">{f.label}{(f.required || min > 0) && <span aria-hidden> *</span>}</legend>
      {f.help && <p className="text-xs text-fg-3">{f.help}</p>}
      {rows.map((r, i) => (
        <div key={String(r.__k)} className="flex flex-col gap-3 rounded-md border border-line p-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-fg-2">{t("portal.service.row", { n: i + 1 })}</span>
            {rows.length > min && <Button type="button" variant="ghost" size="sm" icon={<Trash2 className="size-3.5" />} onClick={() => setRows(rows.filter((_, j) => j !== i))}>{t("portal.service.remove_row", { n: i + 1 })}</Button>}
          </div>
          <Fields {...p} fields={f.fields ?? []} row={r} onRow={(next) => setRows(rows.map((x, j) => (j === i ? { ...next, __k: r.__k } : x)))} loc={`${p.loc}${f.key}.${i}.`} qpath={`${f.key}.`} />
        </div>
      ))}
      {code && <p role="alert" className="text-xs text-danger-fg">{t(`portal.service.error.${errorKey(code)}`)}</p>}
      <Button type="button" variant="secondary" size="sm" className="self-start" icon={<Plus className="size-3.5" />} disabled={!!f.max_rows && rows.length >= f.max_rows} onClick={() => setRows([...rows, { __k: ++rowSeq }])}>{t("portal.service.add_row")}</Button>
    </fieldset>
  );
}

const keyFor = (slug: string, service: string) => `od:svc-key:${slug}:${service}`;
/** One key per open form, kept across a refresh so a request sent twice is one request; only the key is stored, never a value. */
function idempotencyKey(slug: string, service: string) {
  const k = keyFor(slug, service);
  let v = sessionStorage.getItem(k);
  if (!v) { v = crypto.randomUUID(); sessionStorage.setItem(k, v); }
  return v;
}
/** The top-level group rows a form starts with: a required group opens with a row. */
function initial(fields: ServiceField[]): Vals {
  return Object.fromEntries(fields.filter((f) => f.type === "group").map((f) => [f.key, Array.from({ length: Math.max(f.min_rows ?? 0, f.required ? 1 : 0) }, () => ({ __k: ++rowSeq }))]));
}

export function ServiceRequestForm({ slug, service }: { slug: string; service: string }) {
  const { t } = useTranslation("public");
  const qc = useQueryClient();
  const navigate = useNavigate();
  const form = useQuery({ queryKey: ["customerPortal", slug, "service", service], queryFn: () => customerPortal.service(slug, service), retry: false });
  const [values, setValues] = useState<Vals | null>(null);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [changed, setChanged] = useState(false);
  const [key] = useState(() => idempotencyKey(slug, service));
  const up = useUploads(slug);
  useEffect(() => { if (form.data && !values) setValues(initial(form.data.schema.fields)); }, [form.data, values]);
  const create = useMutation({
    mutationFn: (body: Parameters<typeof customerPortal.createService>[1]) => customerPortal.createService(slug, body),
    onSuccess: (ticket) => {
      sessionStorage.removeItem(keyFor(slug, service));
      void qc.invalidateQueries({ queryKey: ["customerPortal", slug, "tickets"] });
      void navigate({ to: "/portal/$slug/tickets/$ticketId", params: { slug, ticketId: ticket.id } });
    },
    onError: (e) => {
      if (!(e instanceof ApiError)) return;
      if (e.status === 422) setErrors(Object.fromEntries((e.errors ?? []).flatMap((x) => (x.location ? [[x.location.replace(/^body\.values\./, ""), x.message ?? "invalid"]] : []))));
      if (e.status === 409) { setChanged(true); void form.refetch(); }
    },
  });
  if (form.isPending) return <p>{t("portal.loading")}</p>;
  const gone = form.error instanceof ApiError && form.error.status === 404;
  if (gone || (create.error instanceof ApiError && create.error.status === 404)) return (
    <div className="mx-auto w-full max-w-xl"><Notice>{t("portal.service.gone")} <Link to="/portal/$slug/services" params={{ slug }} className={publicTextLink}>{t("portal.service.back_catalog")}</Link></Notice></div>
  );
  if (form.isError || !form.data || !values) return <Notice>{t("portal.error")}</Notice>;
  const { schema } = form.data;
  const scan: Scan = { ctx: { slug, service, qc, product: schema.product }, root: values };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (create.isPending || up.uploading) return;
    const found: Record<string, string> = {};
    const out = collect(schema.fields, values, scan, "", "", found);
    setErrors(found);
    setChanged(false);
    if (Object.keys(found).length) return;
    create.mutate({ service, version: form.data.version, idempotency_key: key, values: out, ...(up.ids.length ? { attachment_ids: up.ids } : {}) });
  };
  const failed = create.isError && !(create.error instanceof ApiError && [404, 409, 422].includes(create.error.status));
  return (
    <div className="mx-auto w-full max-w-xl">
      <Link to="/portal/$slug/services" params={{ slug }} className={`mb-5 inline-block text-sm ${publicTextLink}`}>{t("portal.service.back_catalog")}</Link>
      <h1 className="text-pretty text-2xl font-semibold"><bdi>{form.data.name}</bdi></h1>
      {form.data.description && <p className="mt-1 text-fg-3"><bdi>{form.data.description}</bdi></p>}
      <form className="mt-6 flex flex-col gap-4" onSubmit={submit} onPaste={up.onPaste} noValidate>
        {schema.notice && <p className="rounded-md border border-line bg-hover p-3 text-sm text-fg-2" role="note">{schema.notice}</p>}
        {changed && <Notice>{t("portal.service.changed")}</Notice>}
        {failed && <Notice>{t("portal.error")}</Notice>}
        {Object.keys(errors).length > 0 && <Notice>{t("portal.service.fix")}</Notice>}
        <p className="text-xs text-fg-3">{t("portal.service.required_hint")}</p>
        <Fields fields={schema.fields} row={values} onRow={setValues} scan={scan} errors={errors} loc="" qpath="" />
        <UploadBox up={up} />
        <Button variant="primary" size="lg" type="submit" loading={create.isPending} disabled={create.isPending || up.uploading}>{t("portal.service.send")}</Button>
      </form>
    </div>
  );
}
