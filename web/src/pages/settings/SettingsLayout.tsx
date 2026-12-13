import { useTranslation } from "react-i18next";
import type navigation from "@/i18n/locales/en/navigation.json";
import { atLeast, useRole } from "@/lib/session";
import { useQuery } from "@tanstack/react-query";
import { q } from "@/lib/queries";
import { Link, Outlet, useRouterState } from "@tanstack/react-router";
import { useNavigate } from "@tanstack/react-router";
import { Select } from "@/components/ui/select";
import { cn } from "@/lib/cn";
import { motion } from "motion/react";
import {
  FileText,
  AtSign,
  Bell,
  BookOpen,
  Bot,
  ClipboardCheck,
  ClipboardList,
  FlaskConical,
  LayoutDashboard,
  Building2,
  Cable,
  CreditCard,
  Gauge,
  Import as ImportIcon,
  Inbox,
  KeyRound,
  Layers,
  ListChecks,
  MessageCircle,
  MessageSquareShare,
  Phone,
  MessageSquareText,
  MessagesSquare,
  PanelsTopLeft,
  Palette,
  Repeat,
  Plug,
  Route,
  Shield,
  SlidersHorizontal,
  Shuffle,
  Sparkles,
  Clock,
  Tag,
  Trash2,
  Wrench,
  User,
  Users,
  UsersRound,
  Webhook,
  Workflow,
  Smile,
  Keyboard,
  LayoutPanelLeft,
  ScrollText,
} from "lucide-react";
import { Fragment, useRef, type ReactNode } from "react";
import { BrandMark } from "@/components/settings2/teams";
import { settingsListed, useSettingsAccess } from "@/lib/settingsAccess";
import { SettingsSearch } from "@/components/settings2/SettingsSearch";
import { useFindOnPage } from "@/lib/appSearch/find";

type NavPath =
  | "/settings/profile"
  | "/settings/security"
  | "/settings/notifications"
  | "/settings/agent-to-agent"
  | "/settings/workspaces"
  | "/settings/shortcuts"
  | "/settings/workspace"
  | "/settings/members"
  | "/settings/teams"
  | "/settings/pages"
  | "/settings/mailboxes"
  | "/settings/support-channels"
  | "/settings/phone"
  | "/settings/whatsapp"
  | "/settings/service-requests"
  | "/settings/mail-accounts"
  | "/settings/mail-categories"
  | "/settings/mail-follow-ups"
  | "/settings/brands"
  | "/settings/email-design"
  | "/settings/routing"
  | "/settings/tags"
  | "/settings/custom-fields"
  | "/settings/assignment"
  | "/settings/triage"
  | "/settings/business-hours"
  | "/settings/saved-replies"
  | "/settings/views"
  | "/settings/sla"
  | "/settings/automations"
  | "/settings/api-keys"
  | "/settings/ai-clients"
  | "/settings/webhooks"
  | "/settings/audit-log"
  | "/settings/trash"
  | "/settings/billing"
  | "/settings/ai"
  | "/settings/ai/agent"
  | "/settings/ai/behaviour"
  | "/settings/ai/bots"
  | "/settings/ai/knowledge"
  | "/settings/ai/procedures"
  | "/settings/ai/tools"
  | "/settings/ai/playground"
  | "/settings/ai/tests"
  | "/settings/integrations"
  | "/settings/import";

