import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { i18n, loadAgentCatalogs } from "@/i18n";
import { api } from "@/lib/api/endpoints";
import type { Message } from "@/lib/api/types";
import { TooltipProvider } from "@/components/ui/tooltip";
import { WhatsAppInbound } from "./WhatsAppInbound";

vi.mock("@/lib/session", async (orig) => ({ ...(await orig<object>()), useRole: () => mockRole.current }));
const mockRole = vi.hoisted(() => ({ current: "agent" as string }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const message = (meta: Record<string, unknown>, patch: Partial<Message> = {}): Message =>
  ({ id: "m1", ticket_id: "t1", kind: "reply", direction: "inbound", attachments: [], delivery_meta: meta, ...patch }) as Message;

describe("an incoming WhatsApp message's group, reply and file state", () => {
  let root: Root | null = null;
  beforeAll(async () => {
    await loadAgentCatalogs("en");
  });
  afterEach(async () => {
    if (root) await act(async () => root!.unmount());
    root = null;
    document.body.innerHTML = "";
    vi.restoreAllMocks();
    await i18n.changeLanguage("en");
  });
  async function mount(m: Message) {
    if (root) await act(async () => root!.unmount());
    document.body.innerHTML = "";
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () =>
      root!.render(
        <QueryClientProvider client={qc}>
          <TooltipProvider>
            <WhatsAppInbound m={m} />
          </TooltipProvider>
        </QueryClientProvider>,
      ),
    );
  }

  it("shows nothing for an ordinary message or an outgoing one", async () => {
    await mount(message({}));
    expect(document.body.textContent).toBe("");
    await mount(message({ group: { jid: "1@g.us", participant: "5511" } }, { direction: "outbound" }));
    expect(document.body.textContent).toBe("");
  });

  it("names the participant of a group message and keeps the number beside a name", async () => {
    await mount(message({ group: { jid: "1@g.us", participant: "5511999990001", name: "Ana" } }));
    expect(document.body.textContent).toContain("Ana");
    expect(document.body.textContent).toContain("5511999990001");
  });

  it("links the message a reply answers", async () => {
    await mount(message({ reply_to: { message_id: "m0", direction: "outbound", excerpt: "our message" } }));
    expect(document.body.textContent).toContain("our message");
    expect(document.querySelector("a")?.getAttribute("href")).toBe("#m-m0");
  });

  it("shows a pending file, then a failed one with its reason and a retry that asks the server", async () => {
    await mount(message({ media: { state: "pending", attachment: "a", kind: "image" } }));
    expect(document.body.textContent).toContain("Receiving the file");
    expect(document.querySelector("button")).toBeNull();
    const retry = vi.spyOn(api.whatsapp, "retryMedia").mockResolvedValue({ queued: true });
    await mount(message({ media: { state: "failed", attachment: "a", kind: "image", reason: "unavailable" } }));
    expect(document.body.textContent).toContain("File not received");
    expect(document.body.textContent).toContain("could not deliver the file yet");
    const button = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Try again"));
    expect(button).toBeDefined();
    await act(async () => button!.click());
    expect(retry).toHaveBeenCalledWith("m1");
    // A viewer sees the state but is offered no retry.
    mockRole.current = "viewer";
    await mount(message({ media: { state: "failed", attachment: "a", kind: "image", reason: "unavailable" } }));
    expect([...document.querySelectorAll("button")].some((b) => b.textContent?.includes("Try again"))).toBe(false);
    mockRole.current = "agent";
  });

  it("offers no retry for a file the inbox itself refused", async () => {
    await mount(message({ media: { state: "failed", attachment: "a", kind: "document", reason: "refused" } }));
    expect(document.body.textContent).toContain("not allowed");
    expect([...document.querySelectorAll("button")].some((b) => b.textContent?.includes("Try again"))).toBe(false);
  });

  it("speaks Brazilian Portuguese for the implemented scope", async () => {
    await loadAgentCatalogs("pt");
    await i18n.changeLanguage("pt");
    await mount(message({ media: { state: "failed", attachment: "a", kind: "image", reason: "expired" } }));
    expect(document.body.textContent).toContain("Arquivo não recebido");
    expect(document.body.textContent).toContain("Peça ao cliente");
  });
});
