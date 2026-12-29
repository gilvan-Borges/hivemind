// Sequenciador de pedidos assíncronos: só a resposta do pedido mais recente é
// aplicada. Buscas com debounce disparam várias chamadas ao Go e elas podem
// resolver fora de ordem (o resultado de "ab" chegando depois do de "abc").

export interface RequestSequencer {
  /** Abre um novo pedido e devolve o token dele (invalida os anteriores). */
  next(): number;
  /** true enquanto nenhum pedido mais novo (ou invalidate) aconteceu. */
  isCurrent(token: number): boolean;
  /** Descarta as respostas de todos os pedidos em voo. */
  invalidate(): void;
}

export function createRequestSequencer(): RequestSequencer {
  let seq = 0;
  return {
    next: () => ++seq,
    isCurrent: (token) => token === seq,
    invalidate: () => {
      seq++;
    },
  };
}
