// Dokumentacja: czytnik Markdown obsługuje tyle, ile używa docs/docs.md.
const file = p => new URL('docs/' + p, import.meta.url).href;
// Jak na GitHubie, żeby te same odnośniki działały w panelu, w repo i w pobranym pliku.
const slug = t => t.toLowerCase().replace(/[^\p{L}\p{N}\s_-]/gu, '').trim().replace(/ /g, '-');
const read = f => fetch(file(f), {signal: AbortSignal.timeout(10000)}).then(r => { if (!r.ok) throw new Error('HTTP ' + r.status); return r.text(); });

// Kolorowanie składni: k słowo kluczowe, s tekst, c komentarz, n liczba, v zmienna, f funkcja.
const words = {
  js: 'import from export default const let var function async await return new class extends constructor this super if else for of in while do try catch finally throw typeof null undefined true false',
  php: 'require function return new class extends public private if else for foreach while as try catch throw int string array null true false use define echo',
  sql: 'select from where insert into values update set delete create table on conflict do nothing ignore and or not order by limit returning',
  sh: 'sudo curl sh export',
};
const str = `"(?:\\\\[^]|[^"\\\\])*"|'(?:\\\\[^]|[^'\\\\])*'`;
const rules = {
  js: {c: '//.*|/\\*[^]*?\\*/', s: str + '|`(?:\\\\[^]|[^`\\\\])*`|(?<=[(,=!?&|:]\\s*)/(?![/*])(?:\\\\.|\\[(?:\\\\.|[^\\]])*\\]|[^/\\n\\\\])+/[gimsuy]*'},
  php: {c: '//.*|/\\*[^]*?\\*/', s: str, v: '\\$\\w+'},
  sql: {c: '--.*', s: str, v: '\\$\\d+|\\?'},
  sh: {c: '(?<=^|\\s)#.*', s: str, v: '\\$\\w+|\\b[A-Z_]{3,}(?==)|(?<=\\s)--?[a-z][\\w-]*'},
  json: {v: '"[^"\\n]*"(?=\\s*:)', s: str, k: '\\b(?:true|false|null)\\b'},
};
rules.powershell = {s: str, v: '\\$[\\w:]+|(?<=\\s)-[a-z]+'};
function paint(h, t, lang) {
  const r = rules[lang]; if (!r) return t;
  const all = {...r, k: r.k || words[lang] && `\\b(?:${words[lang].replace(/ /g, '|')})\\b`, n: '\\b\\d[\\d_.]*\\b', f: '\\b[A-Za-z_]\\w*(?=\\()'};
  const o = []; let i = 0;
  for (const m of t.matchAll(new RegExp(Object.entries(all).filter(x => x[1]).map(([k, v]) => `(?<${k}>${v})`).join('|'), 'gm'))) {
    if (!m[0]) continue;
    o.push(t.slice(i, m.index), h('span.x-' + Object.keys(m.groups).find(k => m.groups[k] !== undefined), {}, m[0]));
    i = m.index + m[0].length;
  }
  return [...o, t.slice(i)];
}

const link = /^\[Pobierz [^\]]+\]\(([\w.]+)\)$/;

