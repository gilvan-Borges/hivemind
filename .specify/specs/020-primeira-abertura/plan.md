# Plan: Primeira abertura simples (020-primeira-abertura)

1. `.editor-live-wrap` em coluna; código e busca dentro de `.editor-code-stack` (a busca continua flutuando sobre o código).
2. `idecore.EnsureTeam`, usado no envio de tarefas, na troca de permissão, no vínculo com o Jira e no repasse do Agent Hive.
3. `run-errors.ts` traduz os erros; `chat.ts` desenha o cartão com os botões.
4. Aviso de IA na conversa vazia, controlado por `updateStatusBar` com base na varredura de provedores.
5. `boot.ts` deixa de abrir o formulário da equipe; ele continua em "Configurar".

Tokens: `--surface-card`, `--accent-border`, `--text-primary`, `--text-body`, `--text-secondary`. Ícones de `icons.ts`.

Verificação: `check-design-tokens`, `npm test`, `npm run build`, `go test ./...` nos dois módulos e a IDE real nos tamanhos 1180×700 e 760×520.
