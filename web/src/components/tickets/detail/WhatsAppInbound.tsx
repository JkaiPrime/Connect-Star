import { useMutation, useQueryClient } from "@tanstack/react-query";
import { AlertCircle, RotateCw, Users } from "lucide-react";
import { useTranslation } from "react-i18next";
import type { Message, WhatsAppDeliveryMeta } from "@/lib/api/types";
import { api } from "@/lib/api/endpoints";
import { qk } from "@/lib/queries";
import { atLeast, useRole } from "@/lib/session";
import { tone } from "@/lib/tones";
import { cn } from "@/lib/cn";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { toast } from "@/components/ui/toast";

/** What a WhatsApp message carries besides its words: who wrote it in a group, the message it
 *  answers, and where its file is (pending, or failed with a reason an agent can act on). */
export function WhatsAppInbound({ m }: { m: Message }) {
  const { t } = useTranslation("inbox");
  const meta = m.delivery_meta as WhatsAppDeliveryMeta | undefined;
  if (m.direction !== "inbound" || !meta || (!meta.group && !meta.reply_to && !meta.media)) return null;
  const { group, reply_to: reply, media } = meta;
  const author = group ? group.name || group.participant : "";
  return (
    <div className="mb-1.5 flex flex-col gap-1.5">
      {group && (
        <span className="flex min-w-0 items-center gap-1.5 text-[11.5px] text-fg-3" data-ph-mask>
          <Users className="size-3 shrink-0 text-fg-4" />
          <span className="min-w-0 truncate font-medium text-fg-2">{author}</span>
          {group.name && group.participant && <span className="mono shrink-0 text-fg-4">{group.participant}</span>}
        </span>
      )}
      {reply && (
        <a
          href={`#m-${reply.message_id}`}
          className="block max-w-[420px] truncate border-l-2 border-line-strong pl-2 text-[12px] text-fg-3 outline-none hover:text-fg focus-visible:shadow-[0_0_0_2px_var(--focus)]"
          data-ph-mask
        >
          <span className="mr-1.5 font-medium">{t(reply.direction === "outbound" ? "message.replyContext.team" : "message.replyContext.customer")}</span>
          {reply.excerpt}
        </a>
      )}
      {media && media.state !== "stored" && <MediaState m={m} media={media} />}
    </div>
  );
}

function MediaState({ m, media }: { m: Message; media: NonNullable<WhatsAppDeliveryMeta["media"]> }) {
  const { t } = useTranslation("inbox");
  const qc = useQueryClient();
  const role = useRole();
  const retry = useMutation({
    mutationFn: () => api.whatsapp.retryMedia(m.id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: qk.messages(m.ticket_id), exact: true });
      toast.success(t("message.media.retrying"));
    },
    onError: (e) => toast.error(e),
  });
  if (media.state === "pending")
    return (
      <span role="status" className="flex items-center gap-1.5 text-[11.5px] text-fg-3">
        <Spinner className="size-3" /> {t("message.media.pending")}
      </span>
    );
  return (
    <span className="flex flex-wrap items-center gap-2">
      <span className={cn("inline-flex h-5 items-center gap-1.5 rounded-sm px-1.5 text-[11px] font-medium", tone.amber.chip)} role="alert">
        <AlertCircle className="size-3" />
        {t("message.media.failed")}
      </span>
      <span className="text-[11.5px] text-fg-3">{t(`message.media.reason.${media.reason ?? "unavailable"}`)}</span>
      {atLeast(role, "agent") && media.reason !== "too_large" && media.reason !== "refused" && (
        <Button size="xs" variant="secondary" icon={<RotateCw className="size-3" />} disabled={retry.isPending} onClick={() => retry.mutate()}>
          {t("message.media.retry")}
        </Button>
      )}
    </span>
  );
}
