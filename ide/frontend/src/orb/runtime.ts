// Detecção da janela do Orb, isolada do resto de orb/view.ts: o main.ts usa só
// esta checagem para decidir qual bundle carregar (Orb ou IDE), então ela não
// pode arrastar nenhum dos dois.

/** true quando esta webview é a janela flutuante do Orb (binding OrbApp ou ?orb=1). */
export function isOrbRuntime(): boolean {
  if (typeof window === "undefined") return false;
  const bound = (window as Window & { go?: { main?: { OrbApp?: unknown } } }).go?.main?.OrbApp;
  if (bound) return true;
  try {
    return new URLSearchParams(window.location.search).get("orb") === "1";
  } catch {
    return false;
  }
}
