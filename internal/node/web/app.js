import {mascot} from './mascot.js';
import * as net from './net.js';
import {docs} from './doc.js';

const $ = s => document.querySelector(s);
function h(tag, a, ...kids) {
  const [t, ...cl] = tag.split('.');
  const e = document.createElement(t || 'div');
  if (cl.length) e.className = cl.join(' ');
  for (const [k, v] of Object.entries(a || {})) {
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'html') e.innerHTML = v; // tylko własna grafika
    else if (v === true) e.setAttribute(k, '');
    else if (v !== false && v != null) e.setAttribute(k, v);
  }
  for (const k of kids.flat(9)) if (k != null && k !== false) e.append(k.nodeType ? k : document.createTextNode(k));
  return e;
}

const hash = () => location.hash.slice(1).split('/')[0]; // za ukośnikiem jest rozdział dokumentacji
let S = null, view = hash(), backups = null;
const views = {bazy: 'Bazy', serwery: 'Serwery', kopie: 'Backupy', konto: 'Konto', dokumentacja: 'Dokumentacja'};

async function api(path, body, again) {
  const r = await net.send(path, body === undefined ? {} : {method: 'POST', headers: {'X-JDB': '1', 'Content-Type': 'application/json'}, body: JSON.stringify(body)}, body === undefined || again);
  const j = await r.json().catch(() => ({error: 'Serwer odpowiedział niezrozumiale.'}));
  if (r.status === 401 && !/^(login|passkey)/.test(path)) { S = null; login(); throw new Error('Sesja wygasła, zaloguj się ponownie.'); }
  if (!r.ok) throw Object.assign(new Error(j.error || 'Błąd ' + r.status), {wait: j.wait});
  return j;
}
// Długie zadania wracają z numerem, o który dopytujemy.
async function run(cmd, pass) {
  let j = await api('do', {do: cmd, pass}, ['url', 'backups'].includes(cmd.cmd));
  while (j.job) j = await api('job?id=' + j.job);
  return j.result;
}

const toast = (m, err) => { const t = h('div.toast' + (err ? '.err' : ''), {}, m); $('#toasts').append(t); setTimeout(() => t.remove(), err ? 9000 : 4500); };
const pl = (n, a, b, c) => `${n.toLocaleString('pl')} ${n === 1 ? a : n % 10 > 1 && n % 10 < 5 && (n % 100 < 12 || n % 100 > 14) ? b : c}`;
const size = n => { if (!n) return '0 B'; const i = Math.min(4, Math.floor(Math.log2(n) / 10)); return (n / 2 ** (10 * i)).toLocaleString('pl', {maximumFractionDigits: 1}) + ' ' + ['B', 'KiB', 'MiB', 'GiB', 'TiB'][i]; };
const when = t => new Date(t).toLocaleString('pl', {dateStyle: 'medium', timeStyle: 'short'});
const st = (k, t) => h('span.st.' + k, {}, h('i'), t);
const btn = (t, f, c = '', a = {}) => h('button' + c, {type: 'button', onclick: f, ...a}, t);
const card = (t, body, ...act) => h('section.card', {}, h('div.h', {}, typeof t === 'string' ? h('h2', {}, t) : t, h('span.sp'), ...act), body);
const table = (head, rows, empty) => {
  for (const r of rows) [...r.children].forEach((c, i) => { if (head[i]) c.dataset.l = head[i]; });
  return rows.length ? h('div.scroll', {}, h('table.t', {}, h('thead', {}, h('tr', {}, head.map(x => h('th', {}, x)))), h('tbody', {}, rows))) : h('div.empty', {}, empty);
};
const tr = (...c) => h('tr', {}, c.map(x => h('td', {}, x)));
const field = (l, el, hint) => h('label.f', {}, h('span', {}, l), el, hint && h('small', {}, hint));
const inp = (name, v = '', a = {}) => h('input', {name, value: v, autocomplete: 'off', ...a});
const passField = (l = 'Twoje hasło do panelu') => field(l, inp('pass', '', {type: 'password', autocomplete: 'current-password', required: true}));
const radio = (name, v, on, t, small, a = {}) => h('label.opt', {}, h('input', {type: 'radio', name, value: v, checked: on, ...a}), h('span', {}, h('b', {}, t), h('small', {}, small)));
const copy = (t, view = t) => h('div.code', {}, h('pre', {style: 'padding-right:90px'}, view), btn('Kopiuj', e => { const b = e.currentTarget; navigator.clipboard.writeText(t).then(() => { b.textContent = 'Skopiowane'; setTimeout(() => { b.textContent = 'Kopiuj'; }, 2000); }, () => toast('Przeglądarka nie pozwala kopiować. Zaznacz tekst ręcznie.', true)); }));

function modal(title, body, ok, go, bad) {
  const err = h('div', {'aria-live': 'assertive'});
  const last = document.activeElement;
  const close = () => { m.remove(); document.removeEventListener('keydown', key); document.body.classList.toggle('lock', !!$('.modal')); last?.isConnected && last.focus(); refresh(); };
  const key = e => e.key === 'Escape' && !sub?.disabled && close();
  const sub = ok && h('button' + (bad ? '.bad' : '.pri'), {type: 'submit'}, ok);
  const f = h('form', {onsubmit: async e => {
    e.preventDefault();
    if (!sub || sub.disabled) return;
    sub.disabled = true; sub.textContent = 'Chwila…'; err.replaceChildren();
    try { if (await go(new FormData(f), f) !== false) close(); } catch (x) { err.replaceChildren(h('div.note.err', {}, x.message)); }
    sub.disabled = false; sub.textContent = ok;
  }}, h('h2', {}, title), body, err, h('div.foot', {}, btn(ok ? 'Anuluj' : 'Zamknij', close), sub));
  const m = h('div.modal', {role: 'dialog', 'aria-modal': 'true', 'aria-label': title}, f);
  document.body.append(m); document.body.classList.add('lock'); document.addEventListener('keydown', key);
  if (!matchMedia('(pointer:coarse)').matches) f.querySelector('input:not([type=radio]):not([type=checkbox]),select')?.focus();
  return {close, f};
}

// --- opis stanu ---

const node = id => S.nodes.find(n => n.id === id);
const nname = id => node(id)?.name || 'nieznany';
const alive = n => S.quorum && n.age >= 0 && n.age < 10;
const engines = {postgres: 'PostgreSQL', mariadb: 'MariaDB', mongodb: 'MongoDB'};
const data = () => S.nodes.filter(n => n.role === 'data');

