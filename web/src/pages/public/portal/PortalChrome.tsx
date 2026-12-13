// The help center's frame for the customer portal: one header for the FAQ and the customer's own
// requests, so they read as one place. The theme choice is the one the help center already keeps (`od-theme`).

import { Link } from "@tanstack/react-router";
import { Monitor, Moon, Sun } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useTheme, type ThemePref } from "@/lib/theme";
import { cn } from "@/lib/cn";

const NEXT: Record<ThemePref, ThemePref> = { light: "dark", dark: "system", system: "light" };
const ICON = { light: Sun, dark: Moon, system: Monitor } as const;

export function ThemeToggle() {
  const { t } = useTranslation("public");
  const { pref, setTheme } = useTheme();
  const Icon = ICON[pref];
  return (
    <button type="button" onClick={() => setTheme(NEXT[pref])} aria-label={t("portal.theme.label", { value: t(`portal.theme.${pref}`) })}
      title={t(`portal.theme.${pref}`)} className="inline-flex size-9 items-center justify-center rounded-md text-fg-3 hover:bg-hover hover:text-fg focus-visible:shadow-[0_0_0_3px_var(--focus)]">
      <Icon className="size-4" aria-hidden />
    </button>
  );
}

const navItem = "inline-flex h-9 items-center rounded-md px-3 text-sm text-fg-2 hover:bg-hover hover:text-fg focus-visible:shadow-[0_0_0_3px_var(--focus)] aria-[current=page]:bg-hover aria-[current=page]:font-medium aria-[current=page]:text-fg";

export function PortalNav({ slug, helpURL, current, signedIn, onSignOut }: { slug: string; helpURL: string; current: "home" | "list" | "new" | "other"; signedIn: boolean; onSignOut: () => void }) {
  const { t } = useTranslation("public");
  return (
    <nav aria-label={t("portal.nav.label")} className="flex flex-wrap items-center gap-1">
      <Link to="/portal/$slug" params={{ slug }} className={navItem} aria-current={current === "home" ? "page" : undefined}>{t("portal.nav.home")}</Link>
      {helpURL && <a href={helpURL} className={navItem}>{t("portal.nav.help")}</a>}
      <Link to="/portal/$slug/tickets" params={{ slug }} className={navItem} aria-current={current === "list" ? "page" : undefined}>{t("portal.nav.tickets")}</Link>
      <Link to="/portal/$slug/new" params={{ slug }} aria-current={current === "new" ? "page" : undefined}
        className={cn(navItem, "bg-inverse text-inverse-fg hover:bg-inverse hover:text-inverse-fg hover:opacity-90 active:opacity-75 aria-[current=page]:bg-inverse aria-[current=page]:text-inverse-fg")}>{t("portal.nav.new")}</Link>
      <ThemeToggle />
      {signedIn
        ? <button type="button" onClick={onSignOut} className={navItem}>{t("portal.sign_out")}</button>
        : <Link to="/portal/$slug/tickets" params={{ slug }} className={navItem}>{t("portal.nav.sign_in")}</Link>}
    </nav>
  );
}
