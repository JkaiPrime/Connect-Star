import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "@/i18n";
import { ConfirmProvider } from "@/components/ui/confirm";
import { TooltipProvider } from "@/components/ui/tooltip";
import { api } from "@/lib/api/endpoints";
import type { WikiPage, WikiRevision } from "@/lib/api/types";
import { HistoryDrawer } from "./HistoryDrawer";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const rev = (n: number, over: Partial<WikiRevision> = {}): WikiRevision => ({
  id: `r${n}`,
  number: n,
  title: "Refunds",
  icon: "",
  author: { id: "u1", name: "Ana", email: "ana@example.test", avatar_url: null },
  created_at: "2026-10-01T00:00:00Z",
  updated_at: "2026-10-01T00:00:00Z",
  ...over,
});
const bodies: Record<string, string> = { r3: "<p>Refund within 40 days.</p>", r2: "<p>Refund within 30 days.</p>" };
const page = { id: "p1", title: "Refunds", body_html: "<p>Refund within 40 days.</p>" } as WikiPage;

const settle = () => act(async () => new Promise((r) => setTimeout(r, 30)));

describe("Wiki HistoryDrawer", () => {
  let el: HTMLDivElement;
  let root: Root;
  beforeEach(async () => {
    // jsdom lacks what Radix Select calls when it opens.
    Element.prototype.scrollIntoView = () => {};
    el = document.createElement("div");
    document.body.appendChild(el);
    root = createRoot(el);
    vi.spyOn(api.wiki, "revisions").mockResolvedValue({ data: [rev(3, { summary: "Longer window", restored_from: 1 }), rev(2)], next_cursor: null });
    vi.spyOn(api.wiki, "revision").mockImplementation(async (_id, rid) => ({ ...rev(Number(rid.slice(1))), body_html: bodies[rid] }));
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    await act(async () =>
      root.render(
        <QueryClientProvider client={qc}>
          <TooltipProvider>
            <ConfirmProvider>
              <HistoryDrawer page={page} open onOpenChange={() => {}} canRestore onRestored={() => {}} />
            </ConfirmProvider>
          </TooltipProvider>
        </QueryClientProvider>,
      ),
    );
    await settle();
  });
  afterEach(() => {
    act(() => root.unmount());
    el.remove();
    document.body.innerHTML = "";
    vi.restoreAllMocks();
  });

  it("numbers each revision and shows its summary and where it was restored from", () => {
    const text = document.body.textContent ?? "";
    expect(text).toContain("#3");
    expect(text).toContain("#2");
    expect(text).toContain("Longer window");
    expect(text).toContain("Restored from revision 1");
  });

  it("compares the selected revision with the previous one, marking insertions and removals", async () => {
    const select = document.querySelector<HTMLElement>('[aria-label="Compare"]')!;
    await act(async () => {
      select.focus();
      select.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    const option = [...document.querySelectorAll('[role="option"]')].find((o) => o.textContent?.includes("previous revision")) as HTMLElement;
    await act(async () => option.click());
    await settle();
    expect(document.querySelector("ins")?.textContent).toContain("40");
    expect(document.querySelector("del")?.textContent).toContain("30");
  });
});
