import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useMatches, useParams, useRouterState } from "@tanstack/react-router";
import { useEffect, useRef, useState, useSyncExternalStore, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { Turnstile, useTurnstileSiteKey, type TurnstileHandle } from "@/components/auth/Turnstile";
import { Notice } from "@/components/auth/parts";
import { LanguageSwitcher, usePublicLocale } from "@/components/help/locale";
import { EmptyState } from "@/components/ui/empty";
import { Button } from "@/components/ui/button";
import { TextInput, Textarea } from "@/components/ui/input";
import type { CustomerAttachment, CustomerMessage } from "@/lib/customerPortal/types";
import { customerPortal, refreshCustomer, customerIdentityVersion, subscribeCustomerIdentity } from "@/lib/customerPortal/client";
import { fullDate, relLong } from "@/lib/format";
import { isApiError } from "@/lib/api/client";
import { config } from "@/lib/config";
import { MAX_FILES, MAX_FILE_BYTES, NewRequest } from "./PortalNewRequest";
import { PortalNav } from "./portal/PortalChrome";
import { PortalHome } from "./portal/PortalHome";
import { ServiceCatalog, ServiceRequestForm } from "./portal/PortalServices";
import { StatusChip } from "./portal/StatusChip";
import "@/components/help/help.css";

const publicTextLink = "text-fg-2 underline underline-offset-4 hover:text-fg focus-visible:rounded-sm focus-visible:shadow-[0_0_0_3px_var(--focus)]";

export default function CustomerPortal() {
  const identity = useSyncExternalStore(subscribeCustomerIdentity, customerIdentityVersion);
  const { slug = "", ticketId, service } = useParams({ strict: false }) as { slug?: string; ticketId?: string; service?: string };
  const path = useRouterState({ select: (s) => s.location.pathname });
  const matches = useMatches();
  const resetToken = matches.map((m) => (m.context as { portalResetToken?: string }).portalResetToken).find((v) => v !== undefined) ?? "";
  const mode = path.endsWith("/forgot") ? "forgot" : path.endsWith("/reset") ? "reset" : path.endsWith("/new") ? "new" : path.endsWith("/services") ? "services" : service ? "service" : ticketId ? "detail" : path.endsWith("/tickets") ? "list" : "home";
  const { data: brand, isPending, isError } = useQuery({ queryKey: ["customerPortal", "config", slug], queryFn: () => customerPortal.config(slug), retry: false });
  const { locale, loaded } = usePublicLocale(brand?.locale, !isPending, !!brand?.locale_fixed);
  const { t } = useTranslation("public");
  const [signedIn, setSignedIn] = useState(false);
  const [checking, setChecking] = useState(true);
  const [logoutError, setLogoutError] = useState(false);
  useEffect(() => { let alive = true; setSignedIn(false); setChecking(true); void refreshCustomer(slug).catch(() => false).then((ok) => { if (alive) { setSignedIn(ok); setChecking(false); } }); return () => { alive = false; }; }, [slug]);
  useEffect(() => { document.title = brand?.title ? `${t("portal.title")} · ${brand.title}` : t("portal.title"); const meta = document.createElement("meta"); meta.name = "robots"; meta.content = "noindex, nofollow"; document.head.append(meta); return () => meta.remove(); }, [brand, t]);
  const base = `/portal/${encodeURIComponent(slug)}`;
  const accent = /^#[0-9a-f]{6}$/i.test(brand?.color ?? "") ? brand?.color : undefined;
  const signOut = () => void customerPortal.logout(slug).then(() => window.location.assign(`${base}?signed_out=1`)).catch(() => setLogoutError(true));
  const ready = loaded && !isPending && !isError && !!brand;
  const needsAuth = mode === "forgot" || mode === "reset" || (!signedIn && !checking && mode !== "home");
  const body = !loaded || isPending ? <p>{t("portal.loading")}</p>
    : isError || !brand ? <Notice>{t("portal.unavailable")}</Notice>
    : needsAuth ? <AuthForm key={mode} slug={slug} authMode={brand.auth_mode ?? "local"} mode={mode === "forgot" || mode === "reset" ? mode : "login"} resetToken={resetToken} onLogin={() => { setChecking(false); setSignedIn(true); }} />
    : checking ? <p>{t("portal.loading")}</p>
    : mode === "detail" && ticketId ? <Ticket key={`${slug}:${ticketId}:${identity}`} slug={slug} id={ticketId} />
    : mode === "services" ? <ServiceCatalog key={`${slug}:${identity}`} slug={slug} />
    : mode === "service" && service ? <ServiceRequestForm key={`${slug}:${service}:${identity}`} slug={slug} service={service} />
    : mode === "new" ? <NewRequest key={`${slug}:${identity}`} slug={slug} />
    : mode === "list" ? <TicketList key={`${slug}:${identity}`} slug={slug} helpURL={brand.help_url} />
    : <PortalHome key={`${slug}:${identity}`} slug={slug} helpURL={brand.help_url} signedIn={signedIn} />;
  return <div data-public-page className="ph-no-capture flex min-h-dvh flex-col bg-surface px-4">
    <header className="mx-auto flex w-full max-w-5xl flex-wrap items-center justify-between gap-x-6 gap-y-2 border-b border-line py-3">
      <a href={base} className="flex items-center gap-2 font-semibold text-fg">{brand?.logo_url && <img src={brand.logo_url} alt="" width={128} height={32} className="max-h-8 max-w-32 object-contain" />}<bdi style={{ color: accent }}>{brand?.title}</bdi></a>
      {ready && <PortalNav slug={slug} helpURL={brand.help_url} current={mode === "home" ? "home" : mode === "list" || mode === "detail" ? "list" : mode === "new" ? "new" : "other"} signedIn={signedIn} onSignOut={signOut} />}
    </header>
    <main className="mx-auto flex w-full max-w-5xl flex-1 flex-col py-8">{logoutError && <Notice>{t("portal.error")}</Notice>}{body}</main>
    <footer className="mx-auto flex w-full max-w-5xl flex-wrap items-center justify-between gap-2 border-t border-line py-4 text-xs text-fg-3"><span>{t("portal.powered_by", { product: config.productName })}</span>{!brand?.locale_fixed && <LanguageSwitcher current={locale} />}</footer>
  </div>;
}
// The customer's way in through the brand's identity provider: the API starts it and brings them back here.
const ssoStart = (slug: string) => `${config.apiUrl}/v1/public/help/${encodeURIComponent(slug)}/portal/sso/start?redirect_to=${encodeURIComponent(window.location.pathname)}`;
const SSO_ERRORS = ["email_unverified", "unknown_customer", "blocked", "relink_required", "transient_name_id", "identity_revoked", "access_denied", "provider_unavailable", "rate_limited"] as const;
const ssoReason = (code: string) => SSO_ERRORS.find((known) => known === code) ?? "generic";
/** A query parameter the portal reads once, then drops from the address: `sso_error`, the code the
 * provider sign-in came back with, and `signed_out`, set by Sign out so the page does not go straight back to the provider. */
function useOnceParam(name: string): string {
  const [value] = useState(() => new URLSearchParams(window.location.search).get(name) ?? "");
  useEffect(() => {
    if (!value) return;
    const url = new URL(window.location.href);
    url.searchParams.delete(name);
    window.history.replaceState(window.history.state, "", url);
  }, [name, value]);
  return value;
}
function SsoSignIn({ slug, error, auto, primary = false }: { slug: string; error: string; auto: boolean; primary?: boolean }) {
  const { t } = useTranslation("public");
  // A portal that takes only the provider goes straight there, unless it just sent the customer back with a reason
  // or the customer just signed out.
  const going = auto && !error;
  useEffect(() => { if (going) window.location.assign(ssoStart(slug)); }, [going, slug]);
  return going ? <p className="mt-6 text-fg-3" role="status">{t("portal.loading")}</p> : <>
    {error && <Notice className="mt-6">{t(`portal.sso_error.${ssoReason(error)}`)}</Notice>}
    <Button variant={primary ? "primary" : "secondary"} size="lg" className="mt-6 w-full" onClick={() => window.location.assign(ssoStart(slug))}>{t("portal.sso")}</Button>
  </>;
}
export function AuthForm({ slug, authMode = "local", mode, resetToken, onLogin }: { slug: string; authMode?: "local" | "oidc" | "local_and_oidc"; mode: "login" | "forgot" | "reset"; resetToken: string; onLogin: () => void }) {
  const { t } = useTranslation("public");
  const base = `/portal/${encodeURIComponent(slug)}`;
  const [email, setEmail] = useState(""); const [password, setPassword] = useState(""); const [captcha, setCaptcha] = useState<string | null>(null); const [sent, setSent] = useState(false); const [weak, setWeak] = useState(false); const [error, setError] = useState(""); const [pending, setPending] = useState(false);
  const siteKey = useTurnstileSiteKey(); const turnstile = useRef<TurnstileHandle>(null);
  const ssoError = useOnceParam("sso_error");
  const signedOut = useOnceParam("signed_out") !== "";
  async function submit(e: FormEvent) { e.preventDefault(); setError(""); setPending(true); try {
    if (mode === "login") { const result = await customerPortal.login(slug, email.trim(), password, captcha ?? undefined); if (result.change_password) setWeak(true); else onLogin(); }
    else if (mode === "forgot") { await customerPortal.forgot(slug, email.trim(), captcha ?? undefined); setSent(true); }
    else { await customerPortal.reset(slug, resetToken, password, captcha ?? undefined); setSent(true); }
  } catch (err) { turnstile.current?.reset(); setError(isApiError(err, "weak_password") ? t("portal.weak_password") : isApiError(err, "invalid_token") ? t("portal.invalid_link") : t("portal.error")); } finally { setPending(false); } }
  if (authMode === "oidc") return <div className="mx-auto w-full max-w-sm py-8"><h1 className="text-pretty text-2xl font-semibold text-fg">{t("portal.login")}</h1><SsoSignIn slug={slug} error={ssoError} auto={!signedOut} primary /></div>;
  return <div className="mx-auto w-full max-w-sm py-8"><h1 className="text-pretty text-2xl font-semibold text-fg">{t(`portal.${mode}`)}</h1>
    {authMode === "local_and_oidc" && mode === "login" && <><SsoSignIn slug={slug} error={ssoError} auto={false} /><div className="mt-6 flex items-center gap-3 text-xs text-fg-3" aria-hidden><span className="h-px flex-1 bg-line" />{t("portal.or")}<span className="h-px flex-1 bg-line" /></div></>}
    {mode === "reset" && !resetToken ? <Notice>{t("portal.invalid_link")} <a href={`${base}/forgot`} className={publicTextLink}>{t("portal.get_link")}</a></Notice> : weak ? <p className="mt-4 text-fg-3">{t("portal.password_change")} <a className={publicTextLink} href={`${base}/forgot`}>{t("portal.get_link")}</a></p> : sent ? <div className="mt-4"><p className="text-fg-3" role="status">{t(mode === "forgot" ? "portal.email_sent" : "portal.reset_done")}</p><a className={`mt-4 inline-block ${publicTextLink}`} href={base}>{t("portal.back_login")}</a></div> : <form className="mt-6 flex flex-col gap-4" onSubmit={(e) => void submit(e)}>
      {error && <Notice>{error}</Notice>}
      {mode !== "reset" && <label className="text-sm font-medium">{t("portal.email")}<TextInput className="mt-1.5" type="email" name="email" autoComplete="email" spellCheck={false} required value={email} onChange={(e) => setEmail(e.target.value)} /></label>}
      {mode !== "forgot" && <label className="text-sm font-medium">{t("portal.password")}<TextInput className="mt-1.5" type="password" name="password" autoComplete={mode === "reset" ? "new-password" : "current-password"} required value={password} onChange={(e) => setPassword(e.target.value)} /></label>}
      <Turnstile ref={turnstile} onToken={setCaptcha} action={mode === "login" ? "login" : "password_reset"} />
      <Button variant="primary" size="lg" type="submit" loading={pending} disabled={pending || (!!siteKey && !captcha) || (mode === "reset" && !resetToken)}>{t(`portal.${mode}_action`)}</Button>
      {mode === "login" && <a className={`text-sm ${publicTextLink}`} href={`${base}/forgot`}>{t("portal.forgot_link")}</a>}
      {mode !== "login" && <a className={`text-sm ${publicTextLink}`} href={base}>{t("portal.back_login")}</a>}
    </form>}</div>;
}
const STATUSES = ["open", "pending", "on_hold", "solved", "closed"] as const;
const chip = "rounded-full border px-3 py-1 text-xs font-medium focus-visible:shadow-[0_0_0_3px_var(--focus)] ";
export function TicketList({ slug, helpURL }: { slug: string; helpURL: string }) {
  const { t } = useTranslation("public"); const [cursor, setCursor] = useState<string>();
  const [q, setQ] = useState(""); const [status, setStatus] = useState<string>("all");
  const tickets = useQuery({ queryKey: ["customerPortal", slug, "tickets", cursor], queryFn: () => customerPortal.tickets(slug, cursor), retry: false });
  // The server pages by cursor; search and the status filter narrow the page on screen.
  const needle = q.trim().toLowerCase().replace(/^#/, "");
  const rows = (tickets.data?.data ?? []).filter((k) => (status === "all" || k.status === status) && (!needle || k.subject.toLowerCase().includes(needle) || String(k.number).includes(needle)));
  return <><div className="flex flex-wrap items-center justify-between gap-4"><h1 className="text-pretty text-2xl font-semibold">{t("portal.requests")}</h1><div className="flex gap-2"><Link to="/portal/$slug/services" params={{ slug }} className="inline-flex h-9 items-center rounded-md border border-line px-3.5 text-sm font-medium hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">{t("portal.service.request")}</Link><Link to="/portal/$slug/new" params={{ slug }} className="inline-flex h-9 items-center rounded-md bg-inverse px-3.5 text-sm font-medium text-inverse-fg hover:opacity-90 active:opacity-75 focus-visible:shadow-[0_0_0_3px_var(--focus)]">{t("portal.new_request")}</Link></div></div>
    {tickets.isPending ? <p className="mt-6">{t("portal.loading")}</p> : tickets.isError ? <Notice className="mt-6">{t("portal.error")}</Notice> : !tickets.data.data.length ? <EmptyState compact art="inbox" title={t("portal.empty")} action={<a className={publicTextLink} href={helpURL}>{t("portal.help_center")}</a>} /> : <>
      <div className="mt-5 flex flex-wrap items-center gap-3">
        <input type="search" value={q} onChange={(e) => setQ(e.target.value)} aria-label={t("portal.list.search")} placeholder={t("portal.list.search")} className="h-9 w-full max-w-xs rounded-md border border-line bg-surface px-3 text-sm placeholder:text-fg-3 focus-visible:outline-none focus-visible:shadow-[0_0_0_3px_var(--focus)]" />
        <div role="group" aria-label={t("portal.list.filter")} className="flex flex-wrap gap-1.5">{(["all", ...STATUSES] as const).map((s) => <button key={s} type="button" aria-pressed={status === s} onClick={() => setStatus(s)} className={chip + (status === s ? "border-fg bg-inverse text-inverse-fg" : "border-line text-fg-2 hover:bg-hover")}>{s === "all" ? t("portal.list.all") : t(`portal.status.${s}`)}</button>)}</div>
      </div>
      {!rows.length ? <p className="mt-6 text-fg-3" role="status">{t("portal.list.no_match")}</p> : <div className="mt-4 border-y border-line">{rows.map((ticket) => <Link key={ticket.id} to="/portal/$slug/tickets/$ticketId" params={{ slug, ticketId: ticket.id }} className="flex items-center gap-4 border-b border-line py-3.5 last:border-0 hover:bg-hover focus-visible:relative focus-visible:z-10 focus-visible:shadow-[0_0_0_3px_var(--focus)]"><span className="mono w-14 shrink-0 tabular-nums text-fg-3">#{ticket.number}</span><span className="min-w-0 flex-1 break-words"><bdi>{ticket.subject}</bdi></span><span className="hidden w-28 shrink-0 text-right text-xs text-fg-3 sm:block" title={fullDate(ticket.updated_at)}>{t("portal.list.updated", { when: relLong(ticket.updated_at) })}</span><StatusChip status={ticket.status} /></Link>)}</div>}</>}
    {tickets.data?.next_cursor && <Button className="mt-4 self-start" variant="secondary" onClick={() => setCursor(tickets.data.next_cursor ?? undefined)}>{t("portal.next")}</Button>}</>;
}
/** The files of a message: a picture shows small, anything else is a link with its size. The links expire, so a reload signs fresh ones. */
function Files({ files }: { files?: CustomerAttachment[] }) {
  const { t } = useTranslation("public");
  if (!files?.length) return null;
  return <ul aria-label={t("portal.attachments")} className="mt-3 flex flex-wrap gap-2">{files.map((f) => <li key={f.id}><a href={f.url} target="_blank" rel="noopener noreferrer" className="flex items-center gap-2 rounded-md border border-line p-1.5 pr-3 text-sm hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">{f.content_type.startsWith("image/") ? <img src={f.url} alt="" className="size-12 rounded-sm object-cover" /> : null}<span className="max-w-48 truncate"><bdi>{f.filename}</bdi></span></a></li>)}</ul>;
}
type Picked = { key: string; name: string; state: "uploading" | "done" | "error"; id?: string };
let pickSeq = 0;
function Message({ m, you, team }: { m: Pick<CustomerMessage, "direction" | "body_text" | "created_at" | "attachments">; you: string; team: string }) {
  const mine = m.direction === "inbound";
  return <article className={`rounded-md border p-4 ${mine ? "border-line bg-hover" : "border-line"}`}><div className="mb-2 flex items-center gap-2 text-xs text-fg-2"><span className="font-medium text-fg">{mine ? you : team}</span><span aria-hidden>·</span><time dateTime={m.created_at}>{fullDate(m.created_at)}</time></div><p className="whitespace-pre-wrap break-words">{m.body_text}</p><Files files={m.attachments} /></article>;
}
export function Ticket({ slug, id }: { slug: string; id: string }) {
  const { t } = useTranslation("public"); const qc = useQueryClient(); const [body, setBody] = useState(""); const [cursor, setCursor] = useState<string>(); const [sentReplies, setSentReplies] = useState<CustomerMessage[]>([]);
  const [picked, setPicked] = useState<Picked[]>([]); const [fileNote, setFileNote] = useState(""); const picker = useRef<HTMLInputElement>(null);
  const ticket = useQuery({ queryKey: ["customerPortal", slug, "ticket", id], queryFn: () => customerPortal.ticket(slug, id), retry: false });
  const messages = useQuery({ queryKey: ["customerPortal", slug, "messages", id, cursor], queryFn: () => customerPortal.messages(slug, id, cursor), retry: false });
  const uploading = picked.some((p) => p.state === "uploading");
  const ids = picked.flatMap((p) => (p.state === "done" && p.id ? [p.id] : []));
  const reply = useMutation({ mutationFn: () => customerPortal.reply(slug, id, body, ids), onSuccess: (message) => { setBody(""); setPicked([]); setSentReplies((current) => [...current, message]); void qc.invalidateQueries({ queryKey: ["customerPortal", slug] }); } });
  const add = (files: File[]) => {
    setFileNote("");
    const room = MAX_FILES - picked.filter((p) => p.state !== "error").length;
    if (files.length > room) setFileNote(t("portal.reply_files.limit", { count: MAX_FILES }));
    for (const file of files.slice(0, Math.max(room, 0))) {
      const key = String(++pickSeq);
      if (file.size > MAX_FILE_BYTES) { setPicked((c) => [...c, { key, name: file.name, state: "error" }]); setFileNote(t("portal.reply_files.too_big")); continue; }
      setPicked((c) => [...c, { key, name: file.name || "file", state: "uploading" }]);
      customerPortal.upload(slug, file).then((up) => setPicked((c) => c.map((p) => (p.key === key ? { ...p, state: "done", id: up.id } : p))), () => { setPicked((c) => c.map((p) => (p.key === key ? { ...p, state: "error" } : p))); setFileNote(t("portal.reply_files.failed")); });
    }
  };
  const k = ticket.data;
  return <div className="mx-auto w-full max-w-3xl"><Link to="/portal/$slug/tickets" params={{ slug }} className={`mb-5 inline-block text-sm ${publicTextLink}`}>{t("portal.back_requests")}</Link>{ticket.isError || messages.isError ? <Notice>{t("portal.error")}</Notice> : ticket.isPending || messages.isPending ? <p>{t("portal.loading")}</p> : <>
    <h1 className="text-pretty break-words text-2xl font-semibold"><bdi>{k?.subject}</bdi></h1>
    {k && <p className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-fg-3"><span className="mono tabular-nums">#{k.number}</span><StatusChip status={k.status} /><span title={fullDate(k.updated_at)}>{t("portal.list.updated", { when: relLong(k.updated_at) })}</span></p>}
    <div className="my-6 flex flex-1 flex-col gap-3">{messages.data.data.length === 0 && sentReplies.length === 0 && <p className="py-4 text-fg-3">{t("portal.no_messages")}</p>}{messages.data.data.map((m) => <Message key={m.id} m={m} you={t("portal.you")} team={t("portal.team")} />)}{sentReplies.filter((sent) => !messages.data.data.some((message) => message.id === sent.id)).map((sent) => <Message key={sent.id} m={sent} you={t("portal.you")} team={t("portal.team")} />)}{messages.data.next_cursor && <Button variant="secondary" className="self-start" onClick={() => setCursor(messages.data.next_cursor ?? undefined)}>{t("portal.next")}</Button>}</div>
    <form className="sticky bottom-0 flex flex-col gap-2 border-t border-line bg-surface pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))]" onSubmit={(e) => { e.preventDefault(); reply.mutate(); }}><label htmlFor="portal-reply" className="text-sm font-medium">{t("portal.reply")}</label><Textarea id="portal-reply" name="body" maxLength={10000} value={body} onChange={(e) => setBody(e.target.value)} />
      {picked.length > 0 && <ul className="flex flex-wrap gap-2" aria-label={t("portal.attachments")}>{picked.map((p) => <li key={p.key} className={`flex items-center gap-1.5 rounded-md border px-2 py-1 text-sm ${p.state === "error" ? "border-danger text-danger-fg" : "border-line"}`}><span className="max-w-40 truncate"><bdi>{p.name}</bdi></span>{p.state === "uploading" && <span className="text-xs text-fg-3">{t("portal.reply_files.uploading")}</span>}<button type="button" aria-label={t("portal.reply_files.remove", { name: p.name })} onClick={() => setPicked((c) => c.filter((x) => x.key !== p.key))} className="rounded-sm px-1 text-fg-3 hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">×</button></li>)}</ul>}
      {fileNote && <p className="text-sm text-fg-3" role="status">{fileNote}</p>}{reply.isError && <Notice>{t("portal.error")}</Notice>}
      <div className="flex items-center justify-between gap-2"><input ref={picker} type="file" multiple hidden onChange={(e) => { add([...(e.target.files ?? [])]); e.target.value = ""; }} /><Button type="button" variant="secondary" onClick={() => picker.current?.click()}>{t("portal.reply_files.attach")}</Button><Button variant="primary" type="submit" disabled={!body.trim() || reply.isPending || uploading}>{t("portal.send")}</Button></div></form></>}</div>;
}
