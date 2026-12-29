// Cache LRU de carregamentos assíncronos (lógica pura, sem DOM).
// Usado para as imagens locais do chat: uma mensagem em streaming é
// re-renderizada a cada frame e não pode disparar uma leitura no Go por frame.
// Guarda a Promise (pedidos em voo são compartilhados) e também os resultados
// negativos, que expiram depois de um TTL para o arquivo poder aparecer depois.

interface AsyncLruEntry<V> {
  promise: Promise<V>;
  value: V | undefined;
  settled: boolean;
  ok: boolean;
  settledAt: number;
}

export interface AsyncLruOptions<V> {
  /** Máximo de entradas mantidas (a menos recentemente usada sai primeiro). */
  maxEntries: number;
  /** Valor entregue quando o loader rejeita. */
  fallback: V;
  /** Diz se um valor resolvido é um acerto; o resto conta como negativo. */
  isHit: (value: V) => boolean;
  /** Por quanto tempo um resultado negativo é lembrado antes de tentar de novo. */
  negativeTtlMs: number;
  now?: () => number;
}

export class AsyncLruCache<V> {
  private entries = new Map<string, AsyncLruEntry<V>>();
  private readonly now: () => number;

  constructor(private readonly opts: AsyncLruOptions<V>) {
    this.now = opts.now ?? Date.now;
  }

  get size(): number {
    return this.entries.size;
  }

  has(key: string): boolean {
    return this.entries.has(key);
  }

  /** Valor já resolvido com sucesso (síncrono); undefined se pendente, negativo ou ausente. */
  peek(key: string): V | undefined {
    const entry = this.entries.get(key);
    if (!entry || !entry.settled || !entry.ok) return undefined;
    this.touch(key, entry);
    return entry.value;
  }

  /**
   * Devolve a Promise em cache para key ou chama loader uma única vez.
   * Nunca rejeita: falhas resolvem com o fallback e ficam lembradas pelo TTL.
   */
  load(key: string, loader: () => Promise<V>): Promise<V> {
    const existing = this.entries.get(key);
    if (existing) {
      const expired = existing.settled && !existing.ok && this.now() - existing.settledAt >= this.opts.negativeTtlMs;
      if (!expired) {
        this.touch(key, existing);
        return existing.promise;
      }
      this.entries.delete(key);
    }
    const entry: AsyncLruEntry<V> = {
      promise: Promise.resolve(this.opts.fallback),
      value: undefined,
      settled: false,
      ok: false,
      settledAt: 0,
    };
    const settle = (value: V, ok: boolean): V => {
      entry.value = value;
      entry.settled = true;
      entry.ok = ok;
      entry.settledAt = this.now();
      return value;
    };
    let started: Promise<V>;
    try {
      started = Promise.resolve(loader());
    } catch (err) {
      started = Promise.reject(err);
    }
    entry.promise = started.then(
      (value) => settle(value, this.opts.isHit(value)),
      () => settle(this.opts.fallback, false)
    );
    this.entries.set(key, entry);
    this.evict();
    return entry.promise;
  }

  clear(): void {
    this.entries.clear();
  }

  private touch(key: string, entry: AsyncLruEntry<V>): void {
    this.entries.delete(key);
    this.entries.set(key, entry);
  }

  private evict(): void {
    while (this.entries.size > this.opts.maxEntries) {
      const oldest = this.entries.keys().next().value;
      if (oldest === undefined) break;
      this.entries.delete(oldest);
    }
  }
}
