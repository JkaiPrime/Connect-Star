import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "@/i18n";
import { ApiError } from "@/lib/api/client";
import { api } from "@/lib/api/endpoints";
import type { TicketServiceRequest } from "@/lib/api/types";
import { ServiceRequestCard } from "./ServiceRequestCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const request: TicketServiceRequest = {
  definition_id: "d1",
  definition_name: "Merchant onboarding",
  version: 3,
  has_sensitive: true,
  can_reveal: true,
  created_at: "2026-10-01T00:00:00Z",
  display: {
    rows: [
      { key: "nome", label: "Name", value: "Acme" },
      { key: "responsavel_cpf", label: "Owner CPF", value: "•••.•••.•••-09", masked: true },
    ],
    tables: [{ key: "socios", label: "Partners", columns: ["Name", "Share"], rows: [["Ana", "60%"], ["Bia", "40%"]] }],
  },
};

const settle = () => act(async () => new Promise((r) => setTimeout(r, 20)));

describe("ServiceRequestCard", () => {
  let el: HTMLDivElement;
  let root: Root;
  let qc: QueryClient;
  beforeEach(() => {
    el = document.createElement("div");
    document.body.appendChild(el);
    root = createRoot(el);
    qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  });
  afterEach(() => {
    act(() => root.unmount());
    el.remove();
    vi.restoreAllMocks();
  });

  const mount = async (data: TicketServiceRequest | null) => {
    vi.spyOn(api.serviceRequests, "ofTicket").mockResolvedValue(data);
    await act(async () =>
      root.render(
        <QueryClientProvider client={qc}>
          <ServiceRequestCard ticketId="t1" />
        </QueryClientProvider>,
      ),
    );
    await settle();
  };
  const button = (label: string) => [...el.querySelectorAll("button")].find((b) => b.textContent?.includes(label))!;

  it("shows the name, version, labelled rows and a real table per group", async () => {
    await mount(request);
    expect(el.textContent).toContain("Merchant onboarding");
    expect(el.textContent).toContain("version 3");
    expect(el.querySelector("dl")?.textContent).toContain("Owner CPF");
    expect(el.querySelector("dl")?.textContent).toContain("•••.•••.•••-09");
    expect([...el.querySelectorAll("th")].map((h) => h.textContent)).toEqual(["Name", "Share"]);
    expect(el.querySelectorAll("tbody tr")).toHaveLength(2);
  });

  it("renders nothing when the ticket has no structured request", async () => {
    await mount(null);
    expect(el.innerHTML).toBe("");
  });

  it("offers no reveal when nothing is sensitive", async () => {
    await mount({ ...request, has_sensitive: false });
    expect(el.textContent).not.toContain("Reveal sensitive data");
  });

  it("offers no reveal without the reveal permission", async () => {
    await mount({ ...request, can_reveal: false });
    expect(el.textContent).not.toContain("Reveal sensitive data");
  });

  it("reveals sensitive values only until hidden, and keeps them out of the query cache", async () => {
    const reveal = vi.spyOn(api.serviceRequests, "reveal").mockResolvedValue({ values: { responsavel_cpf: "123.456.789-09", "socios.0.documento": "99.999.999/0001-91" } });
    await mount(request);
    await act(async () => button("Reveal sensitive data").click());
    await settle();
    expect(reveal).toHaveBeenCalledWith("t1");
    expect(el.textContent).toContain("123.456.789-09");
    expect(el.textContent).toContain("99.999.999/0001-91");
    expect(JSON.stringify(qc.getQueryCache().getAll().map((q) => q.state.data))).not.toContain("123.456.789-09");
    await act(async () => button("Hide").click());
    await settle();
    expect(el.textContent).not.toContain("123.456.789-09");
    expect(el.textContent).toContain("•••.•••.•••-09");
    expect(button("Reveal sensitive data")).toBeTruthy();
  });

  it("explains calmly when the reader may not change the ticket", async () => {
    vi.spyOn(api.serviceRequests, "reveal").mockRejectedValue(new ApiError({ status: 404, detail: "Ticket not found" }));
    await mount(request);
    await act(async () => button("Reveal sensitive data").click());
    await settle();
    expect(el.textContent).toContain("You can read this request, but only people who can change it reveal sensitive data.");
    expect(el.textContent).not.toContain("123.456.789-09");
  });
});
