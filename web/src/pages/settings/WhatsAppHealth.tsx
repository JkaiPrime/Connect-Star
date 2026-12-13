// Settings > WhatsApp > Pendências: what the WhatsApp provider still owes or holds, so an admin finds
// stranded work without database access. Failed deliveries are queued again; a provider session
// kept after its connection was removed is retried (safe) or, as an owner-level choice, discarded.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Section } from "@/components/layout";
import { Button } from "@/components/ui/button";
import { useConfirm } from "@/components/ui/confirm";
import { toast } from "@/components/ui/toast";
import { api } from "@/lib/api/endpoints";
import { relShort } from "@/lib/format";
import { qk } from "@/lib/queries";

export function WhatsAppHealth() {
  const { t } = useTranslation("settingsWhatsapp");
  const qc = useQueryClient();
  const confirm = useConfirm();
  const events = useQuery({ queryKey: qk.of("whatsapp", "events"), queryFn: api.whatsapp.events, refetchInterval: 30_000 });
  const cleanups = useQuery({ queryKey: qk.of("whatsapp", "cleanups"), queryFn: api.whatsapp.sessionCleanups, refetchInterval: 30_000 });
  const refresh = () => void qc.invalidateQueries({ queryKey: qk.of("whatsapp") });
  const retryEvent = useMutation({ mutationFn: api.whatsapp.retryEvent, onSuccess: () => { refresh(); toast.success(t("health.queued")); }, onError: (e) => toast.error(e, t("health.error")) });
  const retryCleanup = useMutation({ mutationFn: api.whatsapp.retryCleanup, onSuccess: () => { refresh(); toast.success(t("health.queued")); }, onError: (e) => toast.error(e, t("health.error")) });
  const discard = useMutation({ mutationFn: api.whatsapp.discardCleanup, onSuccess: () => { refresh(); toast.success(t("health.discarded")); }, onError: (e) => toast.error(e, t("health.error")) });
  const failed = events.data?.failed ?? [];
  const kept = cleanups.data?.data ?? [];
  const pending = events.data?.counts.pending ?? 0;
  const clean = !failed.length && !kept.length && !pending;
  if (events.isPending && cleanups.isPending) return null;
  return (
    <Section title={t("health.title")} description={t("health.description")}>
      {clean ? <p className="text-[13px] text-fg-3" role="status">{t("health.clean")}</p> : (
        <div className="flex flex-col gap-5">
          {pending > 0 && <p className="text-[13px] text-fg-2" role="status">{t("health.pending", { count: pending })}</p>}
          {failed.length > 0 && (
            <div>
              <h3 className="mb-1 text-[13px] font-medium">{t("health.failedTitle", { count: failed.length })}</h3>
              <p className="mb-2 text-[12.5px] text-fg-3">{t("health.failedBody")}</p>
              <ul className="divide-y divide-line-soft rounded-md border border-line-soft">
                {failed.map((f) => (
                  <li key={f.id} className="flex items-center justify-between gap-3 px-3 py-2">
                    <span className="min-w-0 text-[12.5px]"><span className="text-fg-3">{relShort(f.received_at)}</span> <span className="break-words">{f.error}</span></span>
                    <Button loading={retryEvent.isPending && retryEvent.variables === f.id} onClick={() => retryEvent.mutate(f.id)}>{t("health.retry")}</Button>
                  </li>
                ))}
              </ul>
            </div>
          )}
          {kept.length > 0 && (
            <div>
              <h3 className="mb-1 text-[13px] font-medium">{t("health.keptTitle", { count: kept.length })}</h3>
              <p className="mb-2 text-[12.5px] text-fg-3">{t("health.keptBody")}</p>
              <ul className="divide-y divide-line-soft rounded-md border border-line-soft">
                {kept.map((k) => (
                  <li key={k.session_id} className="flex flex-wrap items-center justify-between gap-3 px-3 py-2">
                    <span className="min-w-0 text-[12.5px]"><span className="mono text-fg-3">{k.session_id.slice(0, 12)}</span> · {t("health.attempts", { count: k.attempts })}{k.last_error && <span className="block break-words text-fg-3">{k.last_error}</span>}</span>
                    <span className="flex gap-1.5">
                      <Button loading={retryCleanup.isPending && retryCleanup.variables === k.session_id} onClick={() => retryCleanup.mutate(k.session_id)}>{t("health.retry")}</Button>
                      <Button variant="danger" onClick={() => confirm.show(t("health.discardBody"), () => discard.mutateAsync(k.session_id), { title: t("health.discardTitle"), confirmLabel: t("health.discard"), danger: true })}>{t("health.discard")}</Button>
                    </span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      )}
    </Section>
  );
}
