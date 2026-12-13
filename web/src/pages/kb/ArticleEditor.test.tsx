import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "@/i18n";
import { ConfirmProvider } from "@/components/ui/confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError } from "@/lib/api/client";
import { api } from "@/lib/api/endpoints";
import type { KbArticle, KbRevision, Role } from "@/lib/api/types";
import { useSession } from "@/lib/session";
import { installMock } from "@/mock";
import { db } from "@/mock/db";
import ArticleEditor from "./ArticleEditor";

vi.mock("@tanstack/react-router", () => ({
  getRouteApi: () => ({ useParams: () => ({ articleId: "a1" }), useSearch: () => ({}) }),
  useBlocker: () => ({ status: "idle" }),
  useNavigate: () => vi.fn(),
  Link: ({ children }: { children: ReactNode }) => <a>{children}</a>,
}));
vi.mock("@/app/RootLayout", () => ({ useDocumentTitle: () => {} }));
vi.mock("@/app/useBreadcrumbs", () => ({ usePageCrumb: () => {} }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const article: KbArticle = {
  id: "a1",
  collection_id: null,
  title: "Refunds",
  slug: "refunds",
  excerpt: "",
  body_html: "<p>Refund within 30 days.</p>",
  status: "published",
  author: null,
  views: 0,
  published_at: "2026-10-01T00:00:00Z",
  updated_at: "2026-10-01T00:00:00Z",
  path: "/a/refunds",
  version: 1,
  revision: 2,
  service_definition_id: null,
};
const revision = (n: number, over: Partial<KbRevision> = {}): KbRevision => ({
  id: `r${n}`,
  number: n,
  title: `Refunds v${n}`,
  excerpt: "",
  status: "published",
  author: null,
  summary: "",
  note: "",
  restored_from: null,
  created_at: "2026-10-01T00:00:00Z",
  ...over,
});

const settle = () => act(async () => new Promise((r) => setTimeout(r, 40)));
async function type(field: HTMLTextAreaElement | HTMLInputElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), "value")!.set!;
  await act(async () => {
    set.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("ArticleEditor", () => {
  installMock();
  let el: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    Element.prototype.scrollIntoView = () => {};
    // The wide layout: the details column with the revision fields.
    vi.stubGlobal("matchMedia", (query: string) => ({ matches: true, media: query, addEventListener: () => {}, removeEventListener: () => {} }));
    el = document.createElement("div");
    document.body.appendChild(el);
    root = createRoot(el);
    vi.spyOn(api.kb.articles, "get").mockResolvedValue(article);
    vi.spyOn(api.serviceRequests, "definitions").mockResolvedValue({
      data: [{ id: "def1", slug: "refund", name: "Refund request", description: "", team_id: null, active: true, customer_visible: true, position: 0, version: 1, updated_at: "" }],
      next_cursor: null,
    });
  });
  afterEach(() => {
    act(() => root.unmount());
    el.remove();
    document.body.innerHTML = "";
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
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
              <ArticleEditor />
            </ConfirmProvider>
          </TooltipProvider>
        </QueryClientProvider>,
      ),
    );
    await settle();
  };
  const title = () => el.querySelector<HTMLTextAreaElement>("textarea")!;
  const button = (label: string, scope: ParentNode = document) => [...scope.querySelectorAll("button")].find((b) => b.textContent?.trim() === label) as HTMLElement;
  const click = (n: HTMLElement) => act(async () => n.click());
  const field = (label: string) => document.getElementById([...document.querySelectorAll("label")].find((l) => l.textContent?.startsWith(label))!.htmlFor) as HTMLInputElement;

  it("sends the version with a save, with the optional summary, note and linked request, and clears the notes after", async () => {
    const update = vi.spyOn(api.kb.articles, "update").mockResolvedValue({ ...article, title: "Refunds 2", version: 2, revision: 3, service_definition_id: "def1" });
    await mount();
    expect(el.textContent).toContain("Linked request");
    await type(title(), "Refunds 2");
    await type(field("Change summary (public)"), "Clarified the window");
    await type(field("Internal note"), "Asked by support");
    const select = field("Linked request");
    await act(async () => {
      select.focus();
      select.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await click([...document.querySelectorAll('[role="option"]')].find((o) => o.textContent === "Refund request") as HTMLElement);
    await click(button("Save"));
    await settle();
    expect(update).toHaveBeenCalledWith("a1", expect.objectContaining({ version: 1, title: "Refunds 2", revision_summary: "Clarified the window", revision_note: "Asked by support", service_definition_id: "def1" }));
    expect(field("Change summary (public)").value).toBe("");
    expect(field("Internal note").value).toBe("");
  });

  it("hides the linked request from roles that cannot read request types", async () => {
    await mount("agent");
    expect(el.textContent).not.toContain("Linked request");
    expect(api.serviceRequests.definitions).not.toHaveBeenCalled();
  });

  it("offers to reload when someone saved a newer version, and overwrites nothing on its own", async () => {
    vi.spyOn(api.kb.articles, "update").mockRejectedValue(new ApiError({ status: 409, detail: "This article was changed by someone else. Reload it before saving." }));
    await mount();
    await type(title(), "My edit");
    vi.mocked(api.kb.articles.get).mockResolvedValue({ ...article, title: "Their edit", version: 2 });
    await click(button("Save"));
    await settle();
    expect(document.body.textContent).toContain("This article changed");
    expect(title().value).toBe("My edit");
    await click(button("Reload"));
    await settle();
    expect(document.body.textContent).not.toContain("This article changed");
    expect(title().value).toBe("Their edit");
  });

  it("does not call a slug conflict a stale version", async () => {
    vi.spyOn(api.kb.articles, "update").mockRejectedValue(new ApiError({ status: 409, detail: "another article already uses this slug" }));
    await mount();
    await type(title(), "My edit");
    await click(button("Save"));
    await settle();
    expect(document.body.textContent).not.toContain("This article changed");
  });

  it("restores a revision from the history after confirming, with the version it opened", async () => {
    vi.spyOn(api.kb.articles, "revisions").mockResolvedValue({ data: [revision(2, { summary: "Longer window" }), revision(1, { note: "First draft", restored_from: null })], next_cursor: null });
    vi.spyOn(api.kb.articles, "revision").mockImplementation(async (_id, n) => ({ ...revision(n), body_html: `<p>Body of ${n}</p><script>alert(1)</script>` }));
    const restore = vi.spyOn(api.kb.articles, "restoreRevision").mockResolvedValue({ ...article, title: "Refunds v1", version: 3 });
    await mount();
    await click(button("History"));
    await settle();
    expect(document.body.textContent).toContain("Longer window");
    await click([...document.querySelectorAll("ol button")].find((b) => b.textContent?.includes("#1")) as HTMLElement);
    await settle();
    expect(document.body.textContent).toContain("First draft");
    expect(document.body.textContent).toContain("Body of 1");
    expect(document.body.innerHTML).not.toContain("<script");
    await click(button("Restore this revision"));
    await click([...document.querySelectorAll('[role="alertdialog"] button, [role="dialog"] button')].filter((b) => b.textContent?.trim() === "Restore this revision").pop() as HTMLElement);
    await settle();
    expect(restore).toHaveBeenCalledWith("a1", 1, 1);
    expect(title().value).toBe("Refunds v1");
  });
});
