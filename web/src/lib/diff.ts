// A word-level diff of two texts (LCS over words and the spaces between them), for the
// revision histories of articles and pages. Plain text only: htmlToText strips the markup.

export type DiffOp = { type: "same" | "ins" | "del"; text: string };

const BLOCKS = "p,div,li,h1,h2,h3,h4,h5,h6,tr,blockquote,pre";

/** The readable text of stored HTML, one line per block. Parsed inert: nothing runs or loads. */
export function htmlToText(html: string): string {
  const doc = new DOMParser().parseFromString(html, "text/html");
  doc.body.querySelectorAll("script,style").forEach((el) => el.remove());
  doc.body.querySelectorAll("br").forEach((br) => br.replaceWith("\n"));
  doc.body.querySelectorAll(BLOCKS).forEach((el) => el.append("\n"));
  return (doc.body.textContent ?? "")
    .replace(/[ \t\u00a0]+/g, " ")
    .replace(/ ?\n[\s]*/g, "\n")
    .trim();
}

const tokens = (s: string) => s.match(/\s+|\S+/g) ?? [];

// shortcut: past this many cells the table is skipped and the text shows as one removal and one insertion.
const MAX_CELLS = 4_000_000;

/** What changed from `a` to `b`; adjacent tokens of one kind are one op. */
export function diffWords(a: string, b: string): DiffOp[] {
  const x = tokens(a);
  const y = tokens(b);
  let lo = 0;
  while (lo < x.length && lo < y.length && x[lo] === y[lo]) lo++;
  let hx = x.length;
  let hy = y.length;
  while (hx > lo && hy > lo && x[hx - 1] === y[hy - 1]) {
    hx--;
    hy--;
  }
  const ops: DiffOp[] = [];
  const push = (type: DiffOp["type"], text: string) => {
    if (!text) return;
    const last = ops[ops.length - 1];
    if (last?.type === type) last.text += text;
    else ops.push({ type, text });
  };
  push("same", x.slice(0, lo).join(""));
  const n = hx - lo;
  const m = hy - lo;
  if (n * m > MAX_CELLS) {
    push("del", x.slice(lo, hx).join(""));
    push("ins", y.slice(lo, hy).join(""));
  } else {
    // table[i][j]: the longest common run of x[lo+i..hx) and y[lo+j..hy).
    const w = m + 1;
    const table = new Uint32Array((n + 1) * w);
    for (let i = n - 1; i >= 0; i--)
      for (let j = m - 1; j >= 0; j--)
        table[i * w + j] = x[lo + i] === y[lo + j] ? table[(i + 1) * w + j + 1] + 1 : Math.max(table[(i + 1) * w + j], table[i * w + j + 1]);
    let i = 0;
    let j = 0;
    while (i < n && j < m) {
      if (x[lo + i] === y[lo + j]) {
        push("same", x[lo + i]);
        i++;
        j++;
      } else if (table[(i + 1) * w + j] >= table[i * w + j + 1]) push("del", x[lo + i++]);
      else push("ins", y[lo + j++]);
    }
    while (i < n) push("del", x[lo + i++]);
    while (j < m) push("ins", y[lo + j++]);
  }
  push("same", x.slice(hx).join(""));
  return ops;
}
