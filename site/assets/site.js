// Pinion docs: drawer, search, copy buttons, tabs and the table of contents.
(function () {
  'use strict';
  var body = document.body;

  // ---------------------------------------------------------------- drawer
  var menu = document.getElementById('menu');
  var scrim = document.getElementById('scrim');
  function drawer(open) {
    body.classList.toggle('nav-open', open);
    scrim.hidden = !open;
    if (menu) menu.setAttribute('aria-expanded', String(open));
  }
  if (menu) menu.addEventListener('click', function () { drawer(!body.classList.contains('nav-open')); });
  scrim.addEventListener('click', function () { drawer(false); });

  // ---------------------------------------------------------------- copy buttons
  document.querySelectorAll('.doc pre').forEach(function (pre) {
    if (pre.closest('.term')) return;
    var b = document.createElement('button');
    b.type = 'button';
    b.className = 'copy';
    b.textContent = body.dataset.copy;
    b.addEventListener('click', function () {
      var text = pre.querySelector('code') ? pre.querySelector('code').innerText : pre.innerText;
      text = text.replace(/\n$/, '');
      navigator.clipboard.writeText(text).then(function () {
        b.textContent = body.dataset.copied;
        setTimeout(function () { b.textContent = body.dataset.copy; }, 1500);
      });
    });
    pre.appendChild(b);
  });

  // ---------------------------------------------------------------- tabs
  document.querySelectorAll('.tabs').forEach(function (box) {
    var tabs = box.querySelectorAll('[role=tab]');
    tabs.forEach(function (t) {
      t.addEventListener('click', function () {
        tabs.forEach(function (o) {
          var on = o === t;
          o.setAttribute('aria-selected', String(on));
          o.tabIndex = on ? 0 : -1;
          document.getElementById(o.getAttribute('aria-controls')).hidden = !on;
        });
      });
    });
  });

  // ---------------------------------------------------------------- table of contents
  var links = document.querySelectorAll('.toc a');
  if (links.length && 'IntersectionObserver' in window) {
    var byId = {};
    links.forEach(function (a) { byId[decodeURIComponent(a.hash.slice(1))] = a; });
    var visible = {};
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (e) { visible[e.target.id] = e.isIntersecting; });
      var first = null;
      document.querySelectorAll('.doc h2[id], .doc h3[id]').forEach(function (h) {
        if (!first && visible[h.id]) first = h.id;
      });
      if (first) links.forEach(function (a) { a.classList.toggle('active', a === byId[first]); });
    }, { rootMargin: '-64px 0px -55% 0px' });
    document.querySelectorAll('.doc h2[id], .doc h3[id]').forEach(function (h) { io.observe(h); });
  }

  // ---------------------------------------------------------------- search
  var form = document.getElementById('gsearch');
  var q = document.getElementById('gq');
  var box = document.getElementById('results');
  var index = null, loading = null, sel = -1;

  function load() {
    if (index) return Promise.resolve(index);
    if (!loading) loading = fetch(body.dataset.search).then(function (r) { return r.json(); }).then(function (d) { index = d; return d; });
    return loading;
  }
  function esc(s) { return s.replace(/[&<>"]/g, function (c) { return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]; }); }
  function mark(s, terms) {
    var out = esc(s);
    terms.forEach(function (t) {
      if (!t) return;
      var re = new RegExp(t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'gi');
      out = out.replace(re, function (m) { return '<em>' + m + '</em>'; });
    });
    return out;
  }
  function snippet(text, term) {
    var i = text.toLowerCase().indexOf(term);
    if (i < 0) return text.slice(0, 90);
    var s = Math.max(0, i - 30);
    return (s > 0 ? '…' : '') + text.slice(s, s + 100) + '…';
  }
  function search(raw) {
    var terms = raw.toLowerCase().split(/\s+/).filter(Boolean);
    if (!terms.length) { box.hidden = true; return; }
    load().then(function (pages) {
      var hits = [];
      pages.forEach(function (p) {
        var score = 0, ok = true, heading = null;
        terms.forEach(function (t) {
          var s = 0;
          if (p.t.toLowerCase().indexOf(t) >= 0) s += 10;
          (p.h || []).forEach(function (h) { if (h[1].toLowerCase().indexOf(t) >= 0) { s += 4; if (!heading) heading = h; } });
          if (p.x.toLowerCase().indexOf(t) >= 0) s += 1;
          if (!s) ok = false;
          score += s;
        });
        if (ok) hits.push({ p: p, score: score, heading: heading });
      });
      hits.sort(function (a, b) { return b.score - a.score; });
      hits = hits.slice(0, 10);
      sel = -1;
      if (!hits.length) {
        box.innerHTML = '<div class="none">' + esc(body.dataset.noresults) + '</div>';
      } else {
        box.innerHTML = hits.map(function (h) {
          var url = h.p.u;
          if (h.heading) url += '#' + encodeURIComponent(h.heading[0]);
          var sub = h.heading ? h.heading[1] : snippet(h.p.x, terms[0]);
          return '<a role="option" href="' + esc(url) + '">' + mark(h.p.t, terms) + '<small>' + esc(h.p.s || '') +
            (h.p.s ? ' · ' : '') + mark(sub, terms) + '</small></a>';
        }).join('');
      }
      box.hidden = false;
    });
  }
  function move(d) {
    var items = box.querySelectorAll('a');
    if (!items.length) return;
    sel = (sel + d + items.length) % items.length;
    items.forEach(function (a, i) { a.classList.toggle('sel', i === sel); });
    items[sel].scrollIntoView({ block: 'nearest' });
  }
  if (q) {
    q.addEventListener('focus', load);
    q.addEventListener('input', function () { search(q.value); });
    q.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown') { e.preventDefault(); move(1); }
      else if (e.key === 'ArrowUp') { e.preventDefault(); move(-1); }
      else if (e.key === 'Escape') { box.hidden = true; q.blur(); }
    });
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var items = box.querySelectorAll('a');
      if (items.length) location.href = items[Math.max(sel, 0)].href;
    });
    document.addEventListener('click', function (e) { if (!form.contains(e.target)) box.hidden = true; });
    document.addEventListener('keydown', function (e) {
      var typing = /INPUT|TEXTAREA|SELECT/.test(document.activeElement.tagName);
      if ((e.key === 'k' && (e.ctrlKey || e.metaKey)) || (e.key === '/' && !typing)) {
        e.preventDefault();
        q.focus();
        q.select();
      }
      if (e.key === 'Escape') drawer(false);
    });
  }
})();