const groups: { title: keyof typeof navigation.groups; items: { to: NavPath; label: keyof typeof navigation.settings; icon: ReactNode }[] }[] = [
  {
    title: "account",
    items: [
      { to: "/settings/profile", label: "profile", icon: <User /> },
      { to: "/settings/security", label: "security", icon: <Shield /> },
      { to: "/settings/notifications", label: "notifications", icon: <Bell /> },
      { to: "/settings/agent-to-agent", label: "agentToAgent", icon: <MessagesSquare /> },
      { to: "/settings/workspaces", label: "workspaces", icon: <LayoutPanelLeft /> },
      { to: "/settings/shortcuts", label: "shortcuts", icon: <Keyboard /> },
    ],
  },
  {
    title: "workspace",
    items: [
      { to: "/settings/workspace", label: "general", icon: <Building2 /> },
      { to: "/settings/members", label: "members", icon: <Users /> },
      { to: "/settings/teams", label: "teams", icon: <UsersRound /> },
      { to: "/settings/pages", label: "pages", icon: <FileText /> },
      { to: "/settings/billing", label: "planAndBilling", icon: <CreditCard /> },
      { to: "/settings/ai", label: "ai", icon: <Bot /> },
      { to: "/settings/integrations", label: "integrations", icon: <Plug /> },
      { to: "/settings/import", label: "import", icon: <ImportIcon /> },
    ],
  },
  {
    title: "inbox",
    items: [
      { to: "/settings/tags", label: "labels", icon: <Tag /> },
      { to: "/settings/custom-fields", label: "customFields", icon: <SlidersHorizontal /> },
      { to: "/settings/assignment", label: "assignment", icon: <Shuffle /> },
      { to: "/settings/triage", label: "triage", icon: <Sparkles /> },
      { to: "/settings/business-hours", label: "businessHours", icon: <Clock /> },
      { to: "/settings/saved-replies", label: "savedReplies", icon: <MessageSquareText /> },
      { to: "/settings/views", label: "views", icon: <Layers /> },
      { to: "/settings/sla", label: "slaPolicies", icon: <Gauge /> },
      { to: "/settings/automations", label: "automations", icon: <Workflow /> },
      { to: "/settings/service-requests", label: "serviceRequests", icon: <ClipboardList /> },
    ],
  },
  {
    title: "channels",
    items: [
      { to: "/settings/mailboxes", label: "mailboxes", icon: <Inbox /> },
      { to: "/settings/phone", label: "phone", icon: <Phone /> },
      { to: "/settings/whatsapp", label: "whatsapp", icon: <MessageCircle /> },
      { to: "/settings/support-channels", label: "supportChannels", icon: <MessageSquareShare /> },
      { to: "/settings/mail-accounts", label: "mailAccounts", icon: <AtSign /> },
      { to: "/settings/mail-categories", label: "mailCategories", icon: <PanelsTopLeft /> },
      { to: "/settings/mail-follow-ups", label: "mailFollowUps", icon: <Repeat /> },
      { to: "/settings/routing", label: "routing", icon: <Route /> },
      { to: "/settings/brands", label: "brandsAndWidgets", icon: <MessageCircle /> },
      { to: "/settings/email-design", label: "emailDesign", icon: <Palette /> },
    ],
  },
  {
    title: "aiAgent",
    items: [
      { to: "/settings/ai/agent", label: "overview", icon: <LayoutDashboard /> },
      { to: "/settings/ai/bots", label: "bots", icon: <Smile /> },
      { to: "/settings/ai/behaviour", label: "behaviour", icon: <SlidersHorizontal /> },
      { to: "/settings/ai/knowledge", label: "knowledge", icon: <BookOpen /> },
      { to: "/settings/ai/procedures", label: "procedures", icon: <ScrollText /> },
      { to: "/settings/ai/tools", label: "tools", icon: <Wrench /> },
      { to: "/settings/ai/playground", label: "playground", icon: <FlaskConical /> },
      { to: "/settings/ai/tests", label: "tests", icon: <ClipboardCheck /> },
    ],
  },
  {
    title: "developers",
    items: [
      { to: "/settings/api-keys", label: "apiKeys", icon: <KeyRound /> },
      { to: "/settings/ai-clients", label: "aiClients", icon: <Cable /> },
      { to: "/settings/webhooks", label: "webhooks", icon: <Webhook /> },
    ],
  },
  {
    title: "admin",
    items: [
      { to: "/settings/audit-log", label: "auditLog", icon: <ListChecks /> },
      { to: "/settings/trash", label: "trash", icon: <Trash2 /> },
    ],
  },
];

/** The pages listed for the reader (lib/settingsAccess.ts, which settings search reads too). */
function useVisibleGroups() {
  const access = useSettingsAccess();
  return groups.map((g) => ({ ...g, items: g.items.filter((i) => settingsListed(i.to, access)) })).filter((g) => g.items.length > 0);
}

/** With a second brand, each brand is listed under Brands (contracts/teams.md). */
function useBrandItems() {
  const admin = atLeast(useRole(), "admin");
  const { data } = useQuery({ ...q.brands(), enabled: admin, retry: false });
  if (!data || data.length < 2) return [];
  return [...data].sort((a, b) => Number(b.is_default) - Number(a.is_default) || a.position - b.position);
}

