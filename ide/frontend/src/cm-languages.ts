// Gramáticas do CodeMirror por extensão de arquivo. Módulo separado de
// cm-editor.ts para o bundler emitir um chunk próprio, carregado sob demanda.
import type { Extension } from "@codemirror/state";
import { StreamLanguage } from "@codemirror/language";
import { go } from "@codemirror/lang-go";
import { java } from "@codemirror/lang-java";
import { javascript } from "@codemirror/lang-javascript";
import { json } from "@codemirror/lang-json";
import { python } from "@codemirror/lang-python";
import { rust } from "@codemirror/lang-rust";
import { markdown } from "@codemirror/lang-markdown";
import { css } from "@codemirror/lang-css";
import { html as htmlLang } from "@codemirror/lang-html";
import { kotlin } from "@codemirror/legacy-modes/mode/clike";
import { yaml } from "@codemirror/legacy-modes/mode/yaml";
import { shell } from "@codemirror/legacy-modes/mode/shell";

/** Resolve a extensão de linguagem pelo nome do arquivo. */
export function languageExtensionFor(fileName: string): Extension {
  const lower = fileName.toLowerCase();
  if (lower.endsWith(".go")) return go();
  if (lower.endsWith(".kt") || lower.endsWith(".kts")) return StreamLanguage.define(kotlin);
  if (lower.endsWith(".java")) return java();
  if (/\.(jsx?|mjs|tsx?)$/.test(lower)) return javascript({ typescript: /\.(ts|tsx)$/.test(lower), jsx: /\.(jsx|tsx)$/.test(lower) });
  if (lower.endsWith(".json")) return json();
  if (lower.endsWith(".py")) return python();
  if (lower.endsWith(".rs")) return rust();
  if (lower.endsWith(".md") || lower.endsWith(".markdown")) return markdown();
  if (lower.endsWith(".css")) return css();
  if (lower.endsWith(".html") || lower.endsWith(".htm") || lower.endsWith(".xml") || lower.endsWith(".svg")) return htmlLang();
  if (lower.endsWith(".yaml") || lower.endsWith(".yml")) return StreamLanguage.define(yaml);
  if (lower.endsWith(".sh") || lower.endsWith(".bash")) return StreamLanguage.define(shell);
  return [];
}
