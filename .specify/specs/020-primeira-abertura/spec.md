# Spec: Primeira abertura simples (020-primeira-abertura)

## Problema
Teste da IDE com um projeto novo, na janela padrão (1180×700):

1. **Ctrl+K esconde o código.** As barras do editor e o código dividiam a mesma linha; ao abrir "Editar IA", o editor caía de 543 para 12 px de largura. A barra de blocos pendentes usa o mesmo espaço.
2. **A primeira mensagem falha.** Sem `.hivemind/team.yaml`, o envio devolvia `no such file or directory` com o caminho completo, e o rodapé continuava em "Executando…".
3. **A primeira tela é um formulário técnico** (modelos, branches, skills), aberto em todo projeto sem equipe.
4. **Nada avisa que falta conectar uma IA**, e o erro fala em variáveis de ambiente.

## Superfície afetada
- `ide/frontend/`: editor, conversa vazia, cartão de erro, aba PRs & Issues.
- `ide/internal/idecore`: `EnsureTeam` cria a equipe padrão no primeiro uso.
- Sem impacto no HiveMind-App: nenhum token muda; o celular também passa a contar com a equipe padrão ao enviar uma tarefa.

## Regras
- A equipe padrão só usa o provedor que o usuário conectou, com modelo fixo. Os modos automáticos do Jev podem trocar de provedor e não servem como padrão silencioso.
- O Antigravity só conta como conectado com login ou conta pronta; ter o programa instalado não basta.
- Sem IA conectada, nenhum arquivo é criado no projeto e nenhum código é enviado.
- Um `team.yaml` com erro nunca é sobrescrito.
- Padrão governado, em worktree, sem commit nem PR automáticos.

## Estados exigidos (D5)
- **Carregando**: enquanto a varredura de provedores roda, o aviso de IA não aparece.
- **Vazio sem IA**: "Nenhuma IA conectada" com o botão "Conectar IA", no lugar dos pontos de partida.
- **Vazio com IA**: os pontos de partida de sempre.
- **Erro conhecido**: título, o que fazer, botão e "Detalhes técnicos" recolhido.
- **Erro desconhecido**: texto original, sem explicação inventada.
- **GitHub desconectado**: convite para conectar no lugar de "Nenhum Pull Request aberto".

## Contraste (D3)
Somente pares já verificados por `check-design-tokens`: `--text-primary`, `--text-body` e `--text-secondary` sobre `--surface-card`. O erro mantém o rótulo "Erro" (não depende só da cor).
