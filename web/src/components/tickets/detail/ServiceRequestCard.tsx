// The structured request behind a ticket (contracts/service-requests.md): labelled values and
// group tables as the customer sent them, sensitive ones masked. Revealing them is an explicit,
// audited act; the values live in this component's mutation only and go when it hides or closes.

import { useMutation, useQuery } from "@tanstack/react-query";
import { ChevronDown, Eye, EyeOff } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { toast } from "@/components/ui/toast";
import { ApiError } from "@/lib/api/client";
import { api } from "@/lib/api/endpoints";
import { cn } from "@/lib/cn";
import { q } from "@/lib/queries";

export function ServiceRequestCard({ ticketId }: { ticketId: string }) {
  const { t } = useTranslation("serviceRequests");
  const { data } = useQuery(q.ticketServiceRequest(ticketId));
  const [open, setOpen] = useState(true);
  const [denied, setDenied] = useState(false);
  // gcTime 0: the revealed values are not kept by the mutation cache once nothing shows them.
  const reveal = useMutation({
    mutationFn: () => api.serviceRequests.reveal(ticketId),
    gcTime: 0,
    onError: (e) => (e instanceof ApiError && e.status === 404 ? setDenied(true) : toast.error(e)),
  });
  useEffect(() => () => reveal.reset(), [ticketId]); // eslint-disable-line react-hooks/exhaustive-deps
  if (!data) return null;

  const values = reveal.data?.values;
  const rows = data.display.rows ?? [];
  const tables = data.display.tables ?? [];
  const headingId = `sr-${ticketId}`;
  return (
    <section aria-labelledby={headingId} className="shrink-0 border-b border-line bg-surface">
      <div className="flex min-h-10 items-center gap-2 px-4">
        <button
          type="button"
          id={headingId}
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
          className="flex min-w-0 flex-1 items-center gap-1.5 rounded-md py-1.5 text-left text-[13px] font-medium text-fg outline-none focus-visible:shadow-[0_0_0_2px_var(--focus)]"
        >
          <ChevronDown className={cn("size-3.5 shrink-0 text-fg-3 transition-transform", !open && "-rotate-90")} />
          <span className="truncate">{data.definition_name}</span>
          <span className="mono shrink-0 text-[11px] font-normal text-fg-3">{t("card.version", { n: data.version })}</span>
        </button>
        {data.has_sensitive && data.can_reveal &&
          (values ? (
            <Button size="sm" variant="ghost" icon={<EyeOff />} onClick={() => reveal.reset()}>
              {t("reveal.hide")}
            </Button>
          ) : (
            <Button size="sm" variant="secondary" icon={<Eye />} loading={reveal.isPending} onClick={() => reveal.mutate()}>
              {t("reveal.button")}
            </Button>
          ))}
      </div>
      {open && (
        <div className="max-h-[40vh] overflow-y-auto px-4 pb-3">
          {denied && !values && (
            <p role="status" className="mb-2 rounded-md bg-sunken px-3 py-2 text-[12.5px] text-fg-3">
              {t("reveal.readOnly")}
            </p>
          )}
          {rows.length > 0 && (
            <dl className="grid grid-cols-1 gap-x-4 gap-y-1.5 text-[12.5px] sm:grid-cols-[minmax(0,12rem)_minmax(0,1fr)]">
              {rows.map((r) => (
                <div key={r.key} className="contents">
                  <dt className="text-fg-3">{r.label}</dt>
                  <dd className={cn("min-w-0 break-words text-fg", r.masked && !values?.[r.key] && "mono text-fg-3")}>{values?.[r.key] ?? r.value}</dd>
                </div>
              ))}
            </dl>
          )}
          {tables.map((tb) => {
            // A group's sensitive cells come back by path "<group>.<row>.<field>"; the display names only labels.
            const hidden = Object.entries(values ?? {}).filter(([k]) => k.startsWith(`${tb.key}.`));
            return (
              <div key={tb.key} className="mt-3">
                <h3 className="label-caps mb-1.5">{tb.label}</h3>
                <div className="overflow-x-auto rounded-md border border-line">
                  <table className="w-full min-w-max border-collapse text-left text-[12.5px]">
                    <thead className="bg-sunken text-fg-3">
                      <tr>
                        {tb.columns.map((c, i) => (
                          <th key={i} scope="col" className="px-2.5 py-1.5 font-medium">
                            {c}
                          </th>
                        ))}
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-line-soft">
                      {tb.rows.map((row, i) => (
                        <tr key={i}>
                          {row.map((cell, j) => (
                            <td key={j} className="px-2.5 py-1.5 text-fg">
                              {cell}
                            </td>
                          ))}
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {hidden.length > 0 && (
                  <ul className="mt-1.5 flex flex-col gap-0.5 text-[12.5px]">
                    {hidden.map(([k, v]) => {
                      const [row, ...field] = k.slice(tb.key.length + 1).split(".");
                      return (
                        <li key={k} className="flex gap-2">
                          <span className="text-fg-3">{t("reveal.cell", { row: Number(row) + 1, field: field.join(".") })}</span>
                          <span className="mono min-w-0 break-words text-fg">{v}</span>
                        </li>
                      );
                    })}
                  </ul>
                )}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}
