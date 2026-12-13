import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import { customerPortal } from "@/lib/customerPortal/client";
import type { ServiceField } from "@/lib/customerPortal/types";
import { RoutingMatrix } from "./RoutingMatrix";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
Element.prototype.scrollIntoView = () => {};
let root: Root | undefined;
afterEach(() => { act(() => root?.unmount()); root = undefined; vi.restoreAllMocks(); document.body.innerHTML = ""; });

const f: ServiceField = { key: "multibandeiras", label: "Multibrand", type: "group", view: "routing", fields: [
  { key: "brand", label: "Brand", type: "catalog", catalog: { kind: "brand" } },
  { key: "authorizer", label: "Authorizer", type: "catalog", catalog: { kind: "authorizer", product_field: "product", with_field: "brand" } },
] };

function Harness({ onRows }: { onRows: (r: unknown[]) => void }) {
  const [rows, setRows] = useState<{ brand: string; authorizer: string }[]>([{ brand: "ELO", authorizer: "CIELO" }]);
  return <RoutingMatrix f={f} slug="acme" service="cred" product="SITEF" rows={rows} onRows={(n) => { setRows(n as never); onRows(n); }} />;
}

async function mount(onRows: (r: unknown[]) => void) {
  vi.spyOn(customerPortal, "serviceOptions").mockImplementation(async (_s, _svc, field) => ({ data: field.endsWith("brand")
    ? [{ code: "VISA", label: "Visa Crédito" }, { code: "ELO", label: "Elo Débito" }, { code: "AMEX", label: "Amex" }]
    : [{ code: "STONE", label: "Stone" }, { code: "CIELO", label: "Cielo" }] }));
  vi.spyOn(customerPortal, "serviceCompatibility").mockResolvedValue({ brands: { VISA: ["STONE", "CIELO"], ELO: ["CIELO"], AMEX: [] } });
  const host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root!.render(<QueryClientProvider client={new QueryClient()}><Harness onRows={onRows} /></QueryClientProvider>));
  await vi.waitFor(() => expect(host.textContent).toContain("Visa Crédito"));
  return host;
}
const click = (el: Element) => act(async () => { el.dispatchEvent(new MouseEvent("click", { bubbles: true })); });
const byLabel = (host: HTMLElement, text: string) => host.querySelector(`[aria-label="${text}"]`)!;
const pick = async (trigger: Element, option: string) => { await click(trigger); await click([...document.querySelectorAll("[cmdk-item]")].find((i) => i.textContent?.includes(option))!); };

describe("routing matrix", () => {
  it("lists every brand, shows the explicit unconfigured state and summarises what is set", async () => {
    const host = await mount(() => {});
    expect(host.textContent).toContain("Amex");
    expect(host.textContent).toContain("No compatible authorizer");
    expect(host.textContent).toContain("Not configured");
    expect(host.textContent).toContain("1 of 3 brands configured");
    expect(host.textContent).toContain("Elo Débito → Cielo");
  });

  it("bulk assignment reaches only the selected compatible brands and reports the rest", async () => {
    let rows: { brand: string; authorizer: string }[] = [];
    const host = await mount((r) => { rows = r as never; });
    await pick(byLabel(host, "Authorizer for several brands"), "Stone");
    await click(byLabel(host, "Select Visa Crédito"));
    await click(byLabel(host, "Select Elo Débito")); // not compatible with Stone
    await click(byLabel(host, "Select Amex")); // no compatible authorizer at all
    await click([...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Apply to selected"))!);
    expect(rows.find((r) => r.brand === "VISA")?.authorizer).toBe("STONE");
    expect(rows.find((r) => r.brand === "ELO")?.authorizer).toBe("CIELO"); // an incompatible selection is not overwritten
    expect(rows.some((r) => r.brand === "AMEX")).toBe(false);
    expect(host.textContent).toContain("Applied to 1 brands. 2 selected brands are not compatible");
  });

  it("selects all compatible brands, filters by search and lets a brand go back to unconfigured", async () => {
    let rows: { brand: string; authorizer: string }[] = [{ brand: "ELO", authorizer: "CIELO" }];
    const host = await mount((r) => { rows = r as never; });
    await pick(byLabel(host, "Authorizer for several brands"), "Cielo");
    await click([...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Select compatible brands"))!);
    await click([...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Apply to selected (2)"))!);
    expect(rows.map((r) => r.brand).sort()).toEqual(["ELO", "VISA"]);
    await click(byLabel(host, "Leave Visa Crédito unconfigured"));
    expect(rows.map((r) => r.brand)).toEqual(["ELO"]);
    const search = host.querySelector<HTMLInputElement>('input[type="search"]')!;
    await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, "amex"); search.dispatchEvent(new Event("input", { bubbles: true })); });
    expect(host.textContent).not.toContain("Visa Crédito");
  });
});
