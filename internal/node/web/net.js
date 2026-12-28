// Z którym serwerem rozmawia panel. Strona podana przez serwer pyta tylko jego.
// Strona na Cloudflare mierzy wszystkie serwery, wybiera najszybszy i przechodzi
// na inny, gdy ten przestanie odpowiadać.
import {seed} from './site.js';

export const cloud = !!seed;
const load = (k, v) => { try { return JSON.parse(localStorage.getItem(k)) ?? v; } catch { return v; } };
const save = (k, v) => { try { localStorage.setItem(k, JSON.stringify(v)); } catch { /* tryb prywatny */ } };

// Tylko HTTPS spod domeny panelu: tam idzie hasło.
const ours = u => { try { const x = new URL(u); return x.protocol === 'https:' && x.hostname.endsWith('.' + location.hostname); } catch { return false; } };
let known = [];
const learn = d => { const l = (d?.nodes || []).filter(n => n.id && ours(n.url)); if (l.length) { known = l; save('jdb-siec', l); } };
if (cloud) { learn(seed); const l = load('jdb-siec', []); if (l.length) learn({nodes: l}); }
const get = (u, ms) => fetch(u, {cache: 'no-store', credentials: 'omit', signal: AbortSignal.timeout(ms)}).then(r => r.ok ? r.json() : null).catch(() => null);

let cur = null, choosing = null, fixed = load('jdb-serwer', '');
export const delay = new Map(); // id → opóźnienie albo null (nie odpowiada)
export const list = () => known;
export const current = () => cur;
export const chosen = () => fixed;

async function once(n, limit) {
  const t = performance.now();
  const r = await fetch(n.url + '/-/ping', {cache: 'no-store', credentials: 'omit', signal: AbortSignal.timeout(limit)});
  if ((await r.json()).node !== n.id) throw new Error('inny serwer');
  return performance.now() - t;
}
async function probe(n) { // pierwsze zapytanie zestawia połączenie, liczą się następne
  try { await once(n, 6000); delay.set(n.id, Math.min(await once(n, 3000), await once(n, 3000))); return n; }
  catch { delay.set(n.id, null); return null; }
}
// Na resztę czekamy najwyżej 300 ms dłużej niż na pierwszy, który odpowie.
const fastest = l => new Promise(done => {
  const ok = []; let left = l.length;
  if (!left) return done(null);
  const end = () => done(ok.sort((a, b) => delay.get(a.id) - delay.get(b.id))[0] || null);
  for (const n of l) probe(n).then(x => { if (x && ok.push(x) === 1) setTimeout(end, 300); if (!--left) end(); });
});
async function find() {
  const fresh = get('nodes.json', 8000).then(learn);
  const want = known.find(n => n.id === fixed);
  let n = want && await probe(want);
  if (!n) n = await fastest(known);
  if (!n) { await fresh; n = await fastest(known); }
  cur = n;
  if (n) get(n.url + '/-/v1/nodes', 8000).then(learn);
  return n;
}
const choose = () => choosing ??= find().finally(() => { choosing = null; });
export async function setServer(id) { await choosing; fixed = id; save('jdb-serwer', id); cur = null; return choose(); }
export const measure = () => Promise.all(known.map(probe));

export class Down extends Error { constructor() { super('Żaden serwer nie odpowiada.'); this.down = true; } }
const dead = r => r.status >= 502 && r.status <= 504; // odpowiada samo proxy

// again: zapytanie można bezpiecznie powtórzyć na innym serwerze.
export async function send(path, opt, again) {
  if (!cloud) return fetch('/-/api/' + path, opt);
  for (let i = 0; ; i++) {
    const n = cur || await choose();
    if (!n) throw new Down();
    try {
      const r = await fetch(n.url + '/-/api/' + path, {...opt, credentials: 'include', ...again ? {signal: AbortSignal.timeout(20000)} : {}});
      if (!dead(r)) return r;
    } catch { /* brak połączenia */ }
    if (cur === n) cur = null;
    const m = cur || await choose();
    if (!m) throw new Down();
    if (again && i < 2) continue;
    throw new Error(`Serwer ${n.name} przestał odpowiadać. Sprawdź, czy zmiana się zapisała, i w razie potrzeby ją powtórz.`);
  }
}
