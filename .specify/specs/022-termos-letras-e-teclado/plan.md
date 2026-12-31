# Plan: Termos simples, letras maiores e teclado (022-termos-letras-e-teclado)

1. `styles.css`: escala `--fs-tag` a `--fs-title`; os tamanhos soltos passam a usá-la.
2. `row-nav.ts`: navegação por teclado declarada no HTML (`data-row-list`, `data-row`), com a regra de movimento em função pura testada.
3. `utils.ts`: nomes e descrições dos modos em um lugar só.
4. `modals.ts`: `providerSwitchStatus`, função pura testada. `focus-trap.ts`: opção `returnTo`.
5. `pane-layout.ts`: limite de 1168 px. `shell.ts`: a gaveta fecha com clique em qualquer lugar fora dela.
6. `check-design-tokens.mjs`: piso de letra em CSS e TypeScript.

Tokens novos: `--fs-tag`, `--fs-note`, `--fs-meta`, `--fs-label`, `--fs-body`, `--fs-title`.

Verificação: `check-design-tokens`, `npm test`, `npm run build`, testes Go e a IDE real de 760×520 a 2560 px.
