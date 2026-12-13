// An article's history: its saved revisions, newest first, each readable, comparable with the
// article now or the revision before it, and restorable as a new revision.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { RotateCcw } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { ArticleStatus } from "@/components/kb/ArticleStatus";
import { Avatar } from "@/components/ui/avatar";
import { Button } from "@/components/ui/button";
import { useConfirm } from "@/components/ui/confirm";
import { Drawer } from "@/components/ui/dialog";
import { DocDiff } from "@/components/ui/diff";
import { EmptyState } from "@/components/ui/empty";
import { Select } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { toast } from "@/components/ui/toast";
import { api } from "@/lib/api/endpoints";
import type { KbArticle } from "@/lib/api/types";
import { cn } from "@/lib/cn";
import { fullDate, relLong } from "@/lib/format";
import { q, qk } from "@/lib/queries";
import { sanitizeHtml } from "@/lib/sanitize";

type Mode = "none" | "current" | "previous";

export function RevisionDrawer({
  article,
  open,
  onOpenChange,
  canRestore,
  dirty,
  onRestored,
}: {
  article: KbArticle;
  open: boolean;
  onOpenChange: (o: boolean) => void;
  canRestore: boolean;
  /** Unsaved edits in the editor, which a restore discards. */
  dirty: boolean;
  onRestored: (a: KbArticle) => void;
}) {
  const { t } = useTranslation("kb");
  const qc = useQueryClient();
  const confirm = useConfirm();
  const list = useQuery({ ...q.kbRevisions(article.id), enabled: open });
  const [picked, setPicked] = useState<number | null>(null);
  const [mode, setMode] = useState<Mode>("none");
  const revs = list.data ?? [];
  const idx = Math.max(0, revs.findIndex((r) => r.number === picked));
  const sel = revs[idx];
  const prev = revs[idx + 1];
  const rev = useQuery({ ...q.kbRevision(article.id, sel?.number ?? 0), enabled: open && !!sel });
  const prevRev = useQuery({ ...q.kbRevision(article.id, prev?.number ?? 0), enabled: open && !!prev && mode === "previous" });

  const restore = useMutation({
    mutationFn: (n: number) => api.kb.articles.restoreRevision(article.id, n, article.version),
    onSuccess: (a) => {
      void qc.invalidateQueries({ queryKey: qk.kbRevisions(article.id) });
      onRestored(a);
      toast.success(t("history.restored"));
      onOpenChange(false);
    },
    onError: (e) => toast.error(e),
  });

  const compared = mode === "current" ? { older: rev.data, newer: article } : mode === "previous" ? { older: prevRev.data, newer: rev.data } : null;

  return (
    <Drawer open={open} onOpenChange={onOpenChange} title={t("history.title")} width={900}>
      {list.isLoading ? (
        <div className="flex flex-col gap-3 p-4">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-9 w-full" />
          ))}
        </div>
      ) : !revs.length ? (
        <EmptyState compact art="kb" title={t("history.empty")} description={t("history.emptyHint")} />
      ) : (
        <div className="flex h-full min-h-0 flex-col md:flex-row">
          <ol className="max-h-[38vh] shrink-0 overflow-y-auto border-b border-line p-2 md:max-h-none md:w-[260px] md:border-b-0 md:border-r" aria-label={t("history.list")}>
            {revs.map((r) => (
              <li key={r.id}>
                <button
                  type="button"
                  onClick={() => setPicked(r.number)}
                  aria-current={sel?.number === r.number ? "true" : undefined}
                  className={cn(
                    "flex w-full items-start gap-2.5 rounded-md px-2.5 py-2 text-left outline-none transition-colors focus-visible:shadow-[0_0_0_2px_var(--focus)]",
                    sel?.number === r.number ? "bg-active" : "hover:bg-hover",
                  )}
                >
                  <Avatar name={r.author?.name ?? "?"} src={r.author?.avatar_url} size="xs" className="mt-0.5" />
                  <span className="min-w-0 flex-1">
                    <span className="flex items-center gap-1.5 text-[12.5px] font-medium text-fg">
                      <span className="mono text-fg-3">#{r.number}</span>
                      <span title={fullDate(r.created_at)}>{relLong(r.created_at)}</span>
                      {r.number === article.revision && <span className="rounded-sm bg-tone-green-soft px-1 text-[10.5px] font-medium text-tone-green">{t("history.current")}</span>}
                    </span>
                    <span className="block truncate text-[11.5px] text-fg-3">{r.author?.name ?? t("history.api")}</span>
                    {r.summary && <span className="mt-0.5 line-clamp-2 text-[11.5px] text-fg-2">{r.summary}</span>}
                  </span>
                </button>
              </li>
            ))}
          </ol>
          <div className="flex min-h-0 min-w-0 flex-1 flex-col">
            {sel && (
              <div className="flex shrink-0 flex-wrap items-center gap-2 border-b border-line px-4 py-2">
                <span className="mono text-[12.5px] text-fg-3">#{sel.number}</span>
                <ArticleStatus status={sel.status} />
                <span className="min-w-0 flex-1 truncate text-[12.5px] text-fg-3">{t("history.by", { name: sel.author?.name ?? t("history.api"), when: fullDate(sel.created_at) })}</span>
                <Select
                  size="sm"
                  className="w-52"
                  aria-label={t("history.compare")}
                  value={mode}
                  onChange={setMode}
                  options={[
                    { value: "none", label: t("history.compareNone") },
                    { value: "current", label: t("history.compareCurrent") },
                    { value: "previous", label: t("history.comparePrevious") },
                  ]}
                />
                {canRestore && (
                  <Button
                    size="sm"
                    icon={<RotateCcw />}
                    loading={restore.isPending}
                    onClick={() =>
                      confirm.show(dirty ? `${t("history.restoreBody")} ${t("history.restoreDirty")}` : t("history.restoreBody"), () => restore.mutateAsync(sel.number), {
                        title: t("history.restoreTitle", { n: sel.number }),
                        confirmLabel: t("history.restore"),
                      })
                    }
                  >
                    {t("history.restore")}
                  </Button>
                )}
              </div>
            )}
            <div className="min-h-0 flex-1 overflow-y-auto px-6 pb-12 pt-5">
              {sel && (sel.restored_from || sel.summary || sel.note) && (
                <dl className="mb-4 flex flex-col gap-1.5 rounded-md bg-sunken px-3 py-2.5 text-[12.5px]">
                  {sel.restored_from ? <dd className="text-fg-2">{t("history.restoredFrom", { n: sel.restored_from })}</dd> : null}
                  {sel.summary && (
                    <div>
                      <dt className="label-caps">{t("history.summary")}</dt>
                      <dd className="text-fg">{sel.summary}</dd>
                    </div>
                  )}
                  {sel.note && (
                    <div>
                      <dt className="label-caps">{t("history.note")}</dt>
                      <dd className="whitespace-pre-wrap text-fg">{sel.note}</dd>
                    </div>
                  )}
                </dl>
              )}
              {mode === "previous" && !prev ? (
                <p className="text-[13px] text-fg-3">{t("history.noPrevious")}</p>
              ) : compared ? (
                compared.older && compared.newer ? (
                  <>
                    <p className="mb-3 text-xs text-fg-3">{t("history.diffLegend")}</p>
                    <DocDiff older={compared.older} newer={compared.newer} />
                  </>
                ) : (
                  <Skeleton className="h-24 w-full" />
                )
              ) : rev.data ? (
                <article>
                  <h1 className="text-[22px] font-semibold leading-[28px] tracking-[-0.025em] text-fg">{rev.data.title}</h1>
                  {rev.data.body_html ? <div className="tiptap prose-od mt-4" dangerouslySetInnerHTML={{ __html: sanitizeHtml(rev.data.body_html) }} /> : <p className="mt-4 text-[13px] text-fg-3">{t("history.blank")}</p>}
                </article>
              ) : (
                <div className="flex flex-col gap-3">
                  <Skeleton className="h-6 w-1/2" />
                  <Skeleton className="h-3 w-full" />
                  <Skeleton className="h-3 w-5/6" />
                </div>
              )}
            </div>
          </div>
        </div>
      )}
    </Drawer>
  );
}
