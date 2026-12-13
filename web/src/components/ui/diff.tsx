// The word diff of two texts, readable without colour: insertions are underlined <ins>,
// removals struck through <del>, and a screen reader hears each marked as such.

import { useMemo } from "react";
import { useTranslation } from "react-i18next";
import { diffWords, htmlToText } from "@/lib/diff";
import { cn } from "@/lib/cn";

export function Diff({ before, after, className }: { before: string; after: string; className?: string }) {
  const { t } = useTranslation("ui");
  const ops = useMemo(() => diffWords(before, after), [before, after]);
  return (
    <p className={cn("whitespace-pre-wrap break-words text-[13px] leading-[22px] text-fg", className)}>
      {ops.map((o, i) =>
        o.type === "same" ? (
          <span key={i}>{o.text}</span>
        ) : o.type === "ins" ? (
          <ins key={i} className="rounded-xs bg-tone-green-soft text-tone-green underline decoration-1 underline-offset-2">
            <span className="sr-only">{t("diff.added")}</span>
            {o.text}
          </ins>
        ) : (
          <del key={i} className="rounded-xs bg-tone-red-soft text-tone-red line-through decoration-1">
            <span className="sr-only">{t("diff.removed")}</span>
            {o.text}
          </del>
        ),
      )}
    </p>
  );
}

type Doc = { title: string; body_html?: string };

/** What changed between two versions of a document: its title, then its text. */
export function DocDiff({ older, newer, className }: { older: Doc; newer: Doc; className?: string }) {
  const text = (d: Doc) => `${d.title}\n${htmlToText(d.body_html ?? "")}`;
  return <Diff before={text(older)} after={text(newer)} className={className} />;
}
