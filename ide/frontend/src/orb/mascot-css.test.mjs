// Em .mjs porque o projeto não tem os tipos do Node, e o vitest esvazia CSS importado.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

describe("CSS dos mascotes", () => {
  it.each(["hivebee.css", "hivestriker.css"])("%s só anima sem parar dentro de um estado", (file) => {
    const css = readFileSync(new URL(`./${file}`, import.meta.url), "utf8");
    const endless = css.split("\n").filter((line) => /\binfinite\b/.test(line));
    expect(endless.length).toBeGreaterThan(0);
    expect(endless.filter((line) => !line.includes("[data-state="))).toEqual([]);
  });
});