// own: rozdział spoza strony, {view, load, name}.
export function docs(h, copy, fail, own = {view: 'dokumentacja', load: () => read('docs.md'), name: 'junk-db-dokumentacja.md'}) {
  const code = (t, lang) => copy(t, paint(h, t, lang));
  const text = t => {
    const o = []; let i = 0;
    for (const m of t.matchAll(/`([^`]+)`|\*\*([^*]+)\*\*|\[([^\]]+)\]\(([^)]+)\)/g)) {
      o.push(t.slice(i, m.index), m[1] ? h('code', {}, m[1]) : m[2] ? h('b', {}, m[2]) : h('a', {href: m[4].replace(/^#/, `#${own.view}/`)}, m[3]));
      i = m.index + m[0].length;
    }
    return [...o, t.slice(i)];
  };
  const lang = n => n.endsWith('.php') ? 'php' : 'js';
  // Cały plik klasy: do pobrania i do podejrzenia.
  const source = n => {
    const box = h('div', {}, 'Wczytuję…');
    const d = h('details', {}, h('summary', {}, 'Pokaż cały plik ' + n), box);
    d.addEventListener('toggle', () => read(n).then(t => box.replaceChildren(code(t.trimEnd(), lang(n)))).catch(() => box.replaceChildren('Nie udało się wczytać pliku.')), {once: true});
    return [h('p', {}, h('a', {href: file(n), download: n}, 'Pobierz ' + n)), d];
  };
  // Całość w jednym pliku, z klasami w środku zamiast odnośników do nich.
  const save = async () => {
    try {
      let t = await own.load();
      for (const [l, n] of [...t.matchAll(new RegExp(link, 'gm'))]) { const c = await read(n); t = t.replace(l, () => 'Plik `' + n + '`:\n\n```' + lang(n) + '\n' + c.trimEnd() + '\n```'); }
      const u = URL.createObjectURL(new Blob([t], {type: 'text/markdown;charset=utf-8'}));
      h('a', {href: u, download: own.name}).click();
      setTimeout(() => URL.revokeObjectURL(u), 60000);
    } catch { fail('Nie udało się pobrać dokumentacji. Spróbuj ponownie.'); }
  };
  const render = src => {
    const L = src.split('\n'), o = [], toc = [];
    const block = (i, test) => { let n = i; while (L[n] !== undefined && test(L[n])) n++; return n; };
    for (let i = 0; i < L.length; i++) {
      const l = L[i]; let m;
      if (l.startsWith('```')) { const n = block(i + 1, x => !x.startsWith('```')); o.push(code(L.slice(i + 1, n).join('\n'), l.slice(3))); i = n; }
      else if (m = l.match(/^(#+) (.*)$/)) {
        if (m[1] === '#') continue; // tytuł ma już strona
        const id = m[1] === '##' ? slug(m[2]) : null;
        if (id) toc.push([id, m[2]]);
        o.push(h('h' + m[1].length, {id: id && 'd-' + id}, text(m[2])));
      } else if (l[0] === '|') {
        const n = block(i, x => x[0] === '|'), r = L.slice(i, n).map(x => x.slice(1, -1).split('|').map(c => c.trim()));
        o.push(h('div.scroll', {}, h('table', {}, h('thead', {}, h('tr', {}, r[0].map(x => h('th', {}, x)))), h('tbody', {}, r.slice(2).map(x => h('tr', {}, x.map(y => h('td', {}, text(y)))))))));
        i = n - 1;
      } else if (m = l.match(/^(- |\d+\. )/)) {
        const re = m[1] === '- ' ? /^- / : /^\d+\. /, n = block(i, x => re.test(x));
        o.push(h(m[1] === '- ' ? 'ul' : 'ol', {}, L.slice(i, n).map(x => h('li', {}, text(x.replace(re, '')))))); i = n - 1;
      } else if (m = l.match(link)) o.push(source(m[1]));
      else if (l.trim()) o.push(h('p', {}, text(l)));
    }
    return [h('p', {}, h('button', {type: 'button', onclick: save}, 'Pobierz całość jako .md')), h('div.toc', {}, toc.map(([id, t]) => h('a', {href: `#${own.view}/` + id}, t))), ...o.flat()];
  };
  const box = h('div.b.doc', {}, 'Wczytuję…');
  const el = h('section.card', {}, box);
  el.go = () => { const x = document.getElementById('d-' + decodeURIComponent(location.hash.split('/')[1] || '')); if (x) x.scrollIntoView(); else scrollTo(0, 0); };
  el.load = () => own.load()
    .then(t => { box.replaceChildren(...render(t)); el.ready = true; el.go(); }).catch(() => { box.replaceChildren('Nie udało się wczytać dokumentacji. Próbuję dalej…'); setTimeout(el.load, 5000); });
  el.load();
  return el;
}