const isSpare = (d, id) => (d.spare || []).includes(id);
function health(d) {
  const p = d.stats[d.primary];
  if (!S.quorum) return ['err', 'zapisy wstrzymane'];
  if (!d.ready) return ['warn', p?.error ? 'nie udało się utworzyć' : 'tworzy się'];
  if (d.move) return ['warn', 'przełącza się'];
  if (!alive(node(d.primary) || {age: -1}) || !p?.running) return ['err', 'główny serwer nie działa'];
  if (d.members.length < 2) return ['warn', 'tylko jedna kopia'];
  if (!d.safe) return ['ok', 'działa, tryb szybki'];
  if (!d.sync && !d.members.some(id => id !== d.primary && !isSpare(d, id))) return ['warn', 'zapisów nie potwierdza żadna kopia'];
  if (!d.sync) return ['warn', d.members.some(id => d.stats[id]?.error) ? 'kopia nie działa' : 'kopia się nadrabia'];
  return ['ok', 'każdy zapis w dwóch miejscach'];
}
function mood() {
  const off = S.nodes.filter(n => !alive(n)), h = S.dbs.map(health);
  if (!S.quorum) return ['off', 'Brak większości serwerów.', 'Zapisy czekają, żeby nic się nie rozjechało. Wrócą same, gdy odezwie się kolejny serwer.'];
  if (off.length) return ['off', `${off.map(n => n.name).join(', ')} nie odpowiada.`, h.some(x => x[0] === 'err') ? 'Przenoszę bazy na inne serwery.' : 'Bazy działają na pozostałych.'];
  if (h.some(x => x[0] === 'err')) return ['risk', 'Jedna z baz nie działa.', 'Szczegóły niżej.'];
  if (!S.dbs.length) return ['empty', 'Pusto tu.', 'Utwórz pierwszą bazę.'];
  if (h.some(x => x[0] === 'warn')) return ['sync', 'Działa, ale jest co nadrabiać.', 'Szczegóły niżej.'];
  if (!S.backup) return ['slow', 'Bazy działają, backupów brak.', 'Kopia na drugim serwerze nie cofnie pomyłki. Ustaw backupy.'];
  return ['ok', 'Wszystkie bazy mruczą.', 'Każdy zapis jest w dwóch miejscach.'];
}

// --- bazy ---

function place(d, id) {
  const n = node(id), s = d.stats[id] || {}, main = d.primary === id;
  const role = main ? 'główny' : d.sync === id ? 'pełna kopia' : isSpare(d, id) ? 'zapasowa' : 'kopia';
  const bad = !n || !alive(n) || s.error;
  const what = !n || !alive(n) ? 'nie odpowiada' : s.error || (s.running ? (main || s.recv || d.sync === id ? 'działa' : 'nadrabia') : 'uruchamia się');
  return h('div.node' + (main ? '.main' : '') + (bad ? '.err' : ''), {}, h('b', {}, nname(id)), h('small', {}, role + ' · ' + what));
}

function dbCard(d) {
  const [k, t] = health(d);
  const targets = d.sync && d.sync !== d.primary;
  const berr = Object.values(d.stats).map(s => s.backup).find(Boolean);
  return card(h('h2', {}, d.name, ' ', h('span.tag', {}, engines[d.engine])), h('div.b', {},
    berr && h('div.note.warn', {}, 'Ostatni backup się nie udał: ' + berr),
    h('div.where', {}, d.members.map(id => place(d, id))),
    h('div.acts', {},
      btn('Połącz aplikację', () => connect(d), '.pri'),
      btn('Przełącz na ' + (targets ? nname(d.sync) : 'kopię'), () => swap(d), '', {disabled: !targets || !!d.move, title: targets ? null : 'Potrzebna jest pełna kopia na innym serwerze'}),
      btn('Dostęp z zewnątrz', () => outside(d)),
      btn('Serwery', () => members(d)),
      btn('Zrób backup', () => backupNow(d), '', {disabled: !S.backup, title: S.backup ? null : 'Najpierw ustaw miejsce w zakładce Backupy'}),
      btn('Usuń', () => drop(d), '.bad'))), st(k, t));
}

