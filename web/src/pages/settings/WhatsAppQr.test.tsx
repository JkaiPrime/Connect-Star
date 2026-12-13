import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { ConfirmProvider } from "@/components/ui/confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { i18n, loadAgentCatalogs } from "@/i18n";
import type { WhatsAppConnection, WhatsAppSession } from "@/lib/api/types";
import { useSession } from "@/lib/session";
import WhatsApp from "./WhatsApp";

// A QR-paired WhatsApp connection in settings: its state, the QR only through the API, and the
// confirmations before the destructive actions. The server is a stub; nothing here pairs a phone.

const PNG =
  "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==";
const row = (over: Partial<WhatsAppConnection> = {}): WhatsAppConnection => ({
  id: "c1",
  name: "Suporte QR",
  phone_number_id: "",
  waba_id: "",
  display_phone_number: "",
  verified_name: "",
  api_version: "",
  provider: "tefway",
  status: "connected",
  last_error: "",
  session_state: "awaiting_qr",
  created_at: "2026-11-02T10:00:00Z",
  updated_at: "2026-11-02T10:00:00Z",
  ...over,
});
let session: WhatsAppSession = {
  state: "awaiting_qr",
  provider_reachable: true,
  qr_available: true,
};
let connections: WhatsAppConnection[] = [row()];
const qrCalls = vi.fn(async (_id: string) => ({ qr: PNG }));
const logout = vi.fn(async (_id: string) => session);
const disconnect = vi.fn(async (_id: string) => undefined);
const deleteSession = vi.fn(async (_id: string) => undefined);

vi.mock("@/lib/api/endpoints", async (orig) => ({
  ...(await orig<object>()),
  api: {
    whatsapp: {
      connections: async () => ({ data: connections }),
      providers: async () => ({ meta: true, tefway: true, tefway_instances: ["default"] }),
      templates: async () => ({ data: [] }),
      session: async () => session,
      qr: (id: string) => qrCalls(id),
      logoutSession: (id: string) => logout(id),
      disconnect: (id: string) => disconnect(id),
      deleteSession: (id: string) => deleteSession(id),
    },
    brands: { list: async () => ({ data: [] }) },
  },
}));

(
  globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

let root: Root | undefined;
beforeAll(() => loadAgentCatalogs("pt"));
beforeEach(async () => {
  session = {
    state: "awaiting_qr",
    provider_reachable: true,
    qr_available: true,
  };
  connections = [row()];
  qrCalls.mockClear();
  logout.mockClear();
  disconnect.mockClear();
  deleteSession.mockClear();
  await i18n.changeLanguage("pt");
  const ws = { id: "w1", name: "Acme", slug: "acme" };
  useSession.setState({
    status: "authed",
    user: { id: "me", email: "a@example.com" },
    workspaceId: ws.id,
    memberships: [{ workspace: ws, role: "admin" }],
  } as never);
});
afterEach(async () => {
  await act(async () => root?.unmount());
  root = undefined;
  await i18n.changeLanguage("en");
  document.body.innerHTML = "";
});

const settle = () => act(() => new Promise((r) => setTimeout(r, 30)));
async function render() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const host = document.createElement("div");
  document.body.appendChild(host);
  const r = createRoot(host);
  root = r;
  await act(async () =>
    r.render(
      <QueryClientProvider client={qc}>
        <TooltipProvider>
          <ConfirmProvider>
            <WhatsApp />
          </ConfirmProvider>
        </TooltipProvider>
      </QueryClientProvider>,
    ),
  );
  await settle();
}
const button = (label: string) =>
  [...document.querySelectorAll("button")].find(
    (b) =>
      b.textContent?.includes(label) ||
      b.getAttribute("aria-label")?.includes(label),
  ) as HTMLButtonElement | undefined;

describe("A QR-paired WhatsApp connection in settings", () => {
  it("speaks Brazilian Portuguese and shows its state, with no Meta controls and no templates section", async () => {
    await render();
    const text = document.body.textContent ?? "";
    expect(text).toContain("Aguardando leitura");
    expect(text).toContain("QR code");
    expect(button("Mostrar QR code")).toBeDefined();
    expect(button("Testar")).toBeUndefined();
    expect(text).not.toContain("Modelos");
    expect(
      document.querySelector('[data-testid="whatsapp-connection"]'),
    ).not.toBeNull();
  });

  it("shows the QR only after the admin asks, from the API, as a PNG data URL", async () => {
    await render();
    expect(qrCalls).not.toHaveBeenCalled();
    expect(document.querySelector("img")).toBeNull();
    await act(async () => button("Mostrar QR code")!.click());
    await settle();
    const img = document.querySelector(
      '[data-testid="whatsapp-qr"] img',
    ) as HTMLImageElement | null;
    expect(img?.src).toBe(PNG);
    expect(qrCalls).toHaveBeenCalledWith("c1");
  });

  it("refuses to render anything that is not a PNG data URL", async () => {
    qrCalls.mockResolvedValueOnce({ qr: "javascript:alert(1)" });
    await render();
    await act(async () => button("Mostrar QR code")!.click());
    await settle();
    expect(
      document.querySelector('[data-testid="whatsapp-qr"] img'),
    ).toBeNull();
  });

  it("asks before logging out and before deleting, and does nothing until confirmed", async () => {
    session = {
      state: "connected",
      provider_reachable: true,
      qr_available: false,
    };
    connections = [row({ session_state: "connected" })];
    await render();
    await act(async () =>
      button("Desconectar Suporte QR do WhatsApp")!.click(),
    );
    await settle();
    expect(logout).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain("precisa de um novo QR code");
    const confirm = [...document.querySelectorAll("button")].find(
      (b) => b.textContent === "Desconectar do WhatsApp",
    );
    await act(async () => confirm!.click());
    await settle();
    expect(logout).toHaveBeenCalledWith("c1");
    expect(deleteSession).not.toHaveBeenCalled();
    await act(async () =>
      button("Desconectar Suporte QR e excluir a sessão")!.click(),
    );
    await settle();
    expect(deleteSession).not.toHaveBeenCalled();
    expect(document.body.textContent).toContain("não pode ser desfeito");
  });

  it("says when the provider is not answering instead of changing the state", async () => {
    session = {
      state: "connected",
      provider_reachable: false,
      qr_available: false,
    };
    connections = [row({ session_state: "connected" })];
    await render();
    expect(document.body.textContent).toContain(
      "Este é o último estado conhecido",
    );
  });
});
