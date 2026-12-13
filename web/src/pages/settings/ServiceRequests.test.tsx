import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "@/i18n";
import { ConfirmProvider } from "@/components/ui/confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError } from "@/lib/api/client";
import { api } from "@/lib/api/endpoints";
import type { Role, ServiceDefinition } from "@/lib/api/types";
import { useSession } from "@/lib/session";
import { installMock } from "@/mock";
import { db } from "@/mock/db";
import ServiceRequests from "./ServiceRequests";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const def: ServiceDefinition = {
  id: "def1",
  slug: "onboarding",
  name: "Merchant onboarding",
  description: "Open a merchant.",
  team_id: null,
  active: true,
  customer_visible: false,
  position: 0,
  version: 2,
  updated_at: "2026-10-01T00:00:00Z",
};
const schema = { fields: [{ key: "nome", label: "Name", type: "text" }] };

const settle = () => act(async () => new Promise((r) => setTimeout(r, 30)));
async function until(el: HTMLElement, text: string) {
  for (let i = 0; i < 100 && !(el.textContent ?? "").includes(text); i++) await settle();
  expect(el.textContent).toContain(text);
}
/** Types into a controlled field the way a person does. */
async function type(field: HTMLTextAreaElement | HTMLInputElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), "value")!.set!;
  await act(async () => {
    set.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("Service requests settings", () => {
  installMock();
  let el: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    el = document.createElement("div");
    document.body.appendChild(el);
    root = createRoot(el);
    vi.spyOn(api.serviceRequests, "definitions").mockResolvedValue({ data: [def], next_cursor: null });
    vi.spyOn(api.serviceRequests, "definition").mockResolvedValue({ ...def, schema });
    vi.spyOn(api.serviceRequests, "catalogs").mockResolvedValue({
      data: [{ key: "tef", version: 4, label: "TEF reference", provenance: { repository: "org/tef", commit: "0123456789abcdef" }, counts: { product: 12, bank: 3 }, created_at: "2026-10-01T00:00:00Z" }],
      next_cursor: null,
    });
  });
  afterEach(() => {
    act(() => root.unmount());
    el.remove();
    vi.restoreAllMocks();
  });

  const mount = async (role: Role = "admin") => {
    const ws = db.workspaces[0].workspace;
    useSession.setState({ status: "authed", workspaceId: ws.id, memberships: [{ workspace: ws, role }] } as never);
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    await act(async () =>
      root.render(
        <QueryClientProvider client={qc}>
          <TooltipProvider>
            <ConfirmProvider>
              <ServiceRequests />
            </ConfirmProvider>
          </TooltipProvider>
        </QueryClientProvider>,
      ),
    );
    await settle();
  };
  const click = (node: Element | null | undefined) => act(async () => (node as HTMLElement).click());
  const byText = (sel: string, text: string, scope: ParentNode = document) => [...scope.querySelectorAll(sel)].find((n) => n.textContent?.includes(text));

  it("lists the request types and the catalogs with counts and a shortened source", async () => {
    await mount();
    await until(el, "Merchant onboarding");
    await until(el, "TEF reference");
    expect(el.textContent).toContain("version 2");
    expect(el.textContent).toContain("product");
    expect(el.textContent).toContain("org/tef @ 01234567");
    expect(el.textContent).not.toContain("0123456789abcdef");
  });

  it("is not for non-admins and asks the server for nothing", async () => {
    await mount("agent");
    expect(el.textContent).toContain("Only admins manage service requests.");
    expect(api.serviceRequests.definitions).not.toHaveBeenCalled();
  });

  it("patches availability when a switch is toggled", async () => {
    const patch = vi.spyOn(api.serviceRequests, "updateDefinition").mockResolvedValue({ ...def, active: false });
    await mount();
    await until(el, "Merchant onboarding");
    await click(el.querySelector('[role="switch"][aria-label^="Active"]'));
    expect(patch).toHaveBeenCalledWith("def1", { active: false });
    await click(el.querySelector('[role="switch"][aria-label^="Visible to customers"]'));
    expect(patch).toHaveBeenLastCalledWith("def1", { customer_visible: true });
  });

  it("saves an edited form as a new version and shows the server's 422 detail as it is", async () => {
    const patch = vi
      .spyOn(api.serviceRequests, "updateDefinition")
      .mockRejectedValueOnce(new ApiError({ status: 422, detail: "fields.0.type: unknown type" }))
      .mockResolvedValueOnce({ ...def, version: 3 });
    await mount();
    await until(el, "Merchant onboarding");
    await click(byText("button", "Edit", el));
    await until(document.body, "Current version: 2");
    const area = document.querySelector<HTMLTextAreaElement>("textarea.mono")!;
    await until(document.body, '"nome"');
    expect(JSON.parse(area.value)).toEqual(schema);

    await type(area, '{"fields": [');
    await click(byText("button", "Save", document.body));
    expect(document.body.textContent).toContain("The form isn't valid JSON");
    expect(patch).not.toHaveBeenCalled();

    await type(area, JSON.stringify({ fields: [{ key: "nome", label: "Name", type: "bogus" }] }));
    await click(byText("button", "Save", document.body));
    expect(document.body.textContent).toContain("fields.0.type: unknown type");
    expect(patch).toHaveBeenCalledWith("def1", expect.objectContaining({ schema: { fields: [{ key: "nome", label: "Name", type: "bogus" }] } }));

    await click(byText("button", "Save", document.body));
    expect(patch).toHaveBeenCalledTimes(2);
    expect(document.querySelector("textarea.mono")).toBeNull();
  });

  it("does not send the form when only the name changed", async () => {
    const patch = vi.spyOn(api.serviceRequests, "updateDefinition").mockResolvedValue(def);
    await mount();
    await until(el, "Merchant onboarding");
    await click(byText("button", "Edit", el));
    await until(document.body, "Current version: 2");
    await type(document.querySelector<HTMLInputElement>('input[maxlength="120"]')!, "Onboarding");
    await click(byText("button", "Save", document.body));
    expect(patch).toHaveBeenCalledWith("def1", { name: "Onboarding", description: "Open a merchant." });
  });

  const pick = async (label: string, content: string) => {
    const input = el.querySelector<HTMLInputElement>(`input[type="file"][aria-label="${label}"]`)!;
    Object.defineProperty(input, "files", { value: [new File([content], "x.json", { type: "application/json" })], configurable: true });
    await act(async () => input.dispatchEvent(new Event("change", { bubbles: true })));
    await settle();
  };

  it("imports request types from a bare list and a catalog from an object, and shows the result or the server error", async () => {
    const types = vi.spyOn(api.serviceRequests, "importDefinitions").mockResolvedValue({ data: [def, def], next_cursor: null });
    const catalog = vi.spyOn(api.serviceRequests, "importCatalog").mockResolvedValueOnce({ key: "tef", version: 5, label: "TEF", provenance: {}, counts: {}, created_at: "" });
    await mount();
    await until(el, "Merchant onboarding");

    await pick("Import request types", JSON.stringify([{ slug: "a" }]));
    expect(types).toHaveBeenCalledWith([{ slug: "a" }]);
    expect(el.textContent).toContain("Request types imported: 2");
    await pick("Import request types", JSON.stringify({ definitions: [{ slug: "b" }] }));
    expect(types).toHaveBeenLastCalledWith([{ slug: "b" }]);

    await pick("Import catalog", JSON.stringify({ key: "tef", label: "TEF", items: [] }));
    expect(catalog).toHaveBeenCalledWith({ key: "tef", label: "TEF", items: [] });
    expect(el.textContent).toContain("Catalog tef imported as version 5");

    catalog.mockRejectedValueOnce(new ApiError({ status: 422, detail: "items: at least one item" }));
    await pick("Import catalog", JSON.stringify({ key: "tef" }));
    expect(el.querySelector('[role="alert"]')?.textContent).toBe("items: at least one item");

    await pick("Import catalog", "not json");
    expect(el.querySelector('[role="alert"]')?.textContent).toBe("That file isn't valid JSON.");
  });
});
