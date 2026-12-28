// Worker strony panelu. Pliki strony Cloudflare podaje sam; ten kod obsługuje
// tylko /nodes.json: listę serwerów zapamiętaną w KV i odświeżaną co 5 minut.
import seed from './seed.json';

const KEY = 'nodes';
const WRITE_EVERY = 6 * 3600e3; // bez zmian zapisuj rzadko: KV ma dzienny limit
const site = new URL(seed.site).hostname;

// Tylko HTTPS spod domeny strony: przeglądarka wysyła tam hasło.
const ours = u => { try { const x = new URL(u); return x.protocol === 'https:' && x.hostname.endsWith('.' + site); } catch { return false; } };

async function known(env) {
  const x = await env.NODES.get(KEY, {type: 'json', cacheTtl: 60}).catch(() => null);
  return x?.nodes?.length ? x : seed;
}
async function ask(n) {
  try {
    const r = await fetch(n.url + '/-/v1/nodes', {signal: AbortSignal.timeout(8000)});
    const l = r.ok ? (await r.json()).nodes.filter(x => x.id && ours(x.url)) : [];
    return l.length ? l : null;
  } catch { return null; }
}
// Lista pochodzi ze stanu uzgodnionego między serwerami. Odcięty serwer może
// znać starą, dlatego wygrywa ta, którą podaje najwięcej serwerów.
async function refresh(env) {
  const old = await known(env);
  const from = [...new Map([...seed.nodes, ...old.nodes].map(n => [n.url, n])).values()];
  const votes = new Map();
  for (const l of (await Promise.all(from.map(ask))).filter(Boolean)) {
    const k = JSON.stringify(l);
    votes.set(k, (votes.get(k) || 0) + 1);
  }
  const best = [...votes].sort((a, b) => b[1] - a[1])[0]?.[0];
  if (!best) return; // nikt nie odpowiada: zostaje ostatnia znana lista
  if (best === JSON.stringify(old.nodes) && Date.now() - Date.parse(old.updated || 0) < WRITE_EVERY) return;
  await env.NODES.put(KEY, JSON.stringify({site: seed.site, updated: new Date().toISOString(), nodes: JSON.parse(best)}));
}

export default {
  async fetch(req, env) {
    if (new URL(req.url).pathname !== '/nodes.json') return new Response('Nie ma takiego adresu', {status: 404});
    return new Response(JSON.stringify(await known(env)), {headers: {'Content-Type': 'application/json', 'Cache-Control': 'public, max-age=60', 'Access-Control-Allow-Origin': '*', 'X-Content-Type-Options': 'nosniff'}});
  },
  async scheduled(_, env) { await refresh(env); },
};
