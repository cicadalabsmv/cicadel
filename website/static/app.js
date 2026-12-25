(() => {
  const root = document.documentElement;
  const $ = (selector, scope = document) => scope.querySelector(selector);

  // Theme
  $('#theme').addEventListener('click', () => {
    root.classList.toggle('light');
    try { localStorage.setItem('cicadel-theme', root.classList.contains('light') ? 'light' : 'dark'); } catch {}
  });

  // Tabs
  for (const list of document.querySelectorAll('[role="tablist"]')) {
    const tabs = [...list.querySelectorAll('[role="tab"]')];
    const activate = (next, focus = false) => {
      for (const tab of tabs) {
        const selected = tab === next;
        tab.setAttribute('aria-selected', String(selected));
        tab.setAttribute('tabindex', selected ? '0' : '-1');
        const panel = document.getElementById(tab.getAttribute('aria-controls'));
        if (panel) panel.hidden = !selected;
      }
      if (focus) next.focus();
    };
    activate(tabs.find(tab => tab.getAttribute('aria-selected') === 'true') || tabs[0]);
    for (const [index, tab] of tabs.entries()) {
      tab.addEventListener('click', () => activate(tab));
      tab.addEventListener('keydown', e => {
        let target;
        if (e.key === 'ArrowRight') target = tabs[(index + 1) % tabs.length];
        else if (e.key === 'ArrowLeft') target = tabs[(index - 1 + tabs.length) % tabs.length];
        else if (e.key === 'Home') target = tabs[0];
        else if (e.key === 'End') target = tabs[tabs.length - 1];
        if (!target) return;
        e.preventDefault();
        activate(target, true);
      });
    }
  }

  // Copy buttons
  for (const button of document.querySelectorAll('.copy-code')) {
    const label = button.querySelector('span');
    let reset;
    const feedback = message => {
      label.textContent = message;
      $('#copy-status').textContent = message;
    };
    button.addEventListener('click', async () => {
      const code = button.closest('.codeblock').querySelector('pre code');
      clearTimeout(reset);
      button.classList.remove('is-copied');
      try {
        await navigator.clipboard.writeText(code.textContent.replace(/\n$/, ''));
        feedback('Copied');
        button.classList.add('is-copied');
      } catch { feedback('Select to copy'); }
      reset = setTimeout(() => { label.textContent = 'Copy'; $('#copy-status').textContent = ''; button.classList.remove('is-copied'); }, 1600);
    });
  }

  // Overview navigation is always a drawer. Guides dock it on desktop.
  const sidebar = $('#sidebar');
  const scrim = $('#scrim');
  const toggle = $('#menu-toggle');
  const close = $('#menu-close');
  const narrow = matchMedia('(max-width: 900px)');
  const background = [$('.topbar'), $('#main'), $('.site-footer'), $('.skip')];
  const setMenu = open => {
    sidebar.classList.toggle('is-open', open);
    root.classList.toggle('menu-open', open);
    for (const element of background) element.inert = open;
    scrim.hidden = !open;
    toggle.setAttribute('aria-expanded', String(open));
    if (open) close.focus();
    else toggle.focus();
  };
  const layout = () => {
    const drawer = narrow.matches || document.body.classList.contains('is-home');
    if (!drawer && sidebar.classList.contains('is-open')) {
      setMenu(false);
      $('.sidebar-home').focus();
    }
    root.classList.toggle('has-drawer', drawer);
  };
  layout();
  narrow.addEventListener('change', layout);
  toggle.addEventListener('click', () => setMenu(true));
  close.addEventListener('click', () => setMenu(false));
  scrim.addEventListener('click', () => setMenu(false));
  sidebar.addEventListener('click', e => {
    if (sidebar.classList.contains('is-open') && e.target.closest('a')) setMenu(false);
  });
  sidebar.addEventListener('keydown', e => {
    if (e.key !== 'Tab' || !sidebar.classList.contains('is-open')) return;
    const links = sidebar.querySelectorAll('.sidebar-foot a');
    const last = links[links.length - 1];
    if (e.shiftKey && document.activeElement === close) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      close.focus();
    }
  });
  const current = $('.sidebar a[aria-current="page"]');
  if (current && !narrow.matches) current.scrollIntoView({ block: 'center' });

  // Version switcher keeps you on the same guide when it exists there.
  const version = $('#version');
  version.addEventListener('change', () => {
    location.href = version.selectedOptions?.[0]?.dataset?.url || `/en/${encodeURIComponent(version.value)}/`;
  });

  // "On this page" highlights the section you are reading.
  const tocLinks = [...document.querySelectorAll('.toc nav a')];
  if (tocLinks.length) {
    const targets = tocLinks.map(link => document.getElementById(decodeURIComponent(link.hash.slice(1)))).filter(Boolean);
    const activate = () => {
      let active = targets[0];
      for (const target of targets) if (target.getBoundingClientRect().top < 140) active = target;
      for (const link of tocLinks) link.classList.toggle('is-active', link.hash.slice(1) === active?.id);
    };
    addEventListener('scroll', activate, { passive: true });
    activate();
  }

  // Search
  const dialog = $('#search-dialog');
  const input = $('#search-input');
  const results = $('#search-results');
  const status = $('#search-status');
  let index;
  let pending;
  let selected = -1;
  const escape = text => text.replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);
  const highlight = (text, terms) => {
    let html = escape(text);
    for (const term of terms) {
      if (term.length < 2) continue;
      html = html.replace(new RegExp(`(${escape(term).replace(/[.*+?^${}()|[\]\\]/g, '\\$&')})`, 'gi'), '<mark>$1</mark>');
    }
    return html;
  };
  const excerpt = (text, terms) => {
    const lower = text.toLowerCase();
    const at = Math.max(0, Math.min(...terms.map(t => { const i = lower.indexOf(t); return i < 0 ? Infinity : i; })) - 50);
    return (at > 0 ? '…' : '') + text.slice(Number.isFinite(at) ? at : 0, (Number.isFinite(at) ? at : 0) + 170).trim() + '…';
  };
  const select = i => {
    const links = [...results.querySelectorAll('a')];
    if (!links.length) return;
    selected = (i + links.length) % links.length;
    links.forEach((link, n) => link.setAttribute('aria-selected', String(n === selected)));
    links[selected].scrollIntoView({ block: 'nearest' });
  };
  async function search() {
    const query = input.value.trim().toLowerCase();
    results.replaceChildren();
    selected = -1;
    if (!query) { status.textContent = 'Type to search this version.'; return; }
    status.textContent = 'Searching…';
    try {
      pending ??= fetch('/index.json').then(r => { if (!r.ok) throw new Error('Search unavailable'); return r.json(); }).catch(e => { pending = null; throw e; });
      index ??= await pending;
      if (input.value.trim().toLowerCase() !== query) return;
      const terms = query.split(/\s+/);
      const score = page => (page.title.toLowerCase().includes(query) ? 10 : 0) + terms.filter(t => page.title.toLowerCase().includes(t)).length * 3;
      const matches = index
        .filter(p => p.version === version.value && terms.every(t => `${p.title} ${p.text}`.toLowerCase().includes(t)))
        .sort((a, b) => score(b) - score(a))
        .slice(0, 20);
      status.textContent = matches.length ? `${matches.length} result${matches.length === 1 ? '' : 's'}` : 'No results. Try another term.';
      for (const page of matches) {
        const item = document.createElement('li');
        const link = document.createElement('a');
        link.href = page.url;
        link.innerHTML = `<b>${highlight(page.title, terms)}</b><small>${highlight(excerpt(page.text, terms), terms)}</small>`;
        item.append(link);
        results.append(item);
      }
      if (matches.length) select(0);
    } catch { status.textContent = 'Search could not load. Try again or use the navigation.'; }
  }
  const open = () => {
    if (sidebar.classList.contains('is-open')) setMenu(false);
    if (!dialog.open) dialog.showModal();
    input.focus();
    input.select();
  };
  $('#search-open').addEventListener('click', open);
  $('#search-close').addEventListener('click', () => dialog.close());
  dialog.addEventListener('click', e => { if (e.target === dialog) dialog.close(); });
  input.addEventListener('input', search);
  input.addEventListener('keydown', e => {
    if (e.key === 'ArrowDown') { e.preventDefault(); select(selected + 1); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); select(selected - 1); }
    else if (e.key === 'Enter') { const link = results.querySelectorAll('a')[selected]; if (link) location.href = link.href; }
  });
  document.addEventListener('keydown', e => {
    const typing = /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName);
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); open(); }
    else if (e.key === '/' && !typing) { e.preventDefault(); open(); }
    else if (e.key === 'Escape' && sidebar.classList.contains('is-open')) setMenu(false);
  });
})();
