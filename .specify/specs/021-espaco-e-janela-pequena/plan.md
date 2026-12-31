# Plan: Espaço para o editor e janela pequena (021-espaco-e-janela-pequena)

1. `pane-layout.ts`: `fitPanes` e `dragPane`, funções puras com testes.
2. `shell.ts` aplica as larguras ao montar, redimensionar e arrastar, e controla a gaveta da janela estreita.
3. `styles.css`: saem os limites de largura por `@media`; barra do editor e Cotas passam a usar `@container`.
4. `editor.ts`: barra em uma linha; a aba ativa rola até ficar visível.

Tokens: `--surface-panel`, `--border-divider`, `--shadow-soft`, `--radius-lg`, `--space-4`.

Verificação: `check-design-tokens`, `npm test`, `npm run build` e a IDE real de 760×520 a 1920×1080.
