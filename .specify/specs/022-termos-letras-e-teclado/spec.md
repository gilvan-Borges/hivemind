# Spec: Termos simples, letras maiores e teclado (022-termos-letras-e-teclado)

## Problema
Medições na IDE real, em 11 telas:

1. Havia letras de 9,5 px e botões de 16 px de altura.
2. A lista de arquivos, as abas, as conversas, os arquivos do Git e os resultados da busca só funcionavam com o mouse.
3. Termos internos apareciam para o usuário: "Auto (Triagem)", "Governado", "Ghost Text", "Blame", "fecho", "tok". Uma IA sem conta aparecia como "Ativo".
4. Entre 1060 e 1177 px de janela, o editor ficava abaixo de 560 px (spec 021).
5. A gaveta da janela estreita não fechava ao clicar na barra de título, na faixa da equipe ou na barra de status.
6. Na largura padrão, as listas de modo e de autonomia passavam da borda da conversa.

## Superfície afetada
- `ide/frontend/`: todas as telas.
- Textos de motivo em `ide/internal/idecore/inline_ai.go` e o nome do modo "Acesso total" no backend.
- Sem impacto no HiveMind-App: nenhuma cor muda e os valores salvos (`governed`, `auto_edit`, `full_access`) são os mesmos.

## Regras
- Nenhuma letra abaixo de 11,5 px (`--fs-tag`). O `check-design-tokens` falha se aparecer uma.
- Nenhum botão com menos de 24 px de altura ou largura.
- Cada lista é uma parada do Tab. Setas, Home e End andam; Enter abre; F2 renomeia; Delete pede para excluir ou fecha. O foco fica no item quando a lista é redesenhada.
- Descartar alteração no Git não tem tecla própria: a ação não volta atrás.
- Ao fechar um diálogo, o foco volta para quem o abriu.
- O nome de cada modo de autonomia vem de um lugar só (`PERMISSION_MODES`) e descreve o que o backend faz.
- Uma IA só aparece como "Conectado" com conta ou chave pronta.
- A janela estreita começa abaixo de 1168 px. A partir daí, o editor tem pelo menos 560 px.

## Estados exigidos (D5)
Provedor em Configurações: Desligado, Verificando…, Sem conta, Ligado, Conectado. Cotas sem IA conectada mostra "Nenhum" e o próximo passo.

## Contraste (D3)
Sem pares novos. O foco das linhas usa `--accent-strong` sobre `--surface-panel`.