async function connect(d) {
  try {
    const [main, read] = (await run({cmd: 'url', name: d.name})).split('\n');
    modal('Połączenie z bazą ' + d.name, h('div', {},
      h('p', {}, 'Ten sam adres działa na każdym serwerze z junk-db, także na takim, który tej bazy nie trzyma. Po awarii aplikacja łączy się ponownie pod tym samym adresem.'),
      field('Zapis i odczyt', copy(main)),
      d.engine === 'mongodb' && h('p', {}, 'Zostaw w adresie ', h('b', {}, 'directConnection=true'), ', bez tego sterownik nie połączy się z bazą, i ', h('b', {}, 'w=majority'), ', bo inaczej awaria może zabrać ostatnie zapisy.'),
      field('Tylko odczyt, z najbliższej kopii', copy(read), 'Szybszy, ale może być o ułamek sekundy w tyle. Nie czytaj stąd tego, co aplikacja przed chwilą zapisała.'),
      h('p.muted', {}, 'Adres zawiera hasło. Trzymaj go w ustawieniach aplikacji, a nie w kodzie.')));
  } catch (e) { toast(e.message, true); }
}
const relUrl = 'https://github.com/krzysztofchojka/junk-db/releases/latest/download/';
function outside(d) {
  const keys = S.access.filter(a => a.db === d.name);
  const sub = (t, body, act) => { m.close(); modal(t, body, 'Usuń', act, true); };
  const m = modal('Dostęp z zewnątrz: ' + d.name, h('div', {},
    h('h3', {}, 'Klucz, przez port 443'),
    h('p', {}, 'Zalecany. Niczego nie otwiera w sieci i sam przechodzi na działający serwer. Potrzebuje małego programu obok aplikacji albo naszej klasy PHP.'),
    table(['Klucz', 'Utworzony', ''], keys.map(k => tr(k.name, when(k.created), h('div.act', {}, btn('Usuń', () => sub('Usunąć klucz ' + k.name + '?', h('p', {}, 'Aplikacja z tym kluczem straci dostęp do bazy w ciągu kilku sekund.'), () => api('access/delete', {id: k.id})), '.bad')))), 'Nie ma jeszcze żadnego klucza.'),
    h('p', {style: 'margin:14px 0 22px'}, btn('Nowy klucz', () => { m.close(); newKey(d); }, '.pri', {disabled: !S.quorum})),
    h('h3', {}, 'Publiczny port'),
    h('p', {}, 'Dla WordPressa i zwykłego PDO na hostingu, gdzie nie uruchomisz programu. Serwer musi mieć publiczny adres IP albo przekierowany port. Połączenie bez TLS jest odrzucane.'),
    table(['Serwer', 'Adres', 'Wpuszcza', ''], (d.public || []).map(p => tr(nname(p.node), h('span', {}, h('span.mono', {}, p.host), d.stats[p.node]?.public && h('div', {style: 'color:var(--danger)'}, d.stats[p.node].public)), p.allow.join(', '),
      h('div.act', {}, btn('Usuń', () => sub('Zamknąć ' + p.host + '?', h('p', {}, 'Aplikacje połączone tym adresem od razu stracą dostęp.'), () => run({cmd: 'public-off', name: d.name, node: p.node})), '.bad')))), 'Baza nie jest wystawiona.'),
    h('p.row', {style: 'margin-top:14px'}, btn('Wystaw na serwerze', () => { m.close(); publish(d); }, '', {disabled: !S.quorum}), d.public?.length > 0 && btn('Jak się połączyć', () => { m.close(); how(d); }))));
}
const publish = d => modal('Wystaw ' + d.name + ' w internecie', h('div', {},
  field('Serwer', h('select', {name: 's'}, data().map(n => h('option', {value: n.id}, n.name))), 'Najlepiej dwa serwery, dodane po kolei: gdy jeden padnie, zostaje drugi adres.'),
  field('Port na serwerze', inp('port', '', {type: 'number', min: 1024, max: 65535, required: true, placeholder: 'np. 24306'}), 'Otwórz go w zaporze serwera lub u dostawcy.'),
  field('Adres widoczny z internetu', inp('h', '', {placeholder: 'adres serwera i ten sam port'}), 'Wypełnij, gdy port jest przekierowany, np. serwer.mikrus.xyz:20647. Domena nie może iść przez pośrednika Cloudflare.'),
  field('Skąd wolno się łączyć', inp('a', '', {required: true, placeholder: 'np. 203.0.113.7, 198.51.100.0/24'}), 'Adres IP hostingu. 0.0.0.0/0 wpuszcza wszystkich: wtedy chroni tylko hasło.'), passField()), 'Wystaw', async f => {
  await run({cmd: 'public', name: d.name, node: f.get('s'), port: +f.get('port'), host: f.get('h').trim(), allow: f.get('a').split(/[\s,]+/).filter(Boolean)}, f.get('pass')); toast('Port otwarty.');
});
async function how(d) {
  try {
    const [url] = (await run({cmd: 'url', name: d.name})).split('\n'), ca = await run({cmd: 'ca'}), u = new URL(url.replace(/^\w+/, 'http'));
    const l = d.public.map(p => { const i = p.host.lastIndexOf(':'); return [p.host.slice(0, i), p.host.slice(i + 1)]; }), hosts = l.map(x => x[0]).join(','), ports = l.map(x => x[1]).join(','), base = u.pathname.slice(1), file = 'junk-db-ca.pem';
    const cert = h('p', {}, 'Pobierz ', h('a', {href: 'data:application/x-pem-file,' + encodeURIComponent(ca + '\n'), download: file}, file), ' i połóż obok aplikacji. Dzięki niemu sterownik pozna, że rozmawia z Twoim serwerem, a nie z podstawionym.');
    if (d.engine === 'mongodb') return modal('Połączenie z ' + d.name + ' z internetu', h('div', {}, cert,
      l.map((x, i) => field(i ? 'Zapasowy adres' : 'Adres', copy(`mongodb://${u.username}:${u.password}@${x.join(':')}/${base}?directConnection=true&w=majority&tls=true&tlsCAFile=${file}`))),
      l.length > 1 && h('p', {}, 'Sterownik nie przejdzie na zapasowy adres sam, więc aplikacja musi spróbować go po błędzie połączenia.')));
    const pg = d.engine === 'postgres', who = `'${u.username}', '${u.password}'`;
    modal('Połączenie z ' + d.name + ' z internetu', h('div', {},
      cert,
      field('PHP (PDO)', copy(pg ? `new PDO('pgsql:host=${hosts};port=${ports};dbname=${base};sslmode=verify-full;sslrootcert=' . __DIR__ . '/${file}', ${who});`
        : `new PDO('mysql:host=${l[0][0]};port=${l[0][1]};dbname=${base}', ${who}, [PDO::MYSQL_ATTR_SSL_CA => __DIR__ . '/${file}']);`)),
      pg ? field('Adres dla innych języków', copy(`postgresql://${u.username}:${u.password}@${l.map(x => x.join(':')).join(',')}/${base}?sslmode=verify-full&sslrootcert=${file}`), l.length > 1 ? 'Sterownik sam spróbuje następnego serwera, gdy pierwszy nie odpowie.' : null)
        : [field('WordPress, wp-config.php', copy(`define('DB_NAME', '${base}');\ndefine('DB_USER', '${u.username}');\ndefine('DB_PASSWORD', '${u.password}');\ndefine('DB_HOST', '${l[0].join(':')}');\ndefine('MYSQL_CLIENT_FLAGS', MYSQLI_CLIENT_SSL);`), 'WordPress szyfruje połączenie, ale nie sprawdza certyfikatu.'), l.length > 1 && h('p', {}, 'Zapasowy adres: ', h('b', {}, l.slice(1).map(x => x.join(':')).join(', ')), '. Sterowniki MySQL nie przełączają się same, więc aplikacja musi spróbować go po błędzie połączenia.')]));
  } catch (e) { toast(e.message, true); }
}
const newKey = d => modal('Nowy klucz do ' + d.name, h('div', {}, field('Dla jakiej aplikacji', inp('n', '', {required: true, maxlength: 40, placeholder: 'np. sklep na hostingu'})), passField()), 'Utwórz klucz', async f => {
  const {key} = await api('access/add', {name: d.name, new: f.get('n'), pass: f.get('pass')});
  const [url] = (await run({cmd: 'url', name: d.name})).split('\n'), maria = d.engine === 'mariadb';
  modal('Klucz ' + f.get('n'), h('div', {},
    h('div.note.warn', {}, 'Klucz zobaczysz tylko teraz. Kto go ma, ma pełny dostęp do tej bazy.'),
    h('details', {open: true}, h('summary', {}, 'Serwer z Linuksem'), h('p', {}, 'Uruchom raz. Powstanie usługa, która daje aplikacji zwykły lokalny port bazy.'), copy(`curl -fsSL ${relUrl}connect.sh | sudo JDB_KEY=${key} sh -s ${d.name.replace(/_/g, '-')}`), field('Adres dla aplikacji', copy(url))),
    h('details', {}, h('summary', {}, 'Mac lub Windows'), h('p', {}, 'Pobierz program dla ', h('a', {href: relUrl + 'junk-db-connect-darwin-arm64'}, 'Maca (M1 i nowsze)'), ', ', h('a', {href: relUrl + 'junk-db-connect-darwin-amd64'}, 'Maca Intel'), ' albo ', h('a', {href: relUrl + 'junk-db-connect-windows-amd64.exe'}, 'Windows'), '. Uruchom go z kluczem w zmiennej JDB_KEY i użyj adresu powyżej.')),
    d.engine !== 'mongodb' && h('details', {}, h('summary', {}, 'Hosting PHP, bez własnych programów'), h('p', {}, 'Wgraj ', h('a', {href: 'docs/junkdb.php', download: 'junkdb.php'}, 'junkdb.php'), ' i pytaj bazę przez HTTPS. Nie zastępuje PDO, więc gotowe aplikacje jak WordPress tak nie zadziałają.'),
      copy(`require 'junkdb.php';\n$db = new JunkDB('${key}');\n$rows = $db->query('select * from posts where id = ${maria ? '?' : '$1'}', [5]);`)),
    h('p', {}, 'Przykłady dla Node.js i PHP są w zakładce Dokumentacja.'),
    h('details', {}, h('summary', {}, 'Sam klucz'), copy(key))));
});
const swap = d => modal(`Przełączyć ${d.name} na ${nname(d.sync)}?`, h('p', {}, 'Zapisy staną na kilka sekund, a aplikacje połączą się ponownie. Żadne dane nie zginą.'), 'Przełącz', async () => { await run({cmd: 'switch', name: d.name, node: d.sync}); toast('Przełączam ' + d.name + '.'); });

