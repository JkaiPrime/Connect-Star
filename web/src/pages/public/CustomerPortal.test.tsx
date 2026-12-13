import { QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { AuthForm, Ticket, TicketList } from "./CustomerPortal";
import { PortalHome } from "./portal/PortalHome";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { isPublicPath } from "@/i18n";
import { getAccessToken, setAccessToken } from "@/lib/api/client";
import { captureResetToken } from "@/lib/customerPortal/resetToken";
import { hasSecretParams } from "@/lib/analytics";
import { clearCustomer, customerPortal, refreshCustomer } from "@/lib/customerPortal/client";
import { queryClient } from "@/lib/queryClient";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...props }: { children: ReactNode; to: string; params: unknown }) => <a href="#" {...{ className: (props as { className?: string }).className }}>{children}</a>,
}));

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
afterEach(() => { clearCustomer(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });

describe("customer portal", () => {
  it("classifies portal routes as public without matching similar paths", () => {
    expect(isPublicPath("/portal/acme/reset")).toBe(true);
    expect(isPublicPath("/portal/acme/tickets/123")).toBe(true);
    expect(isPublicPath("/portals")).toBe(false);
  });
  it("does not use a weak-password response and clears customer cache without touching agent data", async () => {
    setAccessToken("agent-token");
    queryClient.setQueryData(["customerPortal", "acme", "tickets"], ["private"]);
    queryClient.setQueryData(["customerPortal", "config", "acme"], { title: "Acme" });
    queryClient.setQueryData(["agent", "tickets"], ["agent"]);
    const fetch = vi.fn().mockResolvedValueOnce(json({ change_password: true }));
    vi.stubGlobal("fetch", fetch);
    expect((await customerPortal.login("acme", "a@example.com", "password")).change_password).toBe(true);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(fetch.mock.calls[0][1]).toMatchObject({ credentials: "include" });
    expect(queryClient.getQueryData(["customerPortal", "acme", "tickets"])).toBeUndefined();
    expect(queryClient.getQueryData(["customerPortal", "config", "acme"])).toEqual({ title: "Acme" });
    expect(queryClient.getQueryData(["agent", "tickets"])).toEqual(["agent"]);
    expect(getAccessToken()).toBe("agent-token");
    setAccessToken(null);
  });
  it("clears customer data on logout and sends the customer bearer", async () => {
    const fetch = vi.fn().mockResolvedValueOnce(json({ access_token: "customer", expires_at: "later" })).mockResolvedValueOnce(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetch);
    await customerPortal.login("acme", "a@example.com", "password");
    queryClient.setQueryData(["customerPortal", "acme", "tickets"], ["private"]);
    await customerPortal.logout("acme");
    expect(fetch.mock.calls[1][1]).toMatchObject({ credentials: "include", headers: { Authorization: "Bearer customer" } });
    expect(queryClient.getQueryData(["customerPortal", "acme", "tickets"])).toBeUndefined();
  });
  it("serializes refreshes and checks the slug for each workspace", async () => {
    let resolve!: (response: Response) => void;
    const fetch = vi.fn().mockImplementationOnce(() => new Promise<Response>((r) => { resolve = r; })).mockResolvedValueOnce(json({ access_token: "second" }));
    vi.stubGlobal("fetch", fetch);
    const first = refreshCustomer("first");
    const same = refreshCustomer("first");
    const second = refreshCustomer("second");
    expect(fetch).toHaveBeenCalledTimes(1);
    resolve(json({ access_token: "first" }));
    expect(await first).toBe(true);
    expect(await same).toBe(true);
    expect(await second).toBe(true);
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(JSON.parse(fetch.mock.calls[1][1].body)).toEqual({ workspace_slug: "second" });
    expect(fetch.mock.calls[1][1]).toMatchObject({ credentials: "include", referrerPolicy: "no-referrer" });
  });
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

it("shows an invalid-link message when a reset token is missing", async () => {
  const container = document.createElement("div");
  document.body.append(container);
  const root = createRoot(container);
  await act(async () => root.render(<QueryClientProvider client={queryClient}><AuthForm slug="acme" mode="reset" resetToken="" onLogin={() => {}} /></QueryClientProvider>));
  expect(container.textContent).toContain("This link has expired or is invalid");
  expect(container.querySelector('input[type="password"]')).toBeNull();
  expect(container.querySelector('a[href="/portal/acme/forgot"]')).not.toBeNull();
  await act(async () => root.unmount());
  container.remove();
});

it("captures and removes the reset token before subsequent requests or analytics", () => {
  history.replaceState(null, "", "/portal/acme/reset?lang=fr&token=secret#section");
  expect(hasSecretParams(location.search)).toBe(true);
  expect(captureResetToken()).toBe("secret");
  expect(location.href).not.toContain("secret");
  expect(location.search).toBe("?lang=fr");
  expect(hasSecretParams(location.search)).toBe(false);
  history.replaceState(null, "", "/");
});

it("offers a reset link instead of opening tickets after a weak-password login", async () => {
  const fetch = vi.fn().mockResolvedValue(json({ change_password: true }));
  vi.stubGlobal("fetch", fetch);
  const container = document.createElement("div");
  document.body.append(container);
  const root = createRoot(container);
  const onLogin = vi.fn();
  await act(async () => root.render(<QueryClientProvider client={queryClient}><AuthForm slug="acme" mode="login" resetToken="" onLogin={onLogin} /></QueryClientProvider>));
  const inputs = container.querySelectorAll("input");
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    setValue.call(inputs[0], "customer@example.com"); inputs[0].dispatchEvent(new Event("input", { bubbles: true }));
    setValue.call(inputs[1], "old-password"); inputs[1].dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => { container.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
  expect(onLogin).not.toHaveBeenCalled();
  expect(container.textContent).toContain("Choose a new password before signing in");
  expect(container.querySelector('a[href="/portal/acme/forgot"]')).not.toBeNull();
  await act(async () => root.unmount());
  container.remove();
});

async function mountLogin(authMode: "local" | "oidc" | "local_and_oidc", search = "") {
  history.replaceState(null, "", `/portal/acme${search}`);
  const container = document.createElement("div");
  document.body.append(container);
  const root = createRoot(container);
  await act(async () => root.render(<QueryClientProvider client={queryClient}><AuthForm slug="acme" authMode={authMode} mode="login" resetToken="" onLogin={() => {}} /></QueryClientProvider>));
  return { container, done: async () => { await act(async () => root.unmount()); container.remove(); history.replaceState(null, "", "/"); } };
}

it("offers the identity provider beside the password when the brand takes either", async () => {
  const { container, done } = await mountLogin("local_and_oidc");
  expect(container.textContent).toContain("Continue with single sign-on");
  expect(container.textContent).toContain("or");
  expect(container.querySelector('input[type="password"]')).not.toBeNull();
  await done();
});

it("shows only the password form when the brand has no identity provider", async () => {
  const { container, done } = await mountLogin("local");
  expect(container.textContent).not.toContain("single sign-on");
  expect(container.querySelector('input[type="password"]')).not.toBeNull();
  await done();
});

it("tells a customer why the provider sign-in came back, without a password form, and drops the code from the address", async () => {
  const { container, done } = await mountLogin("oidc", "?sso_error=unknown_customer&lang=fr");
  expect(container.textContent).toContain("We couldn't find a customer with that email address");
  expect(container.textContent).toContain("Continue with single sign-on");
  expect(container.querySelector('input[type="password"]')).toBeNull();
  expect(container.textContent).not.toContain("unknown_customer");
  expect(location.search).toBe("?lang=fr");
  await done();
  const unknown = await mountLogin("oidc", "?sso_error=made_up_by_a_link");
  expect(unknown.container.textContent).toContain("We couldn't sign you in");
  await unknown.done();
});

it("stays on the portal after sign out instead of going straight back to the provider", async () => {
  const { container, done } = await mountLogin("oidc", "?signed_out=1");
  expect(container.querySelector('[role="status"]')).toBeNull();
  expect(container.textContent).toContain("Continue with single sign-on");
  expect(location.search).toBe("");
  await done();
});


it("shows list loading, empty, error and ticket rows", async () => {
  const container = document.createElement("div"); document.body.append(container);
  const root = createRoot(container);
  let resolve!: (value: { data: []; next_cursor: null }) => void;
  const list = vi.spyOn(customerPortal, "tickets").mockImplementationOnce(() => new Promise((r) => { resolve = r; }));
  await act(async () => root.render(<QueryClientProvider client={queryClient}><TicketList slug="list-test" helpURL="https://help.example" /></QueryClientProvider>));
  expect(container.textContent).toContain("Loading");
  await act(async () => { resolve({ data: [], next_cursor: null }); await Promise.resolve(); });
  await vi.waitFor(() => expect(container.textContent).toContain("You have no requests"));
  // Starting a request is offered even before there is one.
  expect(container.textContent).toContain("New request");
  expect(container.querySelector('a[href="https://help.example"]')).not.toBeNull();
  await act(async () => root.unmount()); clearCustomer();
  list.mockRejectedValueOnce(new Error("unavailable"));
  const next = createRoot(container);
  await act(async () => next.render(<QueryClientProvider client={queryClient}><TicketList slug="list-error" helpURL="https://help.example" /></QueryClientProvider>));
  await vi.waitFor(() => expect(container.textContent).toContain("Something went wrong"));
  await act(async () => next.unmount()); clearCustomer();
  list.mockResolvedValueOnce({ data: [{ id: "1", number: 42, subject: "Delivery", status: "open", created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" }], next_cursor: null });
  const rows = createRoot(container);
  await act(async () => rows.render(<QueryClientProvider client={queryClient}><TicketList slug="list-rows" helpURL="https://help.example" /></QueryClientProvider>));
  await vi.waitFor(() => expect(container.textContent).toContain("Delivery"));
  expect(container.textContent).toContain("Open");
  expect(container.querySelector("a")?.tabIndex).toBe(0);
  await act(async () => rows.unmount()); container.remove();
});

it("loads a transcript and submits a reply with the keyboard", async () => {
  vi.spyOn(customerPortal, "ticket").mockResolvedValue({ id: "1", number: 42, subject: "Delivery", status: "open", created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" });
  vi.spyOn(customerPortal, "messages").mockResolvedValue({ data: [{ id: "m", direction: "outbound", body_text: "We are checking.", created_at: "2026-01-01T00:00:00Z", attachments: [] }], next_cursor: null });
  const reply = vi.spyOn(customerPortal, "reply").mockResolvedValue({ id: "n", direction: "inbound", body_text: "Thanks", created_at: "2026-01-01T00:00:00Z", attachments: [] });
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  await act(async () => root.render(<QueryClientProvider client={queryClient}><Ticket slug="detail" id="1" /></QueryClientProvider>));
  await vi.waitFor(() => expect(container.textContent).toContain("We are checking."));
  const input = container.querySelector("textarea")!;
  await act(async () => { input.focus(); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Thanks"); input.dispatchEvent(new Event("input", { bubbles: true })); });
  expect(document.activeElement).toBe(input);
  const button = container.querySelector('button[type="submit"]')! as HTMLButtonElement;
  await act(async () => { button.focus(); button.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); button.click(); });
  await vi.waitFor(() => expect(reply).toHaveBeenCalledWith("detail", "1", "Thanks", []));
  await act(async () => root.unmount()); container.remove();
});

it("shows the files of a message: a picture small, anything else as a link, opening in a new tab", async () => {
  vi.spyOn(customerPortal, "ticket").mockResolvedValue({ id: "1", number: 42, subject: "Delivery", status: "open", created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" });
  vi.spyOn(customerPortal, "messages").mockResolvedValue({ data: [{ id: "m", direction: "inbound", body_text: "See attached", created_at: "2026-01-01T00:00:00Z", attachments: [
    { id: "a", filename: "screenshot.png", content_type: "image/png", size_bytes: 2048, url: "https://api.example/v1/attachments/a?exp=1&sig=x" },
    { id: "b", filename: "invoice.pdf", content_type: "application/pdf", size_bytes: 4096, url: "https://api.example/v1/attachments/b?exp=1&sig=y" },
  ] }], next_cursor: null });
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  await act(async () => root.render(<QueryClientProvider client={queryClient}><Ticket slug="files" id="1" /></QueryClientProvider>));
  await vi.waitFor(() => expect(container.textContent).toContain("screenshot.png"));
  const links = [...container.querySelectorAll<HTMLAnchorElement>('ul[aria-label="Attachments"] a')];
  expect(links.map((a) => a.getAttribute("href"))).toEqual(["https://api.example/v1/attachments/a?exp=1&sig=x", "https://api.example/v1/attachments/b?exp=1&sig=y"]);
  expect(links.every((a) => a.target === "_blank" && a.rel.includes("noopener"))).toBe(true);
  expect(links[0].querySelector("img")).not.toBeNull();
  expect(links[1].querySelector("img")).toBeNull();
  await act(async () => root.unmount()); container.remove();
});

it("shows detail loading, empty conversation and errors", async () => {
  const ticket = { id: "1", number: 42, subject: "Delivery", status: "open", created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" };
  let resolve!: (value: typeof ticket) => void;
  const getTicket = vi.spyOn(customerPortal, "ticket").mockImplementationOnce(() => new Promise((r) => { resolve = r; }));
  vi.spyOn(customerPortal, "messages").mockResolvedValue({ data: [], next_cursor: null });
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  await act(async () => root.render(<QueryClientProvider client={queryClient}><Ticket slug="detail-empty" id="1" /></QueryClientProvider>));
  expect(container.textContent).toContain("Loading");
  await act(async () => { resolve(ticket); await Promise.resolve(); });
  await vi.waitFor(() => expect(container.textContent).toContain("No messages yet"));
  await act(async () => root.unmount()); clearCustomer();
  getTicket.mockRejectedValueOnce(new Error("missing"));
  const error = createRoot(container);
  await act(async () => error.render(<QueryClientProvider client={queryClient}><Ticket slug="detail-error" id="1" /></QueryClientProvider>));
  await vi.waitFor(() => expect(container.textContent).toContain("Something went wrong"));
  expect(container.querySelector("textarea")).toBeNull();
  await act(async () => error.unmount()); container.remove();
});

it("clears cached tickets when a refresh changes the customer", async () => {
  const token = (sub: string) => `header.${btoa(JSON.stringify({ sub }))}.signature`;
  const fetch = vi.fn().mockResolvedValueOnce(json({ access_token: token("first") })).mockResolvedValueOnce(json({ access_token: token("second") }));
  vi.stubGlobal("fetch", fetch);
  await refreshCustomer("acme");
  queryClient.setQueryData(["customerPortal", "acme", "tickets"], ["first customer's ticket"]);
  await refreshCustomer("acme");
  expect(queryClient.getQueryData(["customerPortal", "acme", "tickets"])).toBeUndefined();
});

it("refreshes an expired session before signing out", async () => {
  const fetch = vi.fn().mockResolvedValueOnce(json({ access_token: "old" })).mockResolvedValueOnce(json({}, 401)).mockResolvedValueOnce(json({ access_token: "new" })).mockResolvedValueOnce(new Response(null, { status: 204 }));
  vi.stubGlobal("fetch", fetch);
  await customerPortal.login("acme", "a@example.com", "password");
  await customerPortal.logout("acme");
  expect(JSON.parse(fetch.mock.calls[2][1].body)).toEqual({ workspace_slug: "acme" });
  expect(fetch.mock.calls[3][1].headers.Authorization).toBe("Bearer new");
});

it("treats a revoked session as signed out but preserves state on network failure", async () => {
  const fetch = vi.fn().mockResolvedValueOnce(json({ access_token: "old" })).mockResolvedValueOnce(json({}, 401)).mockResolvedValueOnce(json({}, 401));
  vi.stubGlobal("fetch", fetch);
  await customerPortal.login("acme", "a@example.com", "password");
  queryClient.setQueryData(["customerPortal", "acme", "tickets"], ["private"]);
  await customerPortal.logout("acme");
  expect(queryClient.getQueryData(["customerPortal", "acme", "tickets"])).toBeUndefined();
  fetch.mockResolvedValueOnce(json({ access_token: "old" })).mockRejectedValueOnce(new Error("offline"));
  await customerPortal.login("acme", "a@example.com", "password");
  queryClient.setQueryData(["customerPortal", "acme", "tickets"], ["private"]);
  await expect(customerPortal.logout("acme")).rejects.toThrow("offline");
  expect(queryClient.getQueryData(["customerPortal", "acme", "tickets"])).toEqual(["private"]);
});

it("keeps a new reply visible on an older message page", async () => {
  vi.spyOn(customerPortal, "ticket").mockResolvedValue({ id: "1", number: 42, subject: "Delivery", status: "open", created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" });
  const newer = { id: "new", direction: "inbound" as const, body_text: "Latest reply", created_at: "2026-01-02T00:00:00Z", attachments: [] };
  let sent = false;
  vi.spyOn(customerPortal, "messages").mockImplementation(async (_slug, _id, cursor) => cursor ? { data: [{ id: "old", direction: "outbound", body_text: "Older message", created_at: "2026-01-01T00:00:00Z", attachments: [] }], next_cursor: null } : { data: sent ? [newer] : [], next_cursor: "older" });
  vi.spyOn(customerPortal, "reply").mockImplementation(async () => { sent = true; return newer; });
  const container = document.createElement("div"); document.body.append(container); const root = createRoot(container);
  await act(async () => root.render(<QueryClientProvider client={queryClient}><Ticket slug="pagination" id="1" /></QueryClientProvider>));
  await vi.waitFor(() => expect(container.textContent).toContain("Next"));
  await act(async () => { [...container.querySelectorAll("button")].find((b) => b.textContent === "Next")!.click(); });
  await vi.waitFor(() => expect(container.textContent).toContain("Older message"));
  const input = container.querySelector("textarea")!;
  await act(async () => { Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, "Latest reply"); input.dispatchEvent(new Event("input", { bubbles: true })); });
  await act(async () => { container.querySelector<HTMLButtonElement>('button[type="submit"]')!.click(); });
  await vi.waitFor(() => expect(container.textContent).toContain("Latest reply"));
  expect(container.textContent).toContain("Older message");
  await act(async () => root.unmount()); container.remove();
});

it("leaves history untouched when there is no reset token", () => {
  history.replaceState(null, "", "/portal/acme/reset#section");
  const replace = vi.spyOn(history, "replaceState");
  expect(captureResetToken()).toBe("");
  expect(replace).not.toHaveBeenCalled();
  expect(location.hash).toBe("#section");
  replace.mockRestore();
  history.replaceState(null, "", "/");
});

describe("portal home and request list", () => {
  const row = (id: string, number: number, subject: string, status: string) => ({ id, number, subject, status, created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" });
  async function mount(node: ReactNode) {
    const container = document.createElement("div"); document.body.append(container);
    const root = createRoot(container);
    await act(async () => root.render(<QueryClientProvider client={queryClient}>{node}</QueryClientProvider>));
    return { container, done: async () => { await act(async () => root.unmount()); container.remove(); } };
  }
  it("filters the loaded requests by search text and status", async () => {
    vi.spyOn(customerPortal, "tickets").mockResolvedValue({ data: [row("1", 7, "Printer jam", "open"), row("2", 8, "Invoice copy", "solved")], next_cursor: null });
    const { container, done } = await mount(<TicketList slug="filter-test" helpURL="https://help.example" />);
    await vi.waitFor(() => expect(container.textContent).toContain("Invoice copy"));
    const search = container.querySelector('input[type="search"]') as HTMLInputElement;
    const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => { set.call(search, "#8"); search.dispatchEvent(new Event("input", { bubbles: true })); });
    expect(container.textContent).toContain("Invoice copy");
    expect(container.textContent).not.toContain("Printer jam");
    await act(async () => { set.call(search, ""); search.dispatchEvent(new Event("input", { bubbles: true })); });
    const solved = [...container.querySelectorAll("button")].find((b) => b.textContent === "Solved")!;
    await act(async () => solved.click());
    expect(container.textContent).toContain("Invoice copy");
    expect(container.textContent).not.toContain("Printer jam");
    expect(solved.getAttribute("aria-pressed")).toBe("true");
    await done();
  });
  it("shows the help center's real topics and featured articles and a search that goes to the knowledge base", async () => {
    vi.spyOn(customerPortal, "help").mockResolvedValue({ title: "Help", collections: [{ id: "c", name: "PIX", slug: "pix", description: "", article_count: 2 }], featured: [{ id: "a", title: "Reset a terminal", slug: "reset", excerpt: "", path: "/c/pix/reset" }] });
    const { container, done } = await mount(<PortalHome slug="home-test" helpURL="https://help.example/" signedIn={false} />);
    await vi.waitFor(() => expect(container.textContent).toContain("PIX"));
    expect(container.querySelector('a[href="https://help.example/c/pix"]')).not.toBeNull();
    expect(container.querySelector('a[href="https://help.example/c/pix/reset"]')).not.toBeNull();
    expect(container.querySelector('form[action="https://help.example/search"]')).not.toBeNull();
    expect(container.textContent).toContain("2 articles");
    expect(container.textContent).not.toMatch(/views|popular/i);
    await done();
  });
});
