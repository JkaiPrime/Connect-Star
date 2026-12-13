// The portal's home: search the knowledge base, browse its topics and featured articles, and, once
// signed in, the customer's recent requests. Everything shown is public help-center data or the
// customer's own tickets; nothing is invented (no popularity figures).

import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { BookOpen, Search } from "lucide-react";
import { useTranslation } from "react-i18next";
import { customerPortal } from "@/lib/customerPortal/client";
import { relLong } from "@/lib/format";
import { StatusChip } from "./StatusChip";

export function PortalHome({ slug, helpURL, signedIn }: { slug: string; helpURL: string; signedIn: boolean }) {
  const { t } = useTranslation("public");
  const help = useQuery({ queryKey: ["customerPortal", "config", slug, "help"], queryFn: () => customerPortal.help(slug), retry: false });
  const recent = useQuery({ queryKey: ["customerPortal", slug, "tickets", "recent"], queryFn: () => customerPortal.tickets(slug), enabled: signedIn, retry: false });
  const base = helpURL.replace(/\/$/, "");
  return (
    <div className="flex flex-col gap-10">
      <section aria-labelledby="portal-home-title" className="flex flex-col items-center gap-4 py-6 text-center">
        <h1 id="portal-home-title" className="text-pretty text-3xl font-semibold tracking-tight">{t("portal.home.title")}</h1>
        <p className="max-w-xl text-fg-3">{t("portal.home.subtitle")}</p>
        {base && (
          <form action={`${base}/search`} method="get" role="search" className="relative w-full max-w-xl">
            <Search className="pointer-events-none absolute left-3.5 top-1/2 size-4 -translate-y-1/2 text-fg-3" aria-hidden />
            <input type="search" name="q" required aria-label={t("portal.home.search")} placeholder={t("portal.home.search")}
              className="h-11 w-full rounded-md border border-line bg-surface pl-10 pr-3 text-base text-fg placeholder:text-fg-3 focus-visible:outline-none focus-visible:shadow-[0_0_0_3px_var(--focus)]" />
          </form>
        )}
      </section>

      {help.data && help.data.collections.length > 0 && (
        <section aria-labelledby="portal-topics">
          <h2 id="portal-topics" className="mb-3 text-sm font-semibold text-fg-2">{t("portal.home.topics")}</h2>
          <ul className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {help.data.collections.map((c) => (
              <li key={c.id}>
                <a href={`${base}/c/${encodeURIComponent(c.slug)}`} className="flex h-full flex-col gap-1 rounded-md border border-line p-4 hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">
                  <span className="flex items-center gap-2 font-medium"><BookOpen className="size-4 text-fg-3" aria-hidden /><bdi>{c.name}</bdi></span>
                  {c.description && <span className="line-clamp-2 text-sm text-fg-3"><bdi>{c.description}</bdi></span>}
                  <span className="mt-auto pt-2 text-xs text-fg-3">{t("portal.home.articles", { count: c.article_count })}</span>
                </a>
              </li>
            ))}
          </ul>
        </section>
      )}

      {help.data && help.data.featured.length > 0 && (
        <section aria-labelledby="portal-featured">
          <h2 id="portal-featured" className="mb-3 text-sm font-semibold text-fg-2">{t("portal.home.featured")}</h2>
          <ul className="divide-y divide-line border-y border-line">
            {help.data.featured.map((a) => (
              <li key={a.id}>
                <a href={`${base}${a.path}`} className="block py-3 hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">
                  <span className="font-medium"><bdi>{a.title}</bdi></span>
                  {a.excerpt && <span className="mt-0.5 line-clamp-1 block text-sm text-fg-3"><bdi>{a.excerpt}</bdi></span>}
                </a>
              </li>
            ))}
          </ul>
        </section>
      )}

      <section aria-labelledby="portal-recent" className="rounded-md border border-line p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 id="portal-recent" className="font-semibold">{signedIn ? t("portal.home.recent") : t("portal.home.cant_find")}</h2>
            <p className="text-sm text-fg-3">{signedIn ? t("portal.home.recent_hint") : t("portal.home.cant_find_hint")}</p>
          </div>
          <div className="flex gap-2">
            <Link to="/portal/$slug/services" params={{ slug }} className="inline-flex h-9 items-center rounded-md border border-line px-3.5 text-sm font-medium hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">{t("portal.service.request")}</Link>
            <Link to="/portal/$slug/new" params={{ slug }} className="inline-flex h-9 items-center rounded-md bg-inverse px-3.5 text-sm font-medium text-inverse-fg hover:opacity-90 active:opacity-75 focus-visible:shadow-[0_0_0_3px_var(--focus)]">{t("portal.new_request")}</Link>
            <Link to="/portal/$slug/tickets" params={{ slug }} className="inline-flex h-9 items-center rounded-md border border-line px-3.5 text-sm font-medium hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">{t("portal.nav.tickets")}</Link>
          </div>
        </div>
        {signedIn && recent.data && recent.data.data.length > 0 && (
          <ul className="mt-4 divide-y divide-line border-t border-line">
            {recent.data.data.slice(0, 5).map((k) => (
              <li key={k.id}>
                <Link to="/portal/$slug/tickets/$ticketId" params={{ slug, ticketId: k.id }} className="flex items-center justify-between gap-4 py-3 hover:bg-hover focus-visible:shadow-[0_0_0_3px_var(--focus)]">
                  <span className="min-w-0 flex-1 truncate"><span className="mono tabular-nums text-fg-3">#{k.number}</span> <bdi>{k.subject}</bdi></span>
                  <span className="hidden text-xs text-fg-3 sm:inline">{relLong(k.updated_at)}</span>
                  <StatusChip status={k.status} />
                </Link>
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}
