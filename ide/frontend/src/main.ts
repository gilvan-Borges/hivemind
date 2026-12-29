import "@fontsource-variable/material-symbols-outlined";
import "./styles.css";

import { isOrbRuntime } from "./orb/runtime";

// Cada janela carrega só o próprio código: a janela flutuante do Orb não
// precisa parsear o bundle inteiro da IDE (CodeMirror, gramáticas, xterm) e a
// IDE não carrega a view do Orb. O CSS base e a fonte de ícones acima
// continuam estáticos e idênticos para as duas.
const start = isOrbRuntime()
  ? import("./orb/view").then((m) => m.mountOrbWindow())
  : import("./boot").then((m) => m.boot());

start.catch((err) => {
  console.error("[HiveMind] falha ao iniciar a interface:", err);
});
