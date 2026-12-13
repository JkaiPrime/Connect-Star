import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api/client";
import { customerPortal } from "@/lib/customerPortal/client";
import type { ServiceForm } from "@/lib/customerPortal/types";
import { ServiceCatalog, ServiceRequestForm } from "./PortalServices";

const navigate = vi.fn();
vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, className }: { children: ReactNode; className?: string }) => <a href="#" className={className}>{children}</a>,
  useNavigate: () => navigate,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
// The picker's list (cmdk) measures and scrolls, which jsdom does not do.
vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
Element.prototype.scrollIntoView = () => {};
let root: Root | undefined;
beforeEach(() => { sessionStorage.clear(); localStorage.clear(); });
afterEach(() => { act(() => root?.unmount()); root = undefined; vi.restoreAllMocks(); navigate.mockReset(); document.body.innerHTML = ""; });

const form: ServiceForm = {
  slug: "svc", name: "Terminal change", description: "", version: 3,
  schema: { notice: "Requests are answered on business days.", fields: [
    { key: "request_type", label: "Request type", type: "select", required: true, options: [{ value: "new", label: "New terminal" }, { value: "extra", label: "Extra terminal" }] },
    { key: "pdvs", label: "Terminals", type: "group", visible_if: [{ field: "request_type", in: ["new"] }], fields: [{ key: "name", label: "Terminal name", type: "text", required: true }] },
    { key: "pdvs_extra", label: "Extra terminals", type: "group", visible_if: [{ field: "request_type", in: ["extra"] }], fields: [
      { key: "product", label: "Product", type: "select", options: [{ value: "a", label: "Product A" }, { value: "b", label: "Product B" }] },
      { key: "authorizer", label: "Authorizer", type: "catalog", help: "No authorizers for this product.", catalog: { kind: "authorizer", product_field: "product" } },
    ] },
    { key: "token", label: "Access token", type: "text", sensitive: true },
  ] },
};

