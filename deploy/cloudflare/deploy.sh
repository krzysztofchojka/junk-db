#!/bin/sh
# Wgrywa panel na Cloudflare: deploy.sh https://DOWOLNY-SERWER
# Potrzebne: Node 22+ i CLOUDFLARE_API_TOKEN (Workers Scripts, KV i Routes) w środowisku.
# Adres strony i lista serwerów pochodzą z sieci: junk-db KATALOG site https://DOMENA
set -eu
[ $# = 1 ] && [ -n "${CLOUDFLARE_API_TOKEN:-}" ] || { sed -n 2,4p "$0"; exit 2; }
cd "$(dirname "$0")/../.."; out=dist/site; mkdir -p "$out"
rm -rf "$out/public"; cp -r internal/node/web "$out/public"; cp deploy/cloudflare/worker.js "$out/"
curl -fsS -m 15 "${1%/}/-/v1/nodes" > "$out/seed.json"
node - "$out" <<'JS'
const fs = require('fs'), out = process.argv[2], seed = JSON.parse(fs.readFileSync(out + '/seed.json'));
if (!seed.site || !seed.nodes.length) { console.error('Sieć nie podaje adresu strony albo żadnego serwera z https pod tą domeną.'); process.exit(1); }
const host = new URL(seed.site).hostname, f = out + '/wrangler.json';
const conf = fs.existsSync(f) ? JSON.parse(fs.readFileSync(f)) : {
  name: 'junk-db-panel', main: 'worker.js', compatibility_date: '2026-12-01', workers_dev: false, preview_urls: false,
  routes: [{pattern: host, custom_domain: true}], triggers: {crons: ['*/5 * * * *']}, kv_namespaces: [{binding: 'NODES'}],
  assets: {directory: './public', binding: 'ASSETS', not_found_handling: '404-page', run_worker_first: ['/nodes.json']}};
fs.writeFileSync(f, JSON.stringify(conf, null, 2));
fs.writeFileSync(out + '/public/site.js', 'export const seed=' + JSON.stringify(seed) + ';\n');
fs.writeFileSync(out + '/public/_headers', `/*
  Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; connect-src 'self' https://*.${host}; base-uri 'none'; form-action 'self'; frame-ancestors 'none'
  X-Content-Type-Options: nosniff
  Referrer-Policy: no-referrer
  X-Frame-Options: DENY
`);
console.log('Strona ' + seed.site + ', serwery: ' + seed.nodes.map(n => n.name).join(', '));
JS
cd "$out" && exec npx --yes wrangler@4 deploy
