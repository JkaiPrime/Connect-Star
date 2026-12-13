import { describe, expect, it } from "vitest";
import { diffWords, htmlToText } from "./diff";

const join = (ops: ReturnType<typeof diffWords>, type: string) => ops.filter((o) => o.type === type).map((o) => o.text);

describe("diffWords", () => {
  it("is one same op for equal text and empty for two empty texts", () => {
    expect(diffWords("a b", "a b")).toEqual([{ type: "same", text: "a b" }]);
    expect(diffWords("", "")).toEqual([]);
  });
  it("marks inserted and removed words", () => {
    const ops = diffWords("the quick brown fox", "the slow brown fox jumps");
    expect(join(ops, "del")).toEqual(["quick"]);
    expect(join(ops, "ins")).toEqual(["slow", " jumps"]);
    // Rebuilding either side from the ops gives the side back.
    expect(ops.filter((o) => o.type !== "ins").map((o) => o.text).join("")).toBe("the quick brown fox");
    expect(ops.filter((o) => o.type !== "del").map((o) => o.text).join("")).toBe("the slow brown fox jumps");
  });
  it("handles all new and all removed text", () => {
    expect(diffWords("", "new text")).toEqual([{ type: "ins", text: "new text" }]);
    expect(diffWords("old text", "")).toEqual([{ type: "del", text: "old text" }]);
  });
  it("falls back to one removal and one insertion on very large inputs", () => {
    const a = Array.from({ length: 2500 }, (_, i) => `a${i}`).join(" ");
    const b = Array.from({ length: 2500 }, (_, i) => `b${i}`).join(" ");
    expect(diffWords(a, b).map((o) => o.type)).toEqual(["del", "ins"]);
  });
});

describe("htmlToText", () => {
  it("drops tags, keeps paragraph breaks and never runs markup", () => {
    expect(htmlToText("<h1>Title</h1><p>One <b>bold</b> line</p><p>Two<br>lines</p><img src=x onerror=alert(1)><script>boom()</script>")).toBe("Title\nOne bold line\nTwo\nlines");
  });
});