const pickNodes = (on, lock) => h('div.opts', {}, data().map(n => h('label.opt', {}, h('input', {type: 'checkbox', name: 'm', value: n.id, checked: on.includes(n.id), disabled: lock === n.id}), h('span', {}, h('b', {}, n.name), h('small', {}, lock === n.id ? 'tu baza jest teraz główna' : alive(n) ? 'działa' : 'nie odpowiada')))));
const members = d => modal('Gdzie trzymać ' + d.name, h('div', {},
  h('p', {}, 'Baza potrzebuje co najmniej dwóch serwerów, żeby przeżyć awarię. Nowy serwer pobierze całość, zanim zacznie się liczyć jako kopia.'),
  pickNodes(d.members, d.primary),
  h('h3', {}, 'Kopie zapasowe'),
  h('p', {}, 'Zapasowa kopia nadąża za bazą i obsługuje odczyt, a jej serwer nadal głosuje. Nie potwierdza jednak zapisów i nigdy sama nie przejmie bazy. Zaznacz przy serwerze słabym albo dalekim.'),
  h('div.opts', {}, data().filter(n => n.id !== d.primary).map(n => h('label.opt', {}, h('input', {type: 'checkbox', name: 's', value: n.id, checked: isSpare(d, n.id)}), h('span', {}, h('b', {}, n.name), h('small', {}, 'tylko zapasowa')))))), 'Zapisz', async f => {
  const m = [d.primary, ...f.getAll('m').filter(x => x !== d.primary)], s = f.getAll('s').filter(x => m.includes(x));
  await run({cmd: 'members', name: d.name, members: m, ...(s.length || d.spare?.length ? {spare: s} : {})}); toast('Zapisane.');
});

const drop = d => modal('Usunąć bazę ' + d.name + '?', h('div', {},
  h('div.note.err', {}, 'Baza zniknie ze wszystkich serwerów, a aplikacje przestaną działać. Dane poleżą jeszcze tydzień w koszu na serwerach, ale odzyskanie ich wymaga pracy ręcznej. Backupy zostają.'),
  field('Wpisz nazwę bazy: ' + d.name, inp('n', '', {required: true})), passField()), 'Usuń bazę', async f => {
  if (f.get('n') !== d.name) throw new Error('Nazwa się nie zgadza.');
  await run({cmd: 'drop', name: d.name}, f.get('pass')); toast('Baza usunięta.');
}, true);

const firstTwo = () => data().filter(alive).slice(0, 2).map(n => n.id);
function create() {
  modal('Nowa baza', h('div', {},
    field('Nazwa', inp('n', '', {required: true, pattern: '[a-z][a-z0-9_]{0,30}', placeholder: 'np. sklep'}), 'Małe litery, cyfry i _, na początku litera.'),
    h('div.opts', {}, radio('e', 'postgres', true, 'PostgreSQL', 'Dobry wybór dla nowych aplikacji.'), radio('e', 'mariadb', false, 'MariaDB', 'Zgodna z MySQL: WordPress, Laravel i większość PHP.'), radio('e', 'mongodb', false, 'MongoDB', 'Dokumenty zamiast tabel. Dobra dla Node.js i Mongoose.')),
    field('Na których serwerach', pickNodes(firstTwo()), 'Dwa wystarczą. Główny będzie ten, który wybierzesz niżej.'),
    field('Główny', h('select', {name: 'p'}, data().map(n => h('option', {value: n.id}, n.name))), 'Najlepiej tam, gdzie działa aplikacja: wtedy każde zapytanie jest szybkie.'),
    h('div.opts', {}, radio('s', '1', true, 'Bezpieczny', 'Zapis jest potwierdzony, gdy leży na dwóch serwerach. Każdy zapis czeka na drogę do kopii i z powrotem.'), radio('s', '', false, 'Szybki', 'Zapis nie czeka na kopię. Awaria serwera może zabrać ostatnie sekundy.')),
    h('details', {}, h('summary', {}, 'Port'), field('Port na każdym serwerze', inp('port', '', {type: 'number', min: 1024, max: 65534, placeholder: 'wybierz automatycznie'}), 'Następny port służy do odczytu z kopii.'))),
  'Utwórz bazę', async f => {
    const m = [f.get('p'), ...f.getAll('m').filter(x => x !== f.get('p'))];
    await run({cmd: 'create', name: f.get('n'), engine: f.get('e'), members: m, safe: !!f.get('s'), port: +f.get('port') || 0});
    toast('Tworzę bazę ' + f.get('n') + '.');
  });
}
function viewDBs() {
  const [k, a, b] = mood();
  return [h('div.top', {}, h('h1', {}, 'Bazy'), h('span.sp'), btn('Nowa baza', create, '.pri', {disabled: !S.quorum})),
    h('div.dash', {}, h('section.card.mascot', {}, h('div.b', {}, h('div', {html: mascot(k)}), h('div', {}, h('div.say', {}, a), h('div.muted', {}, b)))),
      h('div', {}, h('div.stats', {}, [[S.dbs.length, S.dbs.length === 1 ? 'baza' : S.dbs.length % 10 > 1 && S.dbs.length % 10 < 5 && (S.dbs.length % 100 < 12 || S.dbs.length % 100 > 14) ? 'bazy' : 'baz'], [S.nodes.filter(alive).length + ' z ' + S.nodes.length, 'serwerów działa'], [S.backup ? 'tak' : 'brak', 'backupy']].map(([x, t]) => h('div', {}, h('b', {}, x), h('span', {}, t)))),
        S.dbs.length ? S.dbs.map(dbCard) : h('section.card', {}, h('div.empty', {}, 'Nie ma jeszcze żadnej bazy.'))))];
}

