// WhatsApp (contracts/whatsapp.md): connect a WhatsApp Business number through Meta's Cloud
// API, check and subscribe its webhook, and pull the message templates Meta approved.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Eraser, History, LogOut, MessageCircle, Play, Plus, QrCode, RefreshCw, Square, Trash2, Webhook } from "lucide-react";
import { type ChangeEvent, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Section, SettingsPage } from "@/components/layout";
import { type ItemState, IconTile, ListSkeleton, StatePill } from "@/components/settings2/bits";
import { SettingsEmpty } from "@/components/settings2/SettingsEmpty";
import { Button } from "@/components/ui/button";
import { useConfirm } from "@/components/ui/confirm";
import { CopyField } from "@/components/ui/copy-button";
import { Dialog } from "@/components/ui/dialog";
import { Field, TextInput } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { toast } from "@/components/ui/toast";
import { errorMessage } from "@/lib/api/client";
import { api } from "@/lib/api/endpoints";
import type { WhatsAppConnection, WhatsAppSessionState } from "@/lib/api/types";
import { relShort } from "@/lib/format";
import { q, qk, removeFromList, upsertInList } from "@/lib/queries";
import { atLeast, useRole } from "@/lib/session";
import { WhatsAppHealth } from "./WhatsAppHealth";

const TEMPLATE_STATUS = ["approved", "pending", "rejected"] as const;
type TemplateStatusKey = (typeof TEMPLATE_STATUS)[number];
const templateStatusKey = (status: string): TemplateStatusKey | null => {
  const key = status.toLowerCase();
  return (TEMPLATE_STATUS as readonly string[]).includes(key) ? (key as TemplateStatusKey) : null;
};
/** A template's review state as a pill: approved runs, a pending or rejected one does very little. */
const templatePill = (status: string): ItemState => {
  switch (templateStatusKey(status)) {
    case "approved":
      return "active";
    case "pending":
      return "pending";
    case "rejected":
      return "failing";
    default:
      return "disabled";
  }
};

function connectionState(c: WhatsAppConnection): { state: ItemState; key: "connected" | "error" } {
  return c.status === "error" ? { state: "failing", key: "error" } : { state: "active", key: "connected" };
}

/** A QR-paired session's state as a pill: only a live session is green, a revoked or failed one is red. */
const SESSION_PILL: Record<Exclude<WhatsAppSessionState, "">, ItemState> = {
  connected: "active",
  starting: "pending",
  awaiting_qr: "pending",
  reconnecting: "pending",
  disconnected: "disabled",
  stopped: "disabled",
  unknown: "disabled",
  revoked: "failing",
  failed: "failing",
};
const sessionPill = (state: WhatsAppSessionState | undefined): ItemState => (state ? SESSION_PILL[state] : "disabled");

