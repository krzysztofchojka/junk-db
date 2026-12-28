/**
 * junk-db przez HTTPS, bez dodatkowych programów i paczek (Node 18+, Deno, Bun, Cloudflare Workers).
 * PostgreSQL i MariaDB. Klucz dostępu utworzysz w panelu. Nie używaj w przeglądarce: klucz daje pełny dostęp do bazy.
 *
 *   import {JunkDB} from './junkdb.mjs';
 *   const db = new JunkDB(process.env.JDB_KEY);
 *   const rows = await db.query('select * from posts where id = $1', [5]);    // PostgreSQL: $1, $2…
 *   const rows = await db.query('select * from posts where id = ?', [5]);     // MariaDB: ?
 *   const r = await db.exec('insert into posts(title) values (?)', ['Cześć']); // r.affected, r.insertId (MariaDB)
 *   await db.transaction([['update a set x=x-1'], ['update b set x=x+1']]);    // wszystko albo nic
 */
export class JunkDBError extends Error {
  constructor(message, status = 0) { super(message); this.name = 'JunkDBError'; this.status = status; }
}

const encode = b => btoa(Array.from(b, c => String.fromCharCode(c)).join(''));
const decode = s => Uint8Array.from(atob(s), c => c.charCodeAt(0));
// Połączenie nie powstało, więc zapis na pewno nie wyszedł i wolno go wysłać do innego serwera.
const unsent = /^(ECONNREFUSED|ENOTFOUND|EAI_AGAIN|EHOSTUNREACH|ENETUNREACH|UND_ERR_CONNECT_TIMEOUT|CERT_|ERR_TLS|DEPTH_ZERO|SELF_SIGNED|UNABLE_TO)/;

export class JunkDB {
  #urls; #auth; #timeout;

  constructor(key, {timeout = 30000} = {}) {
    let k;
    try {
      const [, body] = /^jdbc1\.(.+)$/.exec(key.trim());
      k = JSON.parse(new TextDecoder().decode(decode(body.replace(/-/g, '+').replace(/_/g, '/'))));
    } catch { /* niżej */ }
    if (!k?.u?.length || !k.i || !k.s) throw new JunkDBError('Nieprawidłowy klucz dostępu junk-db');
    if (!k.u.every(u => /^(https:\/\/|http:\/\/127\.0\.0\.1[:/])/.test(u + '/'))) throw new JunkDBError('Klucz zawiera adres bez szyfrowania');
    this.#urls = k.u; this.#auth = `Bearer ${k.i}.${k.s}`; this.#timeout = timeout;
  }

  /** Wiersze jako obiekty. */
  async query(sql, params = []) { return (await this.transaction([[sql, params]]))[0].rows; }

  /** {affected, insertId}; insertId tylko w MariaDB. */
  async exec(sql, params = []) {
    const {affected, insertId} = (await this.transaction([[sql, params]]))[0];
    return {affected, insertId};
  }

  /** Lista [sql, parametry]. Zwraca {rows, affected, insertId} dla każdego zapytania. */
  async transaction(queries) {
    const r = await this.#send(queries);
    return r.map(x => ({
      rows: (x.rows || []).map(row => Object.fromEntries(row.map((v, i) => [x.columns[i], v && typeof v === 'object' ? decode(v.base64) : v]))),
      affected: x.affected, insertId: x.insert_id || 0,
    }));
  }

  async #send(queries) {
    // Czysty odczyt można powtórzyć na innym serwerze.
    const safe = queries.every(([sql]) => /^\s*(select|show)\b(?![^]*\b(into|for\s+update|nextval|setval)\b)/i.test(sql));
    const body = JSON.stringify({queries: queries.map(([sql, params = []]) => ({sql, params: params.map(v => v === undefined ? null : v instanceof Uint8Array ? {base64: encode(v)} : v)}))});
    let last = '';
    for (const url of [...this.#urls]) {
      let sent = true, r, j;
      try {
        r = await fetch(url + '/-/v1/sql', {method: 'POST', body, headers: {Authorization: this.#auth, 'Content-Type': 'application/json'}, signal: AbortSignal.timeout(this.#timeout)});
        last = 'HTTP ' + r.status;
        j = await r.json();
      } catch (e) {
        if (!r) { last = e.cause?.code || e.message; sent = !unsent.test(e.cause?.code || ''); }
      }
      if (j?.results) {
        this.#urls = [url, ...this.#urls.filter(u => u !== url)]; // działający na początek
        return j.results;
      }
      if (j?.error) throw new JunkDBError(j.error, r.status);
      if (!safe && sent) throw new JunkDBError(`Połączenie zerwane w trakcie zapisu (${last}). Sprawdź, czy się wykonał.`);
    }
    throw new JunkDBError(`Żaden serwer junk-db nie odpowiada (${last})`);
  }
}
