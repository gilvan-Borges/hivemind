// Escrita de innerHTML com memória do último HTML por elemento.
// Renders chamados a cada frame (streaming do chat) geram quase sempre o mesmo
// HTML: pular a escrita evita reconstruir o DOM, refazer os binds e perder
// cliques em controles trocados entre o mousedown e o mouseup.
// Só serve para contêineres cujo conteúdo é escrito por um único render.

interface HtmlTarget {
  innerHTML: string;
}

const lastWritten = new WeakMap<object, string>();

/**
 * Escreve html em el apenas quando mudou desde a última escrita feita por esta
 * função. Devolve true quando escreveu (o chamador precisa refazer os binds).
 * signature entra na comparação para estado que os handlers capturam e que não
 * aparece no HTML.
 */
export function setHtmlIfChanged(el: HtmlTarget, html: string, signature = ""): boolean {
  const key = signature ? `${signature}\u0000${html}` : html;
  if (lastWritten.get(el) === key) return false;
  // Memoriza só depois de escrever: se a troca do DOM lançar (ex.: um handler de
  // blur que mexe no mesmo contêiner), a próxima chamada escreve de novo.
  el.innerHTML = html;
  lastWritten.set(el, key);
  return true;
}

/** Esquece o último HTML de el (o conteúdo foi alterado por fora). */
export function forgetWrittenHtml(el: HtmlTarget): void {
  lastWritten.delete(el);
}
