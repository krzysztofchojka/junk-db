// Dokumentacja: czytnik Markdown obsługuje tyle, ile używa docs/docs.md.
const file = p => new URL('docs/' + p, import.meta.url).href;
const slug = t => t.toLowerCase().normalize('NFD').replace(/[\u0300-\u036f]/g, '').replace(/ł/g, 'l').replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '');

export function docs(h, copy) {
  const text = t => {
    const o = []; let i = 0;
    for (const m of t.matchAll(/`([^`]+)`|\*\*([^*]+)\*\*|\[([^\]]+)\]\(([^)]+)\)/g)) {
      o.push(t.slice(i, m.index), m[1] ? h('code', {}, m[1]) : m[2] ? h('b', {}, m[2]) : h('a', {href: m[4]}, m[3]));
      i = m.index + m[0].length;
    }
    return [...o, t.slice(i)];
  };
  // Cały plik klasy: do pobrania i do podejrzenia.
  const source = n => {
    const box = h('div', {}, 'Wczytuję…');
    const d = h('details', {}, h('summary', {}, 'Pokaż cały plik ' + n), box);
    d.addEventListener('toggle', () => fetch(file(n)).then(r => { if (!r.ok) throw 0; return r.text(); }).then(t => box.replaceChildren(copy(t.trimEnd()))).catch(() => box.replaceChildren('Nie udało się wczytać pliku.')), {once: true});
    return [h('p', {}, h('a', {href: file(n), download: n}, 'Pobierz ' + n)), d];
  };
  const render = src => {
    const L = src.split('\n'), o = [], toc = [];
    const block = (i, test) => { let n = i; while (L[n] !== undefined && test(L[n])) n++; return n; };
    for (let i = 0; i < L.length; i++) {
      const l = L[i]; let m;
      if (l.startsWith('```')) { const n = block(i + 1, x => !x.startsWith('```')); o.push(copy(L.slice(i + 1, n).join('\n'))); i = n; }
      else if (m = l.match(/^(#+) (.*?)(?: \{(\w+)\})?$/)) {
        const id = m[1] === '##' ? m[3] || slug(m[2]) : null;
        if (id) toc.push([id, m[2]]);
        o.push(h('h' + m[1].length, {id: id && 'd-' + id}, text(m[2])));
      } else if (l[0] === '|') {
        const n = block(i, x => x[0] === '|'), r = L.slice(i, n).map(x => x.slice(1, -1).split('|').map(c => c.trim()));
        o.push(h('div.scroll', {}, h('table', {}, h('thead', {}, h('tr', {}, r[0].map(x => h('th', {}, x)))), h('tbody', {}, r.slice(2).map(x => h('tr', {}, x.map(y => h('td', {}, text(y)))))))));
        i = n - 1;
      } else if (m = l.match(/^(- |\d+\. )/)) {
        const re = m[1] === '- ' ? /^- / : /^\d+\. /, n = block(i, x => re.test(x));
        o.push(h(m[1] === '- ' ? 'ul' : 'ol', {}, L.slice(i, n).map(x => h('li', {}, text(x.replace(re, '')))))); i = n - 1;
      } else if (m = l.match(/^\{\{(.+)\}\}$/)) o.push(source(m[1]));
      else if (l.trim()) o.push(h('p', {}, text(l)));
    }
    return [h('div.toc', {}, toc.map(([id, t]) => h('a', {href: '#dokumentacja/' + id}, t))), ...o.flat()];
  };
  const box = h('div.b.doc', {}, 'Wczytuję…');
  const el = h('section.card', {}, box);
  el.go = () => { const x = document.getElementById('d-' + location.hash.split('/')[1]); if (x) x.scrollIntoView(); else scrollTo(0, 0); };
  el.load = () => fetch(file('docs.md'), {signal: AbortSignal.timeout(10000)}).then(r => { if (!r.ok) throw 0; return r.text(); })
    .then(t => { box.replaceChildren(...render(t)); el.ready = true; el.go(); }).catch(() => { box.replaceChildren('Nie udało się wczytać dokumentacji. Próbuję dalej…'); setTimeout(el.load, 5000); });
  el.load();
  return el;
}
