import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/ui/confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { i18n, loadAgentCatalogs } from "@/i18n";
import { WhatsAppHealth } from "./WhatsAppHealth";

// Pending work for an admin: failed deliveries and provider sessions kept after their number was
// removed. The server is a stub; discarding is an explicit, confirmed choice.

let report = { counts: { pending: 0, applied: 5, failed: 1, dropped: 0 }, failed: [{ id: "e1", connection_id: "c1", received_at: "2026-12-12T10:00:00Z", error: "message could not be applied" }] };
let kept = [{ session_id: "0123456789abcdef", connection_id: "c1", attempts: 3, last_error: "provider holds 2 events", created_at: "2026-12-12T10:00:00Z", next_try_at: "2026-12-12T11:00:00Z", discard_unresolved: false }];
const retryEvent = vi.fn(async (_id: string) => undefined);
const retryCleanup = vi.fn(async (_id: string) => undefined);
const discardCleanup = vi.fn(async (_id: string) => undefined);

vi.mock("@/lib/api/endpoints", async (orig) => ({
  ...(await orig<object>()),
  api: { whatsapp: { events: async () => report, sessionCleanups: async () => ({ data: kept }), retryEvent: (id: string) => retryEvent(id), retryCleanup: (id: string) => retryCleanup(id), discardCleanup: (id: string) => discardCleanup(id) } },
}));

beforeAll(async () => { await loadAgentCatalogs(); await i18n.changeLanguage("pt"); });
afterEach(() => { vi.clearAllMocks(); document.body.innerHTML = ""; });

async function mount() {
  const container = document.createElement("div"); document.body.append(container);
  const root = createRoot(container);
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await act(async () => root.render(<QueryClientProvider client={qc}><TooltipProvider><ConfirmProvider><WhatsAppHealth /></ConfirmProvider></TooltipProvider></QueryClientProvider>));
  await vi.waitFor(() => expect(container.textContent).not.toBe(""));
  return { container, done: async () => act(async () => root.unmount()) };
}
const button = (root: ParentNode, label: string) => [...root.querySelectorAll("button")].find((b) => b.textContent?.trim() === label) as HTMLButtonElement;

describe("WhatsApp pending work", () => {
  it("lists a failed delivery and a kept provider session in Portuguese, and retries each", async () => {
    const { container, done } = await mount();
    await vi.waitFor(() => expect(container.textContent).toContain("message could not be applied"));
    expect(container.textContent).toContain("1 entrega com falha");
    expect(container.textContent).toContain("1 sessão do provedor retida");
    expect(container.textContent).toContain("3 tentativas");
    const retries = [...container.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "Tentar de novo");
    await act(async () => retries[0].click());
    await act(async () => retries[1].click());
    expect(retryEvent).toHaveBeenCalledWith("e1");
    expect(retryCleanup).toHaveBeenCalledWith("0123456789abcdef");
    await done();
  });

  it("discards a kept session only after the confirmation", async () => {
    const { container, done } = await mount();
    await vi.waitFor(() => expect(button(container, "Descartar")).toBeTruthy());
    await act(async () => button(container, "Descartar").click());
    expect(discardCleanup).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain("Apagar o que o provedor ainda guarda?");
    const confirm = [...document.body.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "Descartar").pop()!;
    await act(async () => confirm.click());
    await vi.waitFor(() => expect(discardCleanup).toHaveBeenCalledWith("0123456789abcdef"));
    await done();
  });

  it("says nothing is waiting when everything is applied", async () => {
    report = { counts: { pending: 0, applied: 5, failed: 0, dropped: 0 }, failed: [] };
    kept = [];
    const { container, done } = await mount();
    await vi.waitFor(() => expect(container.textContent).toContain("Nada pendente"));
    await done();
  });
});
