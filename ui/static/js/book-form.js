// Formulario de libros: sugiere autores, editoriales y etiquetas que ya
// existen y avisa antes de crear uno nuevo, para no acabar con «Garcia
// Marquez» y «García Márquez» como dos autores distintos. Las listas
// vienen incrustadas en la página (script#book-form-options).
//
// El servidor hace la misma comparación (sin mayúsculas, acentos ni
// espacios de más), así que aunque este script no corra, una variante
// trivial reutiliza el registro existente. Lo que solo puede hacer el
// script es avisar de las parecidas («Marquez» vs «García Márquez»).
(function () {
  'use strict';

  var dataEl = document.getElementById('book-form-options');
  if (!dataEl) return;
  var opts;
  try { opts = JSON.parse(dataEl.textContent) || {}; } catch (e) { return; }
  var authors = opts.authors || [];
  var publishers = opts.publishers || [];
  var tags = opts.tags || [];

  // ---------- utilidades ----------

  function fold(s) {
    return (s || '').normalize('NFD').replace(/[\u0300-\u036f]/g, '')
      .toLowerCase().replace(/\s+/g, ' ').trim();
  }

  // Distancia de edición con corte: devuelve max+1 si ya se pasó.
  function lev(a, b, max) {
    if (Math.abs(a.length - b.length) > max) return max + 1;
    var prev = [], cur = [], i, j;
    for (j = 0; j <= b.length; j++) prev[j] = j;
    for (i = 1; i <= a.length; i++) {
      cur = [i];
      var best = i;
      for (j = 1; j <= b.length; j++) {
        cur[j] = Math.min(prev[j] + 1, cur[j - 1] + 1, prev[j - 1] + (a[i - 1] === b[j - 1] ? 0 : 1));
        if (cur[j] < best) best = cur[j];
      }
      if (best > max) return max + 1;
      prev = cur;
    }
    return prev[b.length];
  }

  // Tolerancia según el largo: 1 error en nombres cortos, hasta 3 en largos.
  function tolerance(s) { return s.length <= 5 ? 1 : s.length <= 12 ? 2 : 3; }

  function plural(n, one, many) { return n + ' ' + (n === 1 ? one : many); }

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  }

  function flash(input) {
    input.classList.add('ring-2', 'ring-brand/50');
    setTimeout(function () { input.classList.remove('ring-2', 'ring-brand/50'); }, 1500);
  }

  function setValue(input, v) {
    input.value = v;
    flash(input);
    input.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function debounce(fn, ms) {
    var t;
    return function () { clearTimeout(t); t = setTimeout(fn, ms); };
  }

  // Línea de estado bajo un campo: tono ok / warn / new.
  var tones = {
    ok: 'text-green-600',
    same: 'text-gray-600',
    warn: 'text-amber-900 bg-amber-50 border border-amber-300 rounded px-2 py-1',
    new: 'text-red-600'
  };
  function status(box, tone, text) {
    var p = el('p', 'mt-1 text-xs ' + tones[tone], text);
    box.appendChild(p);
    return p;
  }
  function choiceButton(text, onClick) {
    var b = el('button', 'ml-1 cursor-pointer rounded border border-gray-300 bg-white px-1.5 py-0.5 text-xs text-gray-800 hover:border-gray-500 hover:text-blue-600', text);
    b.type = 'button';
    b.addEventListener('click', onClick);
    return b;
  }

  // ---------- autores ----------

  function authorLabel(a) { return a.n ? a.l + ', ' + a.n : a.l; }
  function authorFull(a) { return a.n ? a.n + ' ' + a.l : a.l; }

  var authorByKey = {}, authorByLabel = {};
  authors.forEach(function (a) {
    a.fl = fold(a.l); a.fn = fold(a.n);
    a.ff = (a.fl + ' ' + a.fn).trim();
    var k = a.fl + '|' + a.fn;
    if (!authorByKey[k] || authorByKey[k].b < a.b) authorByKey[k] = a;
    authorByLabel[authorLabel(a)] = a;
  });

  var authorList = document.getElementById('authors-list');
  if (authorList) {
    authors.forEach(function (a) {
      var o = document.createElement('option');
      o.value = authorLabel(a);
      authorList.appendChild(o);
    });
  }

  function similarAuthors(last, name) {
    var fl = fold(last), fn = fold(name), ff = (fl + ' ' + fn).trim();
    var out = [];
    authors.forEach(function (a) {
      var score = 0;
      if (a.fl === fl) score = 3;                            // mismo apellido, otro nombre
      else if (lev(a.fl, fl, tolerance(fl)) <= tolerance(fl)) score = 2; // apellido con erratas
      else if (fl.length >= 4 && (a.fl.indexOf(fl) >= 0 || fl.indexOf(a.fl) >= 0) && a.fl.length >= 4) score = 1; // «Marquez» vs «Garcia Marquez»
      else if (lev(a.ff, ff, tolerance(ff)) <= tolerance(ff)) score = 1;
      if (score) out.push({ a: a, s: score });
    });
    out.sort(function (x, y) { return y.s - x.s || y.a.b - x.a.b; });
    return out.slice(0, 4).map(function (x) { return x.a; });
  }

  function wireAuthor(lastId, nameId, boxId, what) {
    var last = document.getElementById(lastId);
    var name = document.getElementById(nameId);
    var box = document.getElementById(boxId);
    if (!last || !name || !box) return;

    function use(a) {
      last.value = a.l; name.value = a.n || '';
      flash(last); flash(name);
      update();
    }

    function update() {
      box.textContent = '';
      var l = last.value.trim(), n = name.value.trim();
      if (!l) return;
      var hit = authorByKey[fold(l) + '|' + fold(n)];
      if (hit) {
        if (hit.l === l && (hit.n || '') === n) {
          status(box, 'ok', '✓ Autor existente · ' + plural(hit.b, 'libro', 'libros'));
        } else {
          var p = status(box, 'same', '✓ Es el autor existente «' + authorLabel(hit) + '» (' + plural(hit.b, 'libro', 'libros') + '); se guardará con esa escritura.');
          p.appendChild(choiceButton('Usar esa escritura', function () { use(hit); }));
        }
        return;
      }
      status(box, 'new', '+ Se creará ' + what + ': ' + (n ? n + ' ' + l : l));
      var sims = similarAuthors(l, n);
      if (sims.length) {
        var w = status(box, 'warn', '¿Quisiste decir…?');
        sims.forEach(function (a) {
          w.appendChild(choiceButton(authorLabel(a) + ' (' + a.b + ')', function () { use(a); }));
        });
      }
    }

    // Elegir «Apellido, Nombre» de la lista lo reparte en los dos campos.
    last.addEventListener('input', function () {
      var a = authorByLabel[last.value];
      if (a && last.value.indexOf(',') >= 0) { use(a); return; }
    });
    var deb = debounce(update, 150);
    last.addEventListener('input', deb);
    name.addEventListener('input', deb);
    update();
  }

  wireAuthor('author_last_name', 'author_name', 'author-status', 'un nuevo autor');
  wireAuthor('author2_last_name', 'author2_name', 'author2-status', 'un nuevo autor');

  // ---------- editoriales ----------

  // Para buscar parecidas se ignoran las palabras genéricas: «Editorial
  // Anagrama» y «Anagrama» son la misma.
  var publisherNoise = /\b(editorial|editoriales|ediciones|edicions|editores|editora|editions|edizioni|ed|eds|libros|books|press|publishing|publishers|grupo|sello|s ?a|s ?l|s ?a ?de ?c ?v|de|c ?v|y|the)\b/g;
  function publisherCore(s) {
    return fold(s).replace(/[.,]/g, ' ').replace(publisherNoise, ' ').replace(/\s+/g, ' ').trim();
  }

  var publisherByKey = {};
  publishers.forEach(function (p) {
    p.f = fold(p.n); p.c = publisherCore(p.n);
    if (!publisherByKey[p.f] || publisherByKey[p.f].b < p.b) publisherByKey[p.f] = p;
  });
  var publisherList = document.getElementById('publishers-list');
  if (publisherList) {
    publishers.forEach(function (p) {
      var o = document.createElement('option');
      o.value = p.n;
      publisherList.appendChild(o);
    });
  }

  (function () {
    var input = document.getElementById('publisher_name');
    var box = document.getElementById('publisher-status');
    if (!input || !box) return;
    function update() {
      box.textContent = '';
      var v = input.value.trim();
      if (!v) return;
      var hit = publisherByKey[fold(v)];
      if (hit) {
        if (hit.n === v) status(box, 'ok', '✓ Editorial existente · ' + plural(hit.b, 'libro', 'libros'));
        else {
          var p = status(box, 'same', '✓ Es la editorial existente «' + hit.n + '»; se guardará con esa escritura.');
          p.appendChild(choiceButton('Usar esa escritura', function () { setValue(input, hit.n); }));
        }
        return;
      }
      status(box, 'new', '+ Se creará una nueva editorial: ' + v);
      var core = publisherCore(v);
      if (!core) return;
      var sims = publishers.filter(function (p) {
        if (!p.c) return false;
        return p.c === core || lev(p.c, core, tolerance(core)) <= tolerance(core) ||
          (core.length >= 4 && p.c.length >= 4 && (p.c.indexOf(core) >= 0 || core.indexOf(p.c) >= 0));
      }).sort(function (a, b) { return b.b - a.b; }).slice(0, 4);
      if (sims.length) {
        var w = status(box, 'warn', '¿Quisiste decir…?');
        sims.forEach(function (p) {
          w.appendChild(choiceButton(p.n + ' (' + p.b + ')', function () { setValue(input, p.n); }));
        });
      }
    }
    input.addEventListener('input', debounce(update, 150));
    update();
  })();

  // ---------- etiquetas ----------

  (function () {
    var input = document.getElementById('tags');
    var box = document.getElementById('tags-status');
    var sugg = document.getElementById('tags-suggest');
    if (!input || !box || !sugg) return;

    var tagByKey = {};
    tags.forEach(function (t) {
      t.f = fold(t.n);
      if (!tagByKey[t.f] || tagByKey[t.f].b < t.b) tagByKey[t.f] = t;
    });
    var popular = tags.slice().sort(function (a, b) { return b.b - a.b; });

    function tokens() {
      return input.value.split(',').map(function (s) { return s.trim(); });
    }
    function setTokens(list, keepOpen) {
      var clean = list.filter(function (s) { return s !== ''; });
      input.value = clean.join(', ') + (keepOpen && clean.length < 5 ? ', ' : '');
      input.focus();
      input.dispatchEvent(new Event('input', { bubbles: true }));
    }

    function chip(text, cls) { return el('span', 'inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-xs ' + cls, text); }

    function update() {
      box.textContent = '';
      sugg.textContent = '';
      var all = tokens();
      var done = all.slice(0, -1).filter(Boolean);
      var current = all[all.length - 1];
      var complete = all.filter(Boolean);

      // Estado de cada etiqueta escrita.
      var seen = {};
      complete.forEach(function (t, idx) {
        var k = fold(t);
        if (seen[k]) { box.appendChild(chip(t + ' · repetida', 'border-red-300 bg-red-50 text-red-800')); return; }
        seen[k] = true;
        var hit = tagByKey[k];
        if (hit && hit.n === t.toLowerCase()) {
          box.appendChild(chip(hit.n + ' · ' + hit.b, 'border-gray-300 bg-gray-50 text-gray-700'));
        } else if (hit) {
          box.appendChild(chip(t + ' → ' + hit.n, 'border-gray-300 bg-gray-50 text-gray-700'));
        } else {
          var c = chip('+ ' + t + ' · nueva', 'border-amber-300 bg-amber-50 text-amber-900');
          var close = tags.filter(function (x) { return lev(x.f, k, tolerance(k)) <= tolerance(k); })
            .sort(function (a, b) { return b.b - a.b; }).slice(0, 2);
          close.forEach(function (x) {
            c.appendChild(choiceButton('¿' + x.n + '?', function () {
              var list = tokens(); list[idx] = x.n; setTokens(list, false);
            }));
          });
          box.appendChild(c);
        }
      });
      var n = Object.keys(seen).length;
      if (n) box.appendChild(el('span', 'ml-1 text-xs ' + (n > 5 ? 'text-red-600 font-semibold' : 'text-gray-500'), n + '/5'));

      // Sugerencias para la palabra que se está escribiendo (o las más
      // usadas si el campo está vacío o acaba en coma).
      if (complete.length >= 5 && current === '') return;
      var used = {};
      done.forEach(function (t) { used[fold(t)] = true; });
      var q = fold(current);
      var list = popular.filter(function (t) {
        if (used[t.f]) return false;
        if (!q) return true;
        return t.f.indexOf(q) >= 0 || (q.length >= 4 && lev(t.f.slice(0, q.length), q, 1) <= 1);
      }).sort(function (a, b) {
        if (q) {
          var pa = a.f.indexOf(q) === 0 ? 0 : 1, pb = b.f.indexOf(q) === 0 ? 0 : 1;
          if (pa !== pb) return pa - pb;
        }
        return b.b - a.b;
      }).slice(0, q ? 8 : 12);
      if (!list.length || (list.length === 1 && list[0].f === q)) return;
      sugg.appendChild(el('span', 'text-xs text-gray-500', q ? 'Existentes:' : 'Más usadas:'));
      list.forEach(function (t) {
        sugg.appendChild(choiceButton(t.n + ' · ' + t.b, function () {
          var l = done.slice(); l.push(t.n); setTokens(l, true);
        }));
      });
    }

    input.addEventListener('input', debounce(update, 100));
    input.addEventListener('focus', update);
    update();
  })();

  // Para el autollenado por ISBN: que los avisos se recalculen.
  window.bookFormRefresh = function () {
    ['author_last_name', 'author_name', 'author2_last_name', 'author2_name', 'publisher_name', 'tags'].forEach(function (id) {
      var e = document.getElementById(id);
      if (e) e.dispatchEvent(new Event('input', { bubbles: true }));
    });
  };
})();