// --- serwery ---

function viewNodes() {
  const need = Math.floor(S.nodes.length / 2) + 1;
  return [h('div.top', {}, h('h1', {}, 'Serwery'), h('span.sp'), btn('Sprawdź aktualizacje', checkUpdate), btn('Dodaj serwer', invite, '.pri', {disabled: !S.quorum})),
    updateNote(),
    card('Sieć', table(['Serwer', 'Stan', 'Adres', 'Bazy', 'Wersja', ''], S.nodes.map(n => tr(
      h('span', {}, h('b', {}, n.name), ' ', n.role === 'witness' && h('span.tag', {}, 'świadek'), n.id === S.leader && h('span.tag', {}, 'prowadzi'), n.id === S.node && h('span.tag', {}, 'ten panel')),
      alive(n) ? st('ok', 'działa') : st('err', S.quorum ? 'nie odpowiada' : 'nieznany'),
      n.addr ? h('span.mono', {}, n.addr) : h('span.muted', {}, 'za NAT-em'),
      S.dbs.filter(d => d.members.includes(n.id)).map(d => d.name + (d.primary === n.id ? ' (główny)' : '')).join(', ') || h('span.muted', {}, 'brak'),
      n.ver ? h('span', {}, n.ver) : h('span.muted', {}, '?'),
      h('div.act', {}, S.quorum && !alive(n) && btn('Usuń', () => removeNode(n), '.bad')))), 'Brak serwerów')),
    !S.quorum && h('p', {}, h('a', {href: '#odzyskiwanie', style: 'color:var(--accent)'}, 'Co zrobić, gdy serwery nie wrócą')),
    h('p.muted', {}, `Do pracy potrzeba ${need} z ${S.nodes.length} serwerów, sieć przeżyje więc utratę ${S.nodes.length - need}. ${S.nodes.length % 2 ? '' : 'Dodaj jeszcze jeden: parzysta liczba nie daje dodatkowego bezpieczeństwa.'}`)];
}
const removeNode = n => modal('Usunąć serwer ' + n.name + '?', h('div', {},
  h('p', {}, 'Zrób to tylko, gdy serwer nie wróci. Po chwilowej awarii dołączy sam i uzupełni kopie.'),
  h('p', {}, 'Bazy stracą na nim kopię. Potem dodaj nowy serwer i wskaż mu bazy przyciskiem Serwery przy każdej z nich.'), passField()), 'Usuń serwer', async f => { await run({cmd: 'remove', node: n.id}, f.get('pass')); toast('Serwer ' + n.name + ' usunięty z sieci.'); }, true);
function updateNote() {
  const u = S.update, old = S.nodes.filter(n => n.ver !== u?.version).length;
  if (u?.error) return h('div.note.err', {}, h('p', {}, h('b', {}, `Aktualizacja do ${u.version} stanęła. `), u.error + '. Pozostałe serwery zostały przy swojej wersji.'), btn('Zamknij', async () => { try { await run({cmd: 'update-stop'}); refresh(true); } catch (e) { toast(e.message, true); } }));
  if (u) return h('div.note', {'aria-live': 'polite'}, h('b', {}, `Aktualizuję do ${u.version}. `), u.node ? `Teraz: ${nname(u.node)}. ` : '', `Gotowe: ${S.nodes.length - old} z ${S.nodes.length}. Bazy przechodzą w tym czasie na inne serwery.`);
  if (S.latest) return h('div.note', {}, h('p', {}, h('b', {}, `Jest wersja ${S.latest}. `), 'Serwery zaktualizują się po kolei, a bazy przejdą w tym czasie na inne.'), btn('Aktualizuj wszystkie', () => modal('Zaktualizować do ' + S.latest + '?', h('div', {}, h('p', {}, 'Każda baza przełączy się co najmniej raz, co przerwie jej zapisy na kilka sekund. Gdy nowa wersja nie wstanie, serwer sam wróci do poprzedniej, a aktualizacja się zatrzyma.'), passField()), 'Aktualizuj', async f => { await run({cmd: 'update', name: S.latest}, f.get('pass')); }), '.pri', {disabled: !S.quorum}));
}
async function checkUpdate(e) {
  const b = e.currentTarget; b.disabled = true;
  try { const v = await run({cmd: 'update-check'}); await refresh(true); if (!S.latest) toast(`Najnowsza wersja to ${v}, serwery już ją mają.`); } catch (x) { toast(x.message, true); }
  b.disabled = false;
}
function invite() {
  modal('Dodaj serwer', h('div', {},
    field('Nazwa', inp('n', '', {required: true, pattern: '[a-z0-9][a-z0-9\\-]{0,20}', placeholder: 'np. waw1'}), 'Małe litery, cyfry i -.'),
    h('div.opts', {}, radio('r', 'data', true, 'Serwer z bazami', 'Trzyma kopie i przejmuje bazy po awarii. Ubuntu lub Debian, co najmniej 1 GB RAM.'), radio('r', 'witness', false, 'Świadek', 'Tylko głosuje, kto ma być głównym. Wystarczy najmniejszy VPS. Nie zna haseł ani danych.')),
    field('Adres z internetu', inp('a', '', {placeholder: 'https://waw1.db.example.com', type: 'url'}), 'Puste, gdy serwer jest za NAT-em: sam połączy się z pozostałymi.')), 'Pokaż polecenie', async f => {
    const inv = await run({cmd: 'invite', role: f.get('r')});
    const w = f.get('r') === 'witness', a = f.get('a').replace(/\/+$/, '');
    if (/[^\w.:/-]/.test(a)) throw new Error('Adres zawiera niedozwolone znaki.');
    modal('Uruchom na nowym serwerze', h('div', {}, copy(`curl -fsSL https://github.com/krzysztofchojka/junk-db/releases/latest/download/get.sh | sudo ${w ? 'JDB_WITNESS=1 ' : ''}sh -s join -name ${f.get('n')} -listen 127.0.0.1:7781${a ? ' -addr ' + a : ''} ${inv}`),
      h('p', {}, 'Polecenie działa raz, przez godzinę. Nie pokazuj go nikomu: wpuszcza do sieci', w ? '.' : ' i daje dostęp do baz.'),
      a && h('p.muted', {}, 'Skieruj ', h('b', {}, a), ' przez swoje proxy na http://127.0.0.1:7781 z włączonymi WebSockets. Jeśli proxy stoi na innej maszynie, zmień 127.0.0.1 w poleceniu na 0.0.0.0.')));
  });
}

