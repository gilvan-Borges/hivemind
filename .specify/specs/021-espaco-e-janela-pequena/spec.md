# Spec: Espaço para o editor e janela pequena (021-espaco-e-janela-pequena)

## Problema
Medições na IDE real, com um arquivo aberto:

| Janela | Largura do editor | Altura da barra de botões | Saía da tela |
|---|---|---|---|
| 760×520 (mínima) | 260 px | 124 px | conversa, 16 px |
| 900×600 | 292 px | 124 px | não |
| 1024×640 | 416 px | 94 px | não |
| 1180×700 (padrão) | 442 px | 64 px | não |

1. As laterais tinham largura fixa e o editor ficava com o que sobrava.
2. Ao arrastar uma divisória, o painel demorava a responder: a largura guardada era maior que o limite aplicado na tela.
3. Os cartões de Cotas seguiam a largura da janela, não a da página, e o texto vazava.

## Superfície afetada
- `ide/frontend/`: painéis, barra do editor, Cotas, Configurações, conversa vazia.
- Sem impacto no HiveMind-App: nenhum token muda.

## Regras
- O editor fica com pelo menos metade do espaço (mínimo confortável de 560 px); os lados cedem na proporção da folga de cada um.
- Quem arrasta uma divisória decide: a proporção escolhida vale, e o editor só não passa de 320 px para baixo.
- Abaixo de 1168 px (era 1060; ver spec 022), a barra lateral abre por cima do editor. Fecha ao abrir um arquivo, com Esc, ao clicar em qualquer lugar fora dela ou no mesmo botão. Ao alargar a janela, volta a ficar como estava.
- A barra do editor ocupa uma linha. Sem espaço, os botões secundários mostram só o ícone, com nome acessível e dica.

## Estados exigidos (D5)
Nenhum estado novo de dados. Em janela baixa, a conversa vazia troca o logo pelo botão "Conectar IA", que antes ficava escondido.

## Contraste (D3)
Sem pares novos: `--text-primary` e `--text-secondary` sobre `--surface-panel`.