async function mount(node: ReactNode = <ServiceRequestForm slug="acme" service="svc" />) {
  const host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  await act(async () => root!.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>));
  await vi.waitFor(() => expect(host.textContent).not.toContain("Loading"));
  return host;
}
const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
const type = (host: HTMLElement, name: string, value: string, index = 0) => act(async () => {
  const input = host.querySelectorAll<HTMLInputElement>(`input[name="${name}"]`)[index];
  setValue.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
});
const click = (el: Element) => act(async () => { el.dispatchEvent(new MouseEvent("click", { bubbles: true })); });
const button = (text: string) => [...document.querySelectorAll("button")].find((b) => b.textContent?.includes(text))!;
/** Opens the picker behind a field's label and picks an option by its text. */
async function choose(host: HTMLElement, label: string, option: string, index = 0) {
  const lab = [...host.querySelectorAll("label")].filter((l) => l.textContent?.startsWith(label))[index];
  await click(host.querySelector(`#${CSS.escape(lab.htmlFor)}`)!);
  await click([...document.querySelectorAll("[cmdk-item]")].find((i) => i.textContent?.includes(option))!);
}
const submit = (host: HTMLElement) => act(async () => host.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
const created = { id: "t-7", number: 7, subject: "s", status: "open", created_at: "", updated_at: "" };

/** choose() once the options have loaded: under load the first open can come before the list arrives. */
const ready = async (host: HTMLElement, label: string, option: string) => {
  await act(async () => { await new Promise((r) => setTimeout(r, 60)); });
  await choose(host, label, option);
};

describe("service catalog", () => {
  it("lists the offered types as cards, and falls back to the plain request form when there are none", async () => {
    const list = vi.spyOn(customerPortal, "services").mockResolvedValue({ data: [{ slug: "svc", name: "Terminal change", description: "Add or remove terminals" }] });
    const host = await mount(<ServiceCatalog slug="acme" />);
    expect(host.textContent).toContain("Terminal change");
    expect(host.textContent).toContain("Add or remove terminals");
    list.mockResolvedValue({ data: [] });
    await act(async () => root!.unmount());
    const empty = await mount(<ServiceCatalog slug="acme" />);
    expect(empty.textContent).not.toContain("Terminal change");
    expect(empty.querySelector("form")).not.toBeNull();
  });
});

describe("service request form", () => {
  beforeEach(() => { vi.spyOn(customerPortal, "service").mockResolvedValue(form); });

  it("shows the notice and only the fields whose conditions hold", async () => {
    const host = await mount();
    expect(host.textContent).toContain("Requests are answered on business days.");
    expect(host.textContent).not.toContain("Terminals");
    await choose(host, "Request type", "New terminal");
    expect(host.textContent).toContain("Terminals");
    expect(host.textContent).not.toContain("Extra terminals");
    await choose(host, "Request type", "Extra terminal");
    expect(host.textContent).toContain("Extra terminals");
    expect(host.querySelector('input[name="name"]')).toBeNull();
  });

  it("adds and removes rows of a group", async () => {
    const host = await mount();
    await choose(host, "Request type", "New terminal");
    await click(button("Add"));
    await click(button("Add"));
    expect(host.querySelectorAll('input[name="name"]')).toHaveLength(2);
    await click(button("Remove item 1"));
    expect(host.querySelectorAll('input[name="name"]')).toHaveLength(1);
  });

  it("asks for the options again when the product changes, and shows the limitation when there are none", async () => {
    const options = vi.spyOn(customerPortal, "serviceOptions").mockImplementation((_s, _v, _f, product) => Promise.resolve({ data: product === "a" ? [{ code: "X", label: "Authorizer X" }] : [] }));
    const host = await mount();
    await choose(host, "Request type", "Extra terminal");
    await click(button("Add"));
    expect(options).not.toHaveBeenCalled();
    await choose(host, "Product", "Product A");
    expect(options).toHaveBeenLastCalledWith("acme", "svc", "pdvs_extra.authorizer", "a", "");
    await choose(host, "Product", "Product B");
    expect(options).toHaveBeenLastCalledWith("acme", "svc", "pdvs_extra.authorizer", "b", "");
    await vi.waitFor(() => expect(host.textContent).toContain("No authorizers for this product."));
  });

  it("asks exactly the identifiers the chosen authorizer needs, labelled as the catalog says, and drops the rest on a change", async () => {
    const idForm: ServiceForm = { slug: "nl", name: "Change", description: "", version: 1, schema: { product: "SITEF", fields: [
      { key: "authorizer", label: "Authorizer", type: "catalog", required: true, catalog: { kind: "authorizer", product_field: "product" } },
      { key: "estabelecimento", label: "Establishment code", type: "identifier", identifier_of: "authorizer" },
      { key: "numero_logico", label: "Logical number", type: "identifier", identifier_of: "authorizer" },
      { key: "terminal_logico", label: "Logical terminal", type: "identifier", identifier_of: "authorizer" },
    ] } };
    vi.spyOn(customerPortal, "service").mockResolvedValue(idForm);
    const options = vi.spyOn(customerPortal, "serviceOptions").mockResolvedValue({ data: [
      { code: "ONE", label: "One field", identifiers: { numero_logico: "" } },
      { code: "TWO", label: "Two fields", identifiers: { estabelecimento: "", terminal_logico: "" }, identifier_labels: { estabelecimento: "Establishment", terminal_logico: "Terminal" } },
    ] });
    const create = vi.spyOn(customerPortal, "createService").mockResolvedValue(created);
    const host = await mount(<ServiceRequestForm slug="acme" service="nl" />);
    // The service's product comes from its definition: no product field, and the options are asked for it.
    expect(host.textContent).not.toContain("Product");
    await vi.waitFor(() => expect(options).toHaveBeenCalledWith("acme", "nl", "authorizer", "SITEF", ""));
    await ready(host, "Authorizer", "One field");
    expect(host.querySelectorAll('input[name="numero_logico"]')).toHaveLength(1);
    expect(host.querySelector('input[name="estabelecimento"]')).toBeNull();
    await type(host, "numero_logico", "000123");
    await ready(host, "Authorizer", "Two fields");
    expect(host.querySelector('input[name="numero_logico"]')).toBeNull();
    expect(host.textContent).toContain("Establishment");
    expect(host.textContent).toContain("Terminal");
    expect(host.textContent).not.toContain("Logical number");
    await ready(host, "Authorizer", "One field");
    expect(host.querySelector<HTMLInputElement>('input[name="numero_logico"]')!.value).toBe(""); // what was typed before is gone
    await ready(host, "Authorizer", "Two fields");
    await type(host, "estabelecimento", "00123456");
    await type(host, "terminal_logico", "00098765");
    await act(async () => host.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    await vi.waitFor(() => expect(create).toHaveBeenCalled());
    expect(create.mock.calls[0][1].values).toEqual({ authorizer: "TWO", estabelecimento: "00123456", terminal_logico: "00098765" }); // strings, zeros kept, no product sent
  });

  it("puts the server's refusals under their field and keeps what was typed", async () => {
    vi.spyOn(customerPortal, "createService").mockRejectedValue(new ApiError({ status: 422, errors: [{ message: "invalid_cnpj", location: "pdvs.1.name" }] }));
    const host = await mount();
    await choose(host, "Request type", "New terminal");
    await click(button("Add"));
    await click(button("Add"));
    await type(host, "name", "One", 0);
    await type(host, "name", "Two", 1);
    await submit(host);
    await vi.waitFor(() => expect(host.textContent).toContain("Invalid CNPJ."));
    const second = host.querySelectorAll<HTMLInputElement>('input[name="name"]')[1];
    expect(second.getAttribute("aria-invalid")).toBe("true");
    expect(host.querySelectorAll<HTMLInputElement>('input[name="name"]')[0].getAttribute("aria-invalid")).toBeNull();
    expect(second.value).toBe("Two");
  });

  it("reloads the form on a conflict and keeps the typed values", async () => {
    const load = vi.mocked(customerPortal.service);
    vi.spyOn(customerPortal, "createService").mockRejectedValue(new ApiError({ status: 409 }));
    const host = await mount();
    await choose(host, "Request type", "New terminal");
    await click(button("Add"));
    await type(host, "name", "Kept");
    await submit(host);
    await vi.waitFor(() => expect(load).toHaveBeenCalledTimes(2));
    expect(host.textContent).toContain("The form was updated");
    expect(host.querySelector<HTMLInputElement>('input[name="name"]')!.value).toBe("Kept");
  });

  it("points back to the catalog when the type is no longer offered", async () => {
    vi.spyOn(customerPortal, "createService").mockRejectedValue(new ApiError({ status: 404 }));
    const host = await mount();
    await choose(host, "Request type", "New terminal");
    await click(button("Add"));
    await type(host, "name", "x");
    await submit(host);
    await vi.waitFor(() => expect(host.textContent).toContain("no longer available"));
  });

  it("reuses the idempotency key after a remount and drops it after success", async () => {
    const create = vi.spyOn(customerPortal, "createService").mockRejectedValueOnce(new ApiError({ status: 500 })).mockResolvedValue(created);
    const fillAndSend = async (host: HTMLElement) => { await choose(host, "Request type", "New terminal"); await click(button("Add")); await type(host, "name", "x"); await submit(host); };
    await fillAndSend(await mount());
    await vi.waitFor(() => expect(create).toHaveBeenCalledTimes(1));
    await act(async () => root!.unmount());
    await fillAndSend(await mount());
    await vi.waitFor(() => expect(navigate).toHaveBeenCalledWith({ to: "/portal/$slug/tickets/$ticketId", params: { slug: "acme", ticketId: "t-7" } }));
    const [first, second] = create.mock.calls.map((c) => c[1].idempotency_key);
    expect(first).toBe(second);
    expect(create.mock.calls[1][1]).toMatchObject({ service: "svc", version: 3 });
    expect(sessionStorage.length).toBe(0);
  });

  it("never keeps a sensitive value in storage or the address", async () => {
    const create = vi.spyOn(customerPortal, "createService").mockResolvedValue(created);
    const host = await mount();
    await choose(host, "Request type", "New terminal");
    await click(button("Add"));
    await type(host, "name", "x");
    await type(host, "token", "s3cr3t-value");
    expect(host.querySelector<HTMLInputElement>('input[name="token"]')!.autocomplete).toBe("off");
    const stored = () => JSON.stringify([{ ...sessionStorage }, { ...localStorage }, window.location.href]);
    expect(stored()).not.toContain("s3cr3t-value");
    await submit(host);
    await vi.waitFor(() => expect(create).toHaveBeenCalled());
    expect(create.mock.calls[0][1].values).toMatchObject({ token: "s3cr3t-value" });
    expect(stored()).not.toContain("s3cr3t-value");
  });
});
