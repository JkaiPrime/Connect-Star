// Multibrand routing of a structured request: every brand of the catalog with the authorizer the customer picks for it.
// The compatibility comes from the server's catalog; a brand left alone stays unconfigured, never guessed. Bulk
// assignment touches only the brands that are selected and compatible, and says what it skipped.

import { useQuery } from "@tanstack/react-query";
import { ChevronDown, X } from "lucide-react";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { inputBase } from "@/components/ui/input";
import { Picker } from "@/components/ui/picker";
import { cn } from "@/lib/cn";
import { customerPortal } from "@/lib/customerPortal/client";
import type { ServiceField } from "@/lib/customerPortal/types";

type Row = { brand: string; authorizer: string; __k?: number };
type Props = { f: ServiceField; slug: string; service: string; product: string; rows: Row[]; onRows: (next: Row[]) => void; error?: string };
let seq = 1_000_000;

function Pick({ value, items, onSelect, placeholder, label }: { value: string; items: { value: string; label: string }[]; onSelect: (v: string) => void; placeholder: string; label: string }) {
  const { t } = useTranslation("public");
  const shown = items.find((i) => i.value === value)?.label;
  return (
    <Picker value={value || null} items={items} onSelect={onSelect} placeholder={t("portal.service.search")} emptyText={t("portal.service.no_match")} width={320}
      trigger={<button type="button" aria-label={label} aria-haspopup="listbox" className={cn(inputBase, "flex h-8 w-full items-center justify-between gap-2 text-left text-sm", !shown && "text-fg-4")}>
        <span className="truncate"><bdi>{shown ?? placeholder}</bdi></span><ChevronDown className="size-3.5 shrink-0 text-fg-3" aria-hidden />
      </button>} />
  );
}