export default function WhatsApp() {
  const { t } = useTranslation("settingsWhatsapp");
  const role = useRole();
  const admin = atLeast(role, "admin");
  const qc = useQueryClient();
  const confirm = useConfirm();
  const { data: connections, isLoading } = useQuery(q.whatsappConnections());
  const { data: providers } = useQuery({ ...q.whatsappProviders(), enabled: admin });
  const [connecting, setConnecting] = useState(false);
  const hasConnections = !!connections?.length;
  // Templates belong to Meta's Cloud API: the section shows only while a Meta number is connected.
  const hasMeta = !!connections?.some((c) => c.provider !== "tefway");
  const { data: templates, isLoading: templatesLoading } = useQuery({ ...q.whatsappTemplates(), enabled: hasMeta });
  const rows = useMemo(() => [...(templates ?? [])].sort((a, b) => a.name.localeCompare(b.name) || a.language.localeCompare(b.language)), [templates]);

  const test = useMutation({
    mutationFn: api.whatsapp.test,
    onSuccess: (row) => {
      upsertInList(qc, qk.whatsappConnections, row);
      if (row.status === "connected") toast.success(t("connections.tested"));
      else toast.info(t("connections.testedAttention"));
    },
    onError: (e) => toast.error(e, t("connections.testError")),
  });
  const subscribe = useMutation({
    mutationFn: api.whatsapp.subscribe,
    onSuccess: (row) => {
      upsertInList(qc, qk.whatsappConnections, row);
      toast.success(t("connections.subscribed"));
    },
    onError: (e) => toast.error(e, t("connections.subscribeError")),
  });
  const disconnect = useMutation({
    mutationFn: api.whatsapp.disconnect,
    onSuccess: (_, id) => {
      removeFromList(qc, qk.whatsappConnections, id);
      void qc.invalidateQueries({ queryKey: qk.of("whatsapp", "templates") });
      toast.success(t("connections.disconnected"));
    },
    onError: (e) => toast.error(e, t("connections.disconnectError")),
  });
  const sync = useMutation({
    mutationFn: () => api.whatsapp.syncTemplates(),
    onSuccess: (res) => {
      void qc.invalidateQueries({ queryKey: qk.of("whatsapp", "templates") });
      if (res.synced) toast.success(t("templates.syncedCount", { count: res.synced }));
      else toast.success(t("templates.synced"));
    },
    onError: (e) => toast.error(e, t("templates.syncError")),
  });

  const add = admin && (
    <Button variant="primary" icon={<Plus />} onClick={() => setConnecting(true)}>
      {t("add")}
    </Button>
  );

  return (
    <SettingsPage wide title={t("title")} description={t("description")} actions={hasConnections ? add : undefined}>
      <Section flush title={t("connections.title")} description={t("connections.description")}>
        {isLoading ? (
          <ListSkeleton rows={2} />
        ) : !hasConnections ? (
          <SettingsEmpty
            art="settings"
            title={t("connections.emptyTitle")}
            description={t("connections.emptyBody")}
            action={add}
            tips={[
              { label: t("connections.tipChat"), icon: <MessageCircle /> },
              { label: t("connections.tipWindow"), icon: <RefreshCw /> },
              { label: t("connections.tipTemplates"), icon: <Webhook /> },
            ]}
            className="min-h-[260px]"
          />
        ) : (
          <div className="divide-y divide-line-soft">
            {connections.map((c) => {
              const state = connectionState(c);
              return (
                <div key={c.id} className="px-4 py-3.5" data-testid="whatsapp-connection">
                  <div className="flex items-start gap-3">
                    <IconTile tone="green">
                      <MessageCircle />
                    </IconTile>
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-[13px] font-medium">{c.name}</span>
                        {c.display_phone_number && <span className="mono text-[12px] text-fg-2">{c.display_phone_number}</span>}
                        {c.provider === "tefway" ? (
                          <>
                            <StatePill state="disabled">{t("connections.providerTefway")}</StatePill>
                            <SessionPill c={c} admin={admin} />
                          </>
                        ) : (
                          <StatePill state={state.state}>{t(`connections.status.${state.key}`)}</StatePill>
                        )}
                      </div>
                      {c.last_error && <p className="mt-1 text-[12px] leading-[18px] text-danger-fg">{c.last_error}</p>}
                      <p className="mt-0.5 text-[12px] text-fg-3">
                        {c.verified_name && c.verified_name !== c.name ? `${t("connections.verifiedName", { name: c.verified_name })} · ` : ""}
                        {c.last_event_at ? t("connections.lastEvent", { when: relShort(c.last_event_at) }) : t("connections.noEventYet")}
                      </p>
                      {admin && c.webhook_url && (
                        <div className="mt-2 max-w-[560px]">
                          <p className="mb-1 text-[11.5px] text-fg-4">{t("connections.webhook")}</p>
                          <CopyField value={c.webhook_url} />
                        </div>
                      )}
                    </div>
                    {admin && c.provider === "tefway" && <TefwayControls c={c} />}
                    {admin && c.provider !== "tefway" && (
                      <div className="flex shrink-0 flex-wrap justify-end gap-1.5">
                        <Button icon={<RefreshCw />} loading={test.isPending && test.variables === c.id} onClick={() => test.mutate(c.id)}>
                          {t("connections.test")}
                        </Button>
                        <Button
                          square
                          icon={<Webhook />}
                          aria-label={t("connections.subscribeLabel", { name: c.name })}
                          loading={subscribe.isPending && subscribe.variables === c.id}
                          onClick={() => subscribe.mutate(c.id)}
                        />
                        <Button
                          variant="danger"
                          square
                          icon={<Trash2 />}
                          aria-label={t("connections.disconnectLabel", { name: c.name })}
                          onClick={() => confirm.show(t("connections.disconnectBody", { name: c.name }), () => disconnect.mutateAsync(c.id), { title: t("connections.disconnectTitle"), confirmLabel: t("connections.disconnect"), danger: true })}
                        />
                      </div>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </Section>

      {hasMeta && (
        <Section
          flush
          title={t("templates.title")}
          description={t("templates.description")}
          actions={
            admin && (
              <Button icon={<RefreshCw />} loading={sync.isPending} onClick={() => sync.mutate()}>
                {t("templates.sync")}
              </Button>
            )
          }
        >
          {templatesLoading ? (
            <ListSkeleton rows={3} />
          ) : !rows.length ? (
            <SettingsEmpty
              art="settings"
              ghost={false}
              title={t("templates.emptyTitle")}
              description={t("templates.emptyBody")}
              className="min-h-[220px]"
            />
          ) : (
            <div>
              <div className="flex items-center gap-3 border-b border-line-soft px-4 py-1.5 text-[11px] font-medium text-fg-4">
                <span className="min-w-0 flex-1">{t("templates.name")}</span>
                <span className="w-16 shrink-0">{t("templates.language")}</span>
                <span className="hidden w-24 shrink-0 sm:block">{t("templates.category")}</span>
                <span className="w-[86px] shrink-0">{t("templates.status")}</span>
              </div>
              <div className="divide-y divide-line-soft">
                {rows.map((x) => {
                  const status = templateStatusKey(x.status);
                  return (
                    <div key={x.id} className="flex items-center gap-3 px-4 py-2.5">
                      <span className="min-w-0 flex-1 truncate text-[13px]">{x.name}</span>
                      <span className="mono w-16 shrink-0 truncate text-[11.5px] text-fg-3">{x.language}</span>
                      <span className="hidden w-24 shrink-0 truncate text-[11.5px] text-fg-3 sm:block">{x.category}</span>
                      <span className="w-[86px] shrink-0">
                        <StatePill state={templatePill(x.status)}>{status ? t(`templates.statusLabel.${status}`) : x.status}</StatePill>
                      </span>
                    </div>
                  );
                })}
              </div>
            </div>
          )}
        </Section>
      )}

      {connecting && <ConnectDialog tefway={!!providers?.tefway} onClose={() => setConnecting(false)} />}
      {admin && <WhatsAppHealth />}
    </SettingsPage>
  );
}

/** Connect a number with the credentials an admin copies from the Meta app. */
function ConnectDialog({ tefway, onClose }: { tefway: boolean; onClose: () => void }) {
  const { t } = useTranslation("settingsWhatsapp");
  const qc = useQueryClient();
  // Meta's Cloud API is always offered; a QR-paired Tefway WhatsApp session only when the instance has the provider.
  const [provider, setProvider] = useState<"meta" | "tefway">("meta");
  const qr = provider === "tefway";
  const { data: brands } = useQuery(q.brands());
  const [name, setName] = useState("");
  const [brandId, setBrandId] = useState("");
  const [apiVersion, setApiVersion] = useState("");
  const [credentials, setCredentials] = useState({ phone_number_id: "", waba_id: "", access_token: "", app_secret: "", verify_token: "" });
  const [error, setError] = useState("");
  // "Default brand" is the empty value: the number joins the workspace's default brand.
  const brandOptions = [{ value: "", label: t("connect.defaultBrand") }, ...(brands ?? []).map((b) => ({ value: b.id, label: b.name }))];
  const save = useMutation({
    mutationFn: () =>
      qr
        ? api.whatsapp.connectTefway({ name: name.trim() || undefined, brand_id: brandId || undefined })
        : api.whatsapp.connect({
        name: name.trim() || undefined,
        brand_id: brandId || undefined,
        credentials: {
          ...credentials,
          verify_token: credentials.verify_token.trim() || undefined,
          api_version: apiVersion.trim() || undefined,
        },
      }),
    onSuccess: (row) => {
      upsertInList(qc, qk.whatsappConnections, row);
      toast.success(t("connect.connected", { name: row.name }));
      onClose();
    },
    onError: (e) => setError(errorMessage(e, t("connect.error"))),
  });
  const valid = qr || [credentials.phone_number_id, credentials.waba_id, credentials.access_token, credentials.app_secret].every((v) => v.trim());
  const set = (key: keyof typeof credentials) => (e: ChangeEvent<HTMLInputElement>) => setCredentials((old) => ({ ...old, [key]: e.target.value }));
  return (
    <Dialog
      open
      onOpenChange={(open) => !open && onClose()}
      title={t("connect.title")}
      description={qr ? t("connect.descriptionTefway") : t("connect.description")}
      footer={
        <>
          <Button onClick={onClose}>{t("connect.cancel")}</Button>
          <Button variant="primary" disabled={!valid} loading={save.isPending} onClick={() => save.mutate()}>
            {t("connect.submit")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        {tefway && (
          <Field label={t("connect.provider")}>
            {({ id }) => (
              <Select
                id={id}
                value={provider}
                onChange={(v) => setProvider(v === "tefway" ? "tefway" : "meta")}
                options={[
                  { value: "meta", label: t("connect.providerMeta") },
                  { value: "tefway", label: t("connect.providerTefway") },
                ]}
              />
            )}
          </Field>
        )}
        <Field label={t("connect.name")} hint={t("connect.nameHint")}>
          {(props) => <TextInput {...props} autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />}
        </Field>
        <Field label={t("connect.brand")} hint={t("connect.brandHint")} optional>
          {({ id }) => <Select id={id} value={brandId} onChange={setBrandId} options={brandOptions} placeholder={t("connect.defaultBrand")} />}
        </Field>
        {qr && <p className="text-[12px] leading-[18px] text-fg-3">{t("connect.tefwayNote")}</p>}
        {!qr && (
          <>
        <Field label={t("connect.phoneNumberId")}>
          {(props) => <TextInput {...props} autoComplete="off" spellCheck={false} className="mono" value={credentials.phone_number_id} onChange={set("phone_number_id")} />}
        </Field>
        <Field label={t("connect.wabaId")}>
          {(props) => <TextInput {...props} autoComplete="off" spellCheck={false} className="mono" value={credentials.waba_id} onChange={set("waba_id")} />}
        </Field>
        <Field label={t("connect.accessToken")} hint={t("connect.accessTokenHint")}>
          {(props) => (
            <TextInput {...props} type="password" autoComplete="new-password" spellCheck={false} className="mono" value={credentials.access_token} onChange={set("access_token")} />
          )}
        </Field>
        <Field label={t("connect.appSecret")} hint={t("connect.appSecretHint")}>
          {(props) => (
            <TextInput {...props} type="password" autoComplete="new-password" spellCheck={false} className="mono" value={credentials.app_secret} onChange={set("app_secret")} />
          )}
        </Field>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("connect.verifyToken")} hint={t("connect.verifyTokenHint")} optional>
            {(props) => <TextInput {...props} autoComplete="off" spellCheck={false} className="mono" value={credentials.verify_token} onChange={set("verify_token")} />}
          </Field>
          <Field label={t("connect.apiVersion")} hint={t("connect.apiVersionHint")} optional>
            {(props) => <TextInput {...props} autoComplete="off" spellCheck={false} className="mono" placeholder="v26.0" value={apiVersion} onChange={(e) => setApiVersion(e.target.value)} />}
          </Field>
        </div>
          </>
        )}
        {error && <p className="text-[12px] text-danger-fg">{error}</p>}
      </div>
    </Dialog>
  );
}

/** A QR-paired session's state, polled while it is coming up and slowly otherwise. */
function useSession(c: WhatsAppConnection, enabled: boolean) {
  return useQuery({
    ...q.whatsappSession(c.id),
    enabled,
    refetchInterval: (query) => {
      const s = query.state.data?.state ?? c.session_state;
      return s === "starting" || s === "awaiting_qr" ? 4000 : 30_000;
    },
  });
}

function SessionPill({ c, admin }: { c: WhatsAppConnection; admin: boolean }) {
  const { t } = useTranslation("settingsWhatsapp");
  const { data } = useSession(c, admin);
  const state = data?.state ?? c.session_state ?? "";
  return (
    <>
      <StatePill state={sessionPill(state)}>{state ? t(`session.state.${state}`) : t("session.state.stopped")}</StatePill>
      {data && !data.provider_reachable && <span className="text-[11.5px] text-danger-fg">{t("session.unreachable")}</span>}
    </>
  );
}

/** Start, show the QR, stop, log out, check history and delete: the lifecycle of a QR-paired session. */
function TefwayControls({ c }: { c: WhatsAppConnection }) {
  const { t } = useTranslation("settingsWhatsapp");
  const qc = useQueryClient();
  const confirm = useConfirm();
  const [qrOpen, setQrOpen] = useState(false);
  const { data: session } = useSession(c, true);
  const state = session?.state ?? c.session_state ?? "";
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: qk.whatsappSession(c.id) });
    void qc.invalidateQueries({ queryKey: qk.whatsappConnections });
  };
  const start = useMutation({
    mutationFn: () => api.whatsapp.startSession(c.id),
    onSuccess: (s) => {
      refresh();
      toast.success(t("session.started"));
      if (s.state === "awaiting_qr") setQrOpen(true);
    },
    onError: (e) => toast.error(e, t("session.startError")),
  });
  const stop = useMutation({
    mutationFn: () => api.whatsapp.stopSession(c.id),
    onSuccess: () => {
      refresh();
      toast.success(t("session.stopped"));
    },
    onError: (e) => toast.error(e, t("session.stopError")),
  });
  const logout = useMutation({
    mutationFn: () => api.whatsapp.logoutSession(c.id),
    onSuccess: () => {
      refresh();
      toast.success(t("session.loggedOut"));
    },
    onError: (e) => toast.error(e, t("session.logoutError")),
  });
  const reconcile = useMutation({
    mutationFn: () => api.whatsapp.reconcile(c.id),
    onSuccess: () => {
      refresh();
      toast.success(t("session.reconcileQueued"));
    },
    onError: (e) => toast.error(e, t("session.reconcileError")),
  });
  const deleteSession = useMutation({
    mutationFn: () => api.whatsapp.deleteSession(c.id),
    onSuccess: () => {
      removeFromList(qc, qk.whatsappConnections, c.id);
      toast.success(t("session.deleted"));
    },
    onError: (e) => toast.error(e, t("session.deleteError")),
  });
  const assign = useMutation({
    mutationFn: () => api.whatsapp.assignInstance(c.id),
    onSuccess: () => {
      refresh();
      toast.success(t("session.assigned"));
    },
    onError: (e) => toast.error(e, t("session.assignError")),
  });
  const running = state === "connected" || state === "awaiting_qr" || state === "starting" || state === "reconnecting";
  // A parked session has no provider instance yet: nothing else works until an admin assigns one.
  if (c.needs_instance)
    return (
      <div className="flex shrink-0 flex-wrap items-center justify-end gap-2">
        <span className="max-w-[260px] text-right text-[12px] text-fg-3">{t("session.needsInstance")}</span>
        <Button loading={assign.isPending} onClick={() => assign.mutate()}>
          {t("session.assign")}
        </Button>
      </div>
    );
  return (
    <div className="flex shrink-0 flex-wrap justify-end gap-1.5">
      {!running && (
        <Button icon={<Play />} loading={start.isPending} onClick={() => start.mutate()}>
          {state === "revoked" ? t("session.reconnect") : t("session.start")}
        </Button>
      )}
      {state === "awaiting_qr" && (
        <Button icon={<QrCode />} onClick={() => setQrOpen(true)}>
          {t("session.showQr")}
        </Button>
      )}
      {running && (
        <Button icon={<Square />} loading={stop.isPending} onClick={() => stop.mutate()}>
          {t("session.stop")}
        </Button>
      )}
      <Button square icon={<History />} aria-label={t("session.reconcileLabel", { name: c.name })} loading={reconcile.isPending || c.reconcile_status === "running"} onClick={() => reconcile.mutate()} />
      <Button
        square
        icon={<LogOut />}
        aria-label={t("session.logoutLabel", { name: c.name })}
        onClick={() => confirm.show(t("session.logoutBody", { name: c.name }), () => logout.mutateAsync(), { title: t("session.logoutTitle"), confirmLabel: t("session.logout"), danger: true })}
      />
      <Button
        variant="danger"
        square
        icon={<Eraser />}
        aria-label={t("session.deleteLabel", { name: c.name })}
        onClick={() => confirm.show(t("session.deleteBody", { name: c.name }), () => deleteSession.mutateAsync(), { title: t("session.deleteTitle"), confirmLabel: t("session.delete"), danger: true })}
      />
      {qrOpen && <QrDialog c={c} onClose={() => setQrOpen(false)} />}
    </div>
  );
}

const PNG_DATA_URL = /^data:image\/png;base64,[A-Za-z0-9+/=]+$/;

/** The pairing QR: read from the server on each poll, kept in memory only and never cached. */
function QrDialog({ c, onClose }: { c: WhatsAppConnection; onClose: () => void }) {
  const { t } = useTranslation("settingsWhatsapp");
  const qc = useQueryClient();
  const { data, error, isLoading } = useQuery({
    queryKey: qk.whatsappQr(c.id),
    queryFn: () => api.whatsapp.qr(c.id),
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchInterval: 5000,
  });
  const { data: session } = useSession(c, true);
  // Paired: the QR is spent, so close and refresh the connection.
  const paired = session?.state === "connected";
  useEffect(() => {
    if (!paired) return;
    void qc.invalidateQueries({ queryKey: qk.whatsappConnections });
    onClose();
  }, [paired, qc, onClose]);
  const ok = data && PNG_DATA_URL.test(data.qr);
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t("qr.title")} description={t("qr.description")} footer={<Button onClick={onClose}>{t("qr.close")}</Button>}>
      <div className="flex min-h-[260px] flex-col items-center justify-center gap-3" data-testid="whatsapp-qr">
        {isLoading ? (
          <p className="text-[12.5px] text-fg-3">{t("qr.loading")}</p>
        ) : ok ? (
          <img src={data.qr} alt={t("qr.alt")} className="size-[240px] rounded-md border border-line-soft bg-white p-2" />
        ) : (
          <p className="text-[12.5px] text-fg-3">{error ? errorMessage(error, t("qr.unavailable")) : t("qr.unavailable")}</p>
        )}
        <p className="max-w-[320px] text-center text-[12px] text-fg-3">{t("qr.steps")}</p>
      </div>
    </Dialog>
  );
}