// --- backupy ---

async function loadBackups() {
  if (!S?.backup) { backups = null; return; }
  try { backups = await run({cmd: 'backups'}); } catch (e) { backups = {error: e.message}; }
  if (view === 'kopie' && !$('.modal')) draw();
}
async function backupNow(d) {
  toast('Robię backup ' + d.name + '. Przy dużej bazie to potrwa.');
  try { await run({cmd: 'backup', name: d.name}); toast('Backup ' + d.name + ' gotowy.'); loadBackups(); } catch (e) { toast(d.name + ': ' + e.message, true); }
}
function target() {
  const b = S.backup;
  modal('Miejsce na backupy', h('div', {},
    field('Adres', inp('u', b?.url?.startsWith('https') ? b.url : '', {type: 'url', required: true, pattern: 'https://.+/.+', placeholder: 'https://cloud.kriss.waw.pl/junk-db'}), 'Panel junk-cloud albo dowolne S3, a po ukośniku nazwa bucketu. W junk-cloud serwer wybiera się sam.'),
    field('Klucz S3 (access key)', inp('k', '', {required: true})), field('Sekret', inp('s', '', {type: 'password', required: true, autocomplete: 'off'})),
    field('Ile ostatnich backupów każdej bazy zostawić', inp('keep', b?.keep || 14, {type: 'number', min: 1, max: 1000, required: true}), 'Robią się raz na dobę.'), passField()), 'Sprawdź i zapisz', async f => {
    toast((await run({cmd: 'backup-to', target: {url: f.get('u'), key: f.get('k'), secret: f.get('s'), keep: +f.get('keep')}}, f.get('pass'))).split('\n')[0]);
    setTimeout(loadBackups, 1500);
  });
}
const rescue = () => modal('Klucz ratunkowy', h('div', {}, h('p', {}, 'Tylko tym kluczem da się odczytać backupy, gdy przepadną wszystkie serwery. Zapisz go poza nimi, najlepiej w menedżerze haseł, razem z adresem, kluczem i sekretem miejsca na backupy.'), passField()), 'Pokaż klucz', async f => { const k = await run({cmd: 'rescue'}, f.get('pass')); modal('Klucz ratunkowy', h('div', {}, copy(k), h('p', {}, 'Kto go ma, odczyta wszystkie backupy.'))); });
const restore = x => modal('Odtwórz backup', h('div', {},
  h('p', {}, `Z backupu ${x.name.split('/')[0]} z ${when(x.time)} powstanie nowa baza. Obecna zostaje bez zmian.`),
  field('Nazwa nowej bazy', inp('n', '', {required: true, pattern: '[a-z][a-z0-9_]{0,30}', placeholder: 'np. sklep_wczoraj'})), field('Na których serwerach', pickNodes(firstTwo())),
  h('details', {}, h('summary', {}, 'Port'), field('Port na każdym serwerze', inp('port', '', {type: 'number', min: 1024, max: 65534, placeholder: 'wybierz automatycznie'}), 'Wpisz port utraconej bazy, żeby aplikacje połączyły się bez zmian.'))), 'Odtwórz', async f => {
  const m = f.getAll('m'); if (!m.length) throw new Error('Wybierz co najmniej jeden serwer.');
  await run({cmd: 'restore', from: x.name, name: f.get('n'), members: m, port: +f.get('port') || 0}); toast('Odtwarzam jako ' + f.get('n') + '.');
});
function viewBackups() {
  const b = S.backup, l = Array.isArray(backups) ? [...backups].sort((a, b) => a.time < b.time ? 1 : -1) : [];
  return [h('div.top', {}, h('h1', {}, 'Backupy'), h('span.sp'), btn('Klucz ratunkowy', rescue), btn(b ? 'Zmień miejsce' : 'Ustaw miejsce', target, b ? '' : '.pri', {disabled: !S.quorum})),
    b ? h('div.note', {}, h('b', {}, b.url), b.junkcloud ? ' · junk-cloud, najszybszy działający serwer' : '', ` · co dobę, ${pl(b.keep, 'ostatni', 'ostatnie', 'ostatnich')} · zaszyfrowane przed wysłaniem`)
      : h('div.note.warn', {}, 'Backupy są wyłączone. Kopia na drugim serwerze chroni przed awarią, ale nie przed pomyłką: skasowany wiersz znika od razu wszędzie.'),
    b && (backups?.error ? h('div.note.err', {}, 'Nie mogę odczytać listy: ' + backups.error) : card('Zapisane', backups ? table(['Baza', 'Kiedy', 'Rozmiar', ''], l.map(x => tr(x.name.split('/')[0], when(x.time), size(x.size), h('div.act', {}, btn('Odtwórz', () => restore(x)))))
      , 'Jeszcze żadnego. Pierwszy zrobi się sam w ciągu kilkunastu minut.') : h('div.empty', {}, 'Wczytuję…')))];
}

