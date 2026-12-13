import { useTranslation } from "react-i18next";
import { statusTone, tone } from "@/lib/tones";

/** A ticket's status as a soft tinted pill, in the customer's words. */
export function StatusChip({ status }: { status: string }) {
  const { t } = useTranslation("public");
  const hue = Object.hasOwn(statusTone, status) ? statusTone[status as keyof typeof statusTone] : "gray";
  return <span className={`shrink-0 rounded px-2 py-1 text-xs font-medium ${tone[hue].chip}`}>{t(`portal.status.${status}`, { defaultValue: status.replaceAll("_", " ") })}</span>;
}