export default function SettingsLayout() {
  const { t } = useTranslation("navigation");
  const groups = useVisibleGroups();
  const brands = useBrandItems();
  const all = groups.flatMap((g) => g.items);
  const path = useRouterState({ select: (s) => s.location.pathname });
  const navigate = useNavigate();
  const activeBrand = brands.find((b) => path === `/settings/brands/${b.id}` || path.startsWith(`/settings/brands/${b.id}/`))?.id;
  // The longest matching entry wins, so /settings/ai/tools is Tools, not AI.
  const current = all
    .filter((i) => path === i.to || path.startsWith(`${i.to}/`))
    .sort((a, b) => b.to.length - a.to.length)[0]?.to;
  // A setting search opened (#find=): shown and highlighted once the page renders it.
  const content = useRef<HTMLDivElement>(null);
  useFindOnPage(content);

  return (
    <div className="flex min-h-0 flex-1 flex-col md:flex-row">
      <nav aria-label={t("titles.settings")} className="hidden w-[232px] shrink-0 overflow-y-auto border-r border-line px-2.5 pb-6 pt-4 md:block">
        <SettingsSearch className="mb-3">
          {groups.map((g, gi) => (
            <div key={g.title} className={gi ? "mt-4" : undefined}>
              <div className="label-caps px-2 pb-1">{t(`groups.${g.title}`)}</div>
              <div className="flex flex-col gap-px">
                {g.items.map((i) => {
                  const active = current === i.to && !(i.to === "/settings/brands" && activeBrand);
                  return (
                    <Fragment key={i.to}>
                    <Link
                      key={i.to}
                      to={i.to}
                      aria-current={active ? "page" : undefined}
                      className={cn(
                        "group relative flex h-7 items-center gap-2.5 rounded-md px-2 text-[12.5px] outline-none transition-colors focus-visible:shadow-[0_0_0_2px_var(--focus)] [&_svg]:relative [&_svg]:z-10 [&_svg]:size-[14px] [&_svg]:shrink-0",
                        active ? "font-medium text-fg [&_svg]:text-fg-2" : "text-fg-2 hover:bg-hover hover:text-fg [&_svg]:text-fg-4 hover:[&_svg]:text-fg-3",
                      )}
                    >
                      {active && (
                        <motion.span
                          layoutId="settings-active"
                          className="absolute inset-0 rounded-md bg-active"
                          transition={{ type: "spring", stiffness: 520, damping: 42 }}
                        />
                      )}
                      {i.icon}
                      <span className="relative z-10 truncate">{t(`settings.${i.label}`)}</span>
                    </Link>
                    {i.to === "/settings/brands" &&
                      brands.map((b) => {
                        const on = activeBrand === b.id;
                        return (
                          <Link
                            key={b.id}
                            to="/settings/brands/$brandId"
                            params={{ brandId: b.id }}
                            search={{}}
                            aria-current={on ? "page" : undefined}
                            className={cn(
                              "relative ml-[22px] flex h-7 items-center gap-2 rounded-md px-2 text-[12.5px] outline-none transition-colors focus-visible:shadow-[0_0_0_2px_var(--focus)]",
                              on ? "font-medium text-fg" : "text-fg-3 hover:bg-hover hover:text-fg",
                            )}
                          >
                            {on && (
                              <motion.span
                                layoutId="settings-active"
                                className="absolute inset-0 rounded-md bg-active"
                                transition={{ type: "spring", stiffness: 520, damping: 42 }}
                              />
                            )}
                            <BrandMark brand={b} size="xs" className="relative z-10" />
                            <span className="relative z-10 truncate">{b.name}</span>
                          </Link>
                        );
                      })}
                    </Fragment>
                  );
                })}
              </div>
            </div>
          ))}
        </SettingsSearch>
      </nav>

      <div className="flex flex-col gap-2 border-b border-line px-4 py-2 md:hidden">
        <SettingsSearch collapse />
        <Select
          aria-label={t("settingsPage")}
          value={current}
          onChange={(v) => void navigate({ to: v })}
          options={all.map((i) => ({ value: i.to, label: t(`settings.${i.label}`) }))}
        />
      </div>

      <div ref={content} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div key={current ?? path} className="flex min-h-full flex-col animate-rise-in">
          <Outlet />
        </div>
      </div>
    </div>
  );
}