// --- konto ---

const unb = t => Uint8Array.from(atob(t.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));
const b64 = b => btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const canKey = () => isSecureContext && !!window.PublicKeyCredential;
const keyErr = e => { throw e.name === 'NotAllowedError' ? new Error('Potwierdzenie anulowane albo minął czas.') : e.name === 'InvalidStateError' ? new Error('To urządzenie ma już passkey do tego konta.') : e; };
async function keyLogin() {
  const o = (await api('passkey/start', {}, true)).publicKey, challenge = o.challenge;
  const c = await navigator.credentials.get({publicKey: {...o, challenge: unb(challenge), allowCredentials: []}}).catch(keyErr), r = c.response;
  await api('passkey/login', {challenge, cred: {id: c.id, rawId: b64(c.rawId), type: c.type, response: {clientDataJSON: b64(r.clientDataJSON), authenticatorData: b64(r.authenticatorData), signature: b64(r.signature), userHandle: r.userHandle ? b64(r.userHandle) : undefined}}});
}
const keyAdd = () => modal('Dodaj passkey', h('div', {}, h('p', {}, 'Zalogujesz się odciskiem palca, twarzą albo PIN-em, bez wpisywania hasła.'), field('Nazwa urządzenia', inp('n', /Mac/.test(navigator.platform) ? 'Mac' : '', {maxlength: 40, placeholder: 'np. telefon'})), passField()), 'Dodaj passkey', async f => {
  const o = (await api('me/passkey/start', {pass: f.get('pass'), name: f.get('n')})).publicKey, challenge = o.challenge;
  const c = await navigator.credentials.create({publicKey: {...o, challenge: unb(challenge), user: {...o.user, id: unb(o.user.id)}, excludeCredentials: (o.excludeCredentials || []).map(x => ({...x, id: unb(x.id)}))}}).catch(keyErr), r = c.response;
  await api('me/passkey/add', {challenge, cred: {id: c.id, rawId: b64(c.rawId), type: c.type, response: {clientDataJSON: b64(r.clientDataJSON), attestationObject: b64(r.attestationObject), transports: r.getTransports?.() || []}}});
  toast('Passkey dodany.');
});
const passForm = () => modal('Zmiana hasła', h('div', {}, passField('Obecne hasło'), field('Nowe hasło', inp('n', '', {type: 'password', minlength: 10, required: true, autocomplete: 'new-password'}), 'Co najmniej 10 znaków. Inne urządzenia zostaną wylogowane.'), field('Powtórz nowe hasło', inp('n2', '', {type: 'password', required: true, autocomplete: 'new-password'}))), 'Zmień hasło', async f => {
  if (f.get('n') !== f.get('n2')) throw new Error('Nowe hasła się różnią.');
  await api('me/password', {pass: f.get('pass'), new: f.get('n')}); toast('Hasło zmienione.');
});
const onlyKey = on => modal(on ? 'Logować tylko passkeyem?' : 'Znów pozwolić na hasło?', h('div', {}, h('p', {}, on ? 'Samo hasło przestanie wystarczać do logowania. Gdy zgubisz urządzenie, dostęp przywróci polecenie „junk-db … user” na serwerze.' : 'Do logowania wystarczy hasło.'), passField()), on ? 'Włącz' : 'Pozwól', f => api('me/only-passkey', {on, pass: f.get('pass')}));
const userAdd = () => modal('Nowe konto', h('div', {}, h('p', {}, 'Każde konto ma pełny dostęp do baz i serwerów.'), field('Nazwa', inp('u', '', {required: true, pattern: '[a-z0-9][a-z0-9._\\-]{0,31}'})), passField()), 'Dodaj konto', async f => {
  const r = await api('users/add', {user: f.get('u'), pass: f.get('pass')});
  modal('Konto ' + f.get('u'), h('div', {}, h('p', {}, 'Przekaż to hasło właścicielowi konta. Drugi raz go nie zobaczysz.'), copy(r.pass)));
});
function viewMe() {
  const m = S.me;
  return [h('div.top', {}, h('h1', {}, 'Konto ' + m.name)),
    card('Logowanie', h('div.b', {},
      h('p.row', {}, h('b', {}, 'Hasło'), btn('Zmień hasło', passForm), btn('Wyloguj inne urządzenia', async () => { try { await api('me/logout-all', {}); toast('Inne urządzenia wylogowane.'); } catch (e) { toast(e.message, true); } })),
      h('p.row', {}, h('b', {}, 'Passkey'), canKey() ? btn('Dodaj passkey', keyAdd, m.keys.length ? '' : '.pri') : h('span.muted', {}, 'Żeby dodać, otwórz panel przez https:// i domenę.')),
      m.keys.length > 0 && [table(['Urządzenie', 'Domena', 'Dodany', ''], m.keys.map(k => tr(k.name, h('span.mono', {}, k.rp), when(k.created), h('div.act', {}, btn('Usuń', () => modal('Usunąć passkey ' + k.name + '?', passField(), 'Usuń passkey', f => api('me/passkey/delete', {id: k.id, pass: f.get('pass')}), true), '.bad'))))),
        h('p.row', {style: 'margin-top:12px'}, m.only_key ? st('ok', 'hasło nie wystarcza do logowania') : st('warn', 'można też zalogować się samym hasłem'), btn(m.only_key ? 'Pozwól na hasło' : 'Tylko passkey', () => onlyKey(!m.only_key)))])),
    card('Konta', table(['Nazwa', ''], S.users.map(u => tr(u, h('div.act', {}, u !== m.name && btn('Usuń', () => modal('Usunąć konto ' + u + '?', passField(), 'Usuń konto', f => api('users/delete', {user: u, pass: f.get('pass')}), true), '.bad')))), ''), btn('Dodaj konto', userAdd))];
}

// --- całość ---