export function RoutingMatrix({ f, slug, service, product, rows, onRows, error }: Props) {
  const { t } = useTranslation("public");
  const brandField = f.fields?.find((c) => c.key === "brand");
  const authField = f.fields?.find((c) => c.key === "authorizer");
  const brands = useQuery({ queryKey: ["customerPortal", slug, "svc-brands", service, f.key], queryFn: () => customerPortal.serviceOptions(slug, service, `${f.key}.brand`), enabled: !!brandField, retry: false, staleTime: 5 * 60_000 });
  const auths = useQuery({ queryKey: ["customerPortal", slug, "svc-auths", service, f.key, product], queryFn: () => customerPortal.serviceOptions(slug, service, `${f.key}.authorizer`, product), enabled: !!authField && !!product, retry: false, staleTime: 5 * 60_000 });
  const compat = useQuery({ queryKey: ["customerPortal", slug, "svc-compat", service, f.key, product], queryFn: () => customerPortal.serviceCompatibility(slug, service, `${f.key}.authorizer`, product), enabled: !!authField && !!product, retry: false, staleTime: 5 * 60_000 });
  const [search, setSearch] = useState("");
  const [bulk, setBulk] = useState("");
  const [onlyCompatible, setOnlyCompatible] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [skipped, setSkipped] = useState<{ done: number; skipped: number } | null>(null);

  const authLabel = useMemo(() => new Map((auths.data?.data ?? []).map((a) => [a.code, a.label])), [auths.data]);
  const chosen = useMemo(() => new Map(rows.map((r) => [r.brand, r.authorizer])), [rows]);
  const fits = (brand: string, auth: string) => !!compat.data?.brands[brand]?.includes(auth);
  const all = brands.data?.data ?? [];
  const needle = search.trim().toLowerCase();
  const visible = all.filter((b) => (!needle || b.label.toLowerCase().includes(needle)) && (!onlyCompatible || !bulk || fits(b.code, bulk)));
  const assign = (brand: string, auth: string) => onRows(auth ? [...rows.filter((r) => r.brand !== brand), { brand, authorizer: auth, __k: ++seq }] : rows.filter((r) => r.brand !== brand));
  const toggle = (code: string, on: boolean) => setSelected((s) => { const n = new Set(s); if (on) n.add(code); else n.delete(code); return n; });
  const selectCompatible = () => bulk && setSelected(new Set(visible.filter((b) => fits(b.code, bulk)).map((b) => b.code)));
  const apply = () => {
    if (!bulk) return;
    const targets = [...selected].filter((b) => fits(b, bulk));
    const keep = rows.filter((r) => !targets.includes(r.brand));
    onRows([...keep, ...targets.map((brand) => ({ brand, authorizer: bulk, __k: ++seq }))]);
    setSkipped({ done: targets.length, skipped: selected.size - targets.length });
  };
  const configured = rows.filter((r) => chosen.has(r.brand));
  const label = (code: string) => all.find((b) => b.code === code)?.label ?? code;

  return (
    <fieldset className="flex flex-col gap-3 rounded-md border border-line p-4" data-testid="routing-matrix">
      <legend className="px-1 text-sm font-medium">{f.label}</legend>
      {f.help && <p className="text-xs text-fg-3">{f.help}</p>}
      {brands.isPending || compat.isPending || auths.isPending ? <p className="text-sm text-fg-3">{t("portal.loading")}</p>
        : brands.isError || compat.isError || auths.isError ? <p role="alert" className="text-sm text-danger-fg">{t("portal.error")}</p> : <>
        <div className="flex flex-wrap items-end gap-2 rounded-md bg-hover p-3">
          <label className="flex min-w-48 flex-1 flex-col gap-1 text-xs font-medium text-fg-2">{t("portal.service.routing.bulk_pick")}
            <Pick value={bulk} items={(auths.data?.data ?? []).map((a) => ({ value: a.code, label: a.label }))} onSelect={(v) => { setBulk(v); setSkipped(null); }} placeholder={t("portal.service.choose")} label={t("portal.service.routing.bulk_pick")} />
          </label>
          <Button type="button" variant="secondary" size="sm" disabled={!bulk} onClick={selectCompatible}>{t("portal.service.routing.select_compatible")}</Button>
          <Button type="button" variant="secondary" size="sm" disabled={!bulk || !selected.size} onClick={apply}>{t("portal.service.routing.apply", { n: selected.size })}</Button>
          <Button type="button" variant="ghost" size="sm" disabled={!selected.size} onClick={() => setSelected(new Set())}>{t("portal.service.routing.clear_selection")}</Button>
        </div>
        {skipped && <p role="status" className="text-xs text-fg-2">{t("portal.service.routing.result", { done: skipped.done, skipped: skipped.skipped })}</p>}
        <div className="flex flex-wrap items-center gap-3">
          <input type="search" value={search} onChange={(e) => setSearch(e.target.value)} aria-label={t("portal.service.routing.search")} placeholder={t("portal.service.routing.search")}
            className="h-8 w-full max-w-xs rounded-md border border-line bg-surface px-3 text-sm placeholder:text-fg-3 focus-visible:outline-none focus-visible:shadow-[0_0_0_3px_var(--focus)]" />
          <label className="flex items-center gap-2 text-xs text-fg-2"><Checkbox checked={onlyCompatible} onCheckedChange={setOnlyCompatible} aria-label={t("portal.service.routing.only_compatible")} disabled={!bulk} />{t("portal.service.routing.only_compatible")}</label>
          <span className="ml-auto text-xs text-fg-3">{t("portal.service.routing.count", { done: configured.length, total: all.length })}</span>
        </div>
        <ul className="max-h-96 divide-y divide-line overflow-y-auto rounded-md border border-line">
          {visible.map((b) => {
            const options = (compat.data?.brands[b.code] ?? []).map((c) => ({ value: c, label: authLabel.get(c) ?? c }));
            const value = chosen.get(b.code) ?? "";
            return (
              <li key={b.code} className="grid grid-cols-[auto_1fr_minmax(0,16rem)_auto] items-center gap-3 px-3 py-1.5">
                <Checkbox checked={selected.has(b.code)} onCheckedChange={(on) => toggle(b.code, on)} aria-label={t("portal.service.routing.select", { brand: b.label })} />
                <span className="truncate text-sm"><bdi>{b.label}</bdi></span>
                {options.length ? <Pick value={value} items={options} onSelect={(v) => assign(b.code, v)} placeholder={t("portal.service.routing.unconfigured")} label={t("portal.service.routing.authorizer_of", { brand: b.label })} />
                  : <span className="text-xs text-fg-3">{t("portal.service.routing.none_compatible")}</span>}
                {value ? <Button type="button" variant="ghost" size="sm" icon={<X className="size-3.5" />} aria-label={t("portal.service.routing.unset", { brand: b.label })} onClick={() => assign(b.code, "")} /> : <span className="w-8" />}
              </li>
            );
          })}
          {!visible.length && <li className="px-3 py-3 text-sm text-fg-3">{t("portal.service.no_match")}</li>}
        </ul>
        <details className="text-sm" open={configured.length > 0}>
          <summary className="cursor-pointer text-xs font-medium text-fg-2">{t("portal.service.routing.summary", { done: configured.length, rest: all.length - configured.length })}</summary>
          {configured.length ? <ul className="mt-2 flex flex-col gap-1 text-xs text-fg-2">{configured.map((r) => <li key={r.brand}><bdi>{label(r.brand)}</bdi> → <bdi>{authLabel.get(r.authorizer) ?? r.authorizer}</bdi></li>)}</ul> : <p className="mt-2 text-xs text-fg-3">{t("portal.service.routing.summary_empty")}</p>}
        </details>
      </>}
      {error && <p role="alert" className="text-xs text-danger-fg">{error}</p>}
    </fieldset>
  );
}
