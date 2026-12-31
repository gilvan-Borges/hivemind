import { describe, expect, it } from "vitest";
import { moveInRows, rowAttrs, type NavRow } from "./row-nav";

// src/ (aberta) > app.ts, lib/ (fechada) ; docs/ (aberta e vazia) ; README.md
const tree: NavRow[] = [
  { level: 1, expanded: true },
  { level: 2, expanded: null },
  { level: 2, expanded: false },
  { level: 1, expanded: true },
  { level: 1, expanded: null },
];

describe("moveInRows", () => {
  it("anda entre as linhas sem sair das pontas", () => {
    expect(moveInRows(tree, 0, "ArrowDown", "y")).toEqual({ focus: 1 });
    expect(moveInRows(tree, 0, "ArrowUp", "y")).toEqual({ focus: 0 });
    expect(moveInRows(tree, 4, "ArrowDown", "y")).toEqual({ focus: 4 });
    expect(moveInRows(tree, 2, "End", "y")).toEqual({ focus: 4 });
    expect(moveInRows(tree, 2, "Home", "y")).toEqual({ focus: 0 });
  });

  it("seta direita abre a pasta fechada e entra na aberta", () => {
    expect(moveInRows(tree, 2, "ArrowRight", "y")).toEqual({ toggle: 2 });
    expect(moveInRows(tree, 0, "ArrowRight", "y")).toEqual({ focus: 1 });
    expect(moveInRows(tree, 3, "ArrowRight", "y")).toBeNull();
    expect(moveInRows(tree, 1, "ArrowRight", "y")).toBeNull();
  });

  it("seta esquerda fecha a pasta aberta ou sobe para a pasta de cima", () => {
    expect(moveInRows(tree, 0, "ArrowLeft", "y")).toEqual({ toggle: 0 });
    expect(moveInRows(tree, 2, "ArrowLeft", "y")).toEqual({ focus: 0 });
    expect(moveInRows(tree, 4, "ArrowLeft", "y")).toBeNull();
  });

  it("em abas as setas são horizontais", () => {
    expect(moveInRows(tree, 1, "ArrowRight", "x")).toEqual({ focus: 2 });
    expect(moveInRows(tree, 1, "ArrowLeft", "x")).toEqual({ focus: 0 });
    expect(moveInRows(tree, 1, "ArrowDown", "x")).toBeNull();
  });

  it("ignora outras teclas e linha inexistente", () => {
    expect(moveInRows(tree, 1, "a", "y")).toBeNull();
    expect(moveInRows(tree, -1, "ArrowDown", "y")).toBeNull();
  });
});

describe("rowAttrs", () => {
  it("escapa a chave", () => {
    expect(rowAttrs('a"b<c')).toBe('data-row="a&quot;b&lt;c" tabindex="-1"');
  });
});