async function servers() {
  const box = h('div.opts', {}, 'Mierzę…');
  modal('Serwer panelu', h('div', {}, h('p', {}, 'Panel sam łączy się z najszybszym działającym serwerem.'), box), 'Wybierz', async f => { const n = await net.setServer(f.get('s') || ''); if (!n) throw new net.Down(); toast('Panel łączy się z ' + n.name + '.'); });
  await net.measure();
  box.replaceChildren(radio('s', '', !net.chosen(), 'Najszybszy', 'wybierany automatycznie'), ...net.list().map(n => { const d = net.delay.get(n.id); return radio('s', n.id, net.chosen() === n.id, n.name, d == null ? 'nie odpowiada' : Math.round(d) + ' ms', {disabled: d == null}); }));
}
const srv = () => net.cloud && btn('Serwer: ' + (net.current()?.name || '?'), servers, '.who');

let doc = null, adminDoc = null;
const docTabs = () => S && h('div.tabs', {}, [['dokumentacja', 'Łączenie aplikacji'], ['odzyskiwanie', 'Awarie i odzyskiwanie']].map(([k, t]) => btn(t, () => { location.hash = k; }, k === view ? '.on' : '')));
const viewDocs = () => [h('div.top', {}, h('h1', {}, 'Dokumentacja')), docTabs(), doc ??= docs(h, copy, m => toast(m, true))];
// Tę część serwer daje tylko zalogowanym.
const viewAdmin = () => [h('div.top', {}, h('h1', {}, 'Dokumentacja')), docTabs(), adminDoc ??= docs(h, copy, m => toast(m, true), {view: 'odzyskiwanie', load: () => api('admin').then(r => r.text), name: 'junk-db-odzyskiwanie.md'})];
const reading = () => view === 'dokumentacja' ? doc : view === 'odzyskiwanie' ? adminDoc : null;
// Dokumentację można czytać bez konta.
function guest() {
  $('#app').replaceChildren(h('header', {}, h('div.logo', {}, h('img', {src: 'icon.svg', alt: ''}), 'junk-db'), h('span.sp'), h('a.btn', {href: '#bazy'}, 'Zaloguj')), h('main.docpage', {}, viewDocs()));
  doc.go();
}

function draw() {
  if (!S) return;
  if (!views[view] && view !== 'odzyskiwanie') view = 'bazy';
  const body = {bazy: viewDBs, serwery: viewNodes, kopie: viewBackups, konto: viewMe, dokumentacja: viewDocs, odzyskiwanie: viewAdmin}[view](), tab = view === 'odzyskiwanie' ? 'dokumentacja' : view;
  $('#app').replaceChildren(h('div.shell', {}, h('header', {}, h('div.logo', {}, h('img', {src: 'icon.svg', alt: ''}), 'junk-db'), h('span.sp'), srv(), btn('Wyloguj', async () => { try { await api('logout', {}); } catch { /* i tak wychodzimy */ } S = null; login(); }, '.who')),
    h('nav', {'aria-label': 'Menu'}, Object.entries(views).map(([k, t]) => h('a' + (k === tab ? '.on' : ''), {href: '#' + k, 'aria-current': k === tab ? 'page' : null}, t))),
    h('main', {}, !S.quorum && h('div.note.err', {}, 'Ten serwer nie widzi większości sieci. Zapisy do baz są wstrzymane, a niczego nie da się teraz zmienić.'), body)));
}

function login() {
  document.querySelectorAll('.modal').forEach(m => m.remove()); document.body.classList.remove('lock');
  if (view === 'dokumentacja') return guest();
  const er = h('p', {role: 'alert', style: 'color:var(--danger)'}), go = h('button.pri', {type: 'submit'}, 'Zaloguj');
  const fail = x => {
    er.textContent = x.message;
    if (!x.wait) return;
    const end = Date.now() + x.wait * 1000, tick = () => { const s = Math.ceil((end - Date.now()) / 1000); go.disabled = s > 0; go.textContent = s > 0 ? `Spróbuj za ${s} s` : 'Zaloguj'; if (s > 0) setTimeout(tick, 500); else er.textContent = ''; };
    tick();
  };
  const f = h('form', {onsubmit: async e => { e.preventDefault(); er.textContent = ''; go.disabled = true; const d = new FormData(f); try { await api('login', {user: d.get('u').trim(), pass: d.get('p')}); go.disabled = false; await start(); } catch (x) { go.disabled = false; fail(x); } }},
    h('div', {html: mascot('ok')}), h('h1', {}, 'junk-db'),
    field('Konto', inp('u', '', {autocomplete: 'username', required: true, autocapitalize: 'none'})), field('Hasło', inp('p', '', {type: 'password', autocomplete: 'current-password', required: true})), er, go,
    canKey() && btn('Zaloguj passkeyem', async () => { er.textContent = ''; try { await keyLogin(); await start(); } catch (x) { fail(x); } }, '.key'),
    h('p', {style: 'text-align:center;margin-top:12px'}, h('a', {href: '#dokumentacja'}, 'Dokumentacja'), net.cloud && [' ', srv()]));
  $('#app').replaceChildren(h('div.login', {}, f));
}
function down() {
  if (view === 'dokumentacja') return guest();
  $('#app').replaceChildren(h('div.login', {}, h('div', {}, h('div', {html: mascot('off')}), h('h1', {}, 'Żaden serwer nie odpowiada'), h('p', {}, 'Sprawdzam dalej. Panel wróci sam.')))); }

let busy = false, drawn = '';
async function refresh(force) {
  if (busy) return;
  busy = true;
  try {
    const s = await api('status');
    S = s;
    // Bez liczników, które rosną cały czas: rysowanie od nowa gubi zaznaczenie i fokus.
    const now = JSON.stringify([s, view], (k, v) => k === 'lsn' ? undefined : k === 'age' ? v >= 0 && v < 10 : v);
    if (!$('.modal') && (force || now !== drawn && !reading())) { drawn = now; draw(); }
  } catch (e) { if (e.down) { S = null; drawn = ''; down(); } } finally { busy = false; }
}
async function start() { drawn = ''; if (!S && view === 'dokumentacja') guest(); await refresh(true); if (S) loadBackups(); }
addEventListener('hashchange', () => {
  const was = view;
  view = hash();
  if (was === view && reading()) return reading().go();
  if (S) { draw(); if (reading()) reading().go(); else scrollTo(0, 0); } else if (view === 'dokumentacja') guest(); else start();
  if (S && view === 'kopie') loadBackups();
});
setInterval(() => { if (!document.hidden && !$('form:has([name=u][autocomplete=username]), .docpage')) refresh(); }, 4000);
document.addEventListener('visibilitychange', () => { if (!document.hidden && S) refresh(); });
start();
