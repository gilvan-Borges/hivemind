import { describe, expect, it } from "vitest";
import { languageExtensionFor } from "./cm-languages";

describe("languageExtensionFor", () => {
  const cases: Array<[string, boolean]> = [
    ["main.go", true],
    ["GameScreen.kt", true],
    ["App.java", true],
    ["index.ts", true],
    ["app.jsx", true],
    ["package.json", true],
    ["simulador.py", true],
    ["main.rs", true],
    ["README.md", true],
    ["styles.css", true],
    ["index.html", true],
    ["team.yaml", true],
    ["deploy.sh", true],
  ];

  it.each(cases)("mapeia %s para uma extensão de linguagem", (fileName, expected) => {
    const ext = languageExtensionFor(fileName);
    expect(Array.isArray(ext) ? ext.length > 0 : ext !== null).toBe(expected);
  });

  it("extensão desconhecida fica em texto puro", () => {
    expect(languageExtensionFor("arquivo.xyz123")).toEqual([]);
  });

  it("é case-insensitive", () => {
    const lower = languageExtensionFor("main.go");
    const upper = languageExtensionFor("MAIN.GO");
    expect(Array.isArray(lower) ? lower.length > 0 : true).toBe(true);
    expect(Array.isArray(upper) ? upper.length > 0 : true).toBe(true);
  });
});

describe("gramáticas em chunk separado", () => {
  it("cm-editor.ts não importa gramáticas de forma estática (só via import dinâmico)", async () => {
    // Sem @types/node no projeto: mesmo padrão de import usado em editor.test.ts.
    const mod = "node:fs/promises";
    const { readFile } = (await import(/* @vite-ignore */ mod)) as {
      readFile: (path: URL, encoding: string) => Promise<string>;
    };
    const src = await readFile(new URL("./cm-editor.ts", import.meta.url), "utf8");
    const staticImports = src.split("\n").filter((line: string) => /^import\s/.test(line));
    expect(staticImports.some((line: string) => /@codemirror\/lang-|@codemirror\/legacy-modes|["']\.\/cm-languages["']/.test(line))).toBe(false);
    expect(src).toContain('import("./cm-languages")');
  });
});
