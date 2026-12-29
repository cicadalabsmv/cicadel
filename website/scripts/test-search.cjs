// Exercises static/app.js against a minimal DOM: search, keyboard selection,
// code copying, the mobile drawer, theme switching and version navigation.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');

class ClassList {
  constructor() { this.set = new Set(); }
  toggle(k, force) { const on = force ?? !this.set.has(k); on ? this.set.add(k) : this.set.delete(k); return on; }
  add(k) { this.set.add(k); }
  remove(k) { this.set.delete(k); }
  contains(k) { return this.set.has(k); }
}
class Element {
  constructor(tag = 'div') {
    this.tagName = tag.toUpperCase(); this.listeners = {}; this.children = []; this.attributes = {};
    this.value = ''; this.open = false; this.hidden = false; this.classList = new ClassList(); this.textContent = '';
  }
  addEventListener(name, fn) { this.listeners[name] = fn; }
  append(...items) { this.children.push(...items); }
  replaceChildren() { this.children = []; }
  showModal() { this.open = true; }
  close() { this.open = false; }
  focus() { this.focused = true; doc.activeElement = this; }
  select() {}
  scrollIntoView() {}
  setAttribute(k, v) { this.attributes[k] = v; }
  getAttribute(k) { return this.attributes[k]; }
  querySelectorAll(selector) {
    if (selector === '.sidebar-foot a') return [doc.querySelector('.bundle')];
    if (selector === 'a') return this.children.map(c => c.children[0]);
    if (selector === '[role="tab"]') return this.tabs || [];
    return [];
  }
  closest() { return codeblock; }
  querySelector(selector) { return selector === 'span' ? this.label : null; }
}

const elements = new Map();
const doc = new Element('document');
doc.querySelector = key => { if (!elements.has(key)) elements.set(key, new Element(key === '#search-input' ? 'input' : 'div')); return elements.get(key); };
elements.set('.sidebar a[aria-current="page"]', null);
const copyButton = new Element('button');
copyButton.label = new Element('span');
copyButton.label.textContent = 'Copy';
const codeblock = { querySelector: () => ({ textContent: 'go build ./...\ngo test ./...\n' }) };
const panelsById = {};
function makeTabs(prefix, names) {
  const list = new Element('div');
  list.tabs = names.map((name, i) => {
    const tab = new Element('button');
    tab.setAttribute('aria-selected', String(i === 0));
    tab.setAttribute('aria-controls', prefix + name);
    panelsById[prefix + name] = new Element('div');
    return tab;
  });
  return list;
}
const tabList = makeTabs('step-', ['structure', 'resource', 'jobs', 'ui', 'testing']);
doc.querySelectorAll = selector => {
  if (selector === '.copy-code') return [copyButton];
  if (selector === '[role="tablist"]') return [tabList];
  return [];
};
doc.createElement = tag => new Element(tag);
doc.getElementById = id => panelsById[id] || null;
const rootClasses = new ClassList();
doc.documentElement = { classList: rootClasses };

doc.body = new Element('body');
doc.body.classList.add('is-home');
const narrow = new Element();
narrow.matches = false;
let copied;
let clipboardBlocked = false;
let fail = true;
let saved = {};
const timers = [];
const context = {
  navigator: { clipboard: { writeText: async text => { if (clipboardBlocked) throw Error('Denied'); copied = text; } } },
  document: doc,
  matchMedia: () => narrow,
  clearTimeout() {},
  window: { scrollY: 0, scrollTo() {} },
  scrollY: 0,
  addEventListener() {},
  setTimeout: fn => timers.push(fn),
  localStorage: { getItem: k => saved[k] ?? null, setItem: (k, v) => { saved[k] = v; } },
  location: {},
  RegExp,
  fetch: async () => {
    if (fail) throw Error('offline');
    return { ok: true, json: async () => [
      { title: 'Forms', text: 'Typed validation for <b>inputs</b>', url: '/en/dev/forms/', version: 'dev' },
      { title: 'Model forms', text: 'Validation from models', url: '/en/dev/model-forms/', version: 'dev' },
      { title: 'Forms stable', text: 'Typed validation', url: '/en/1.0/forms/', version: '1.0' },
    ] };
  },
};
context.window.scrollTo = () => {};
vm.runInNewContext(`const scrollTo = window.scrollTo; ${fs.readFileSync(path.join(__dirname, '../static/app.js'), 'utf8')}`, context);

(async () => {
  const get = doc.querySelector;

  // Theme toggle persists the choice.
  get('#theme').listeners.click();
  assert.ok(rootClasses.contains('light'));
  assert.equal(saved['cicadel-theme'], 'light');

  // Copying strips the trailing newline and reports failures.
  await copyButton.listeners.click();
  assert.equal(copied, 'go build ./...\ngo test ./...');
  assert.equal(copyButton.label.textContent, 'Copied');
  timers.splice(0).forEach(fn => fn());
  assert.equal(copyButton.label.textContent, 'Copy');
  clipboardBlocked = true;
  await copyButton.listeners.click();
  assert.equal(copyButton.label.textContent, 'Select to copy');

  assert.equal(get('#copy-status').textContent, 'Select to copy');

  // A desktop overview and a narrow guide both use the same drawer.
  assert.ok(rootClasses.contains('has-drawer'));
  get('#menu-toggle').listeners.click();
  assert.ok(get('#sidebar').classList.contains('is-open'));
  assert.equal(get('#scrim').hidden, false);
  assert.equal(get('#menu-toggle').attributes['aria-expanded'], 'true');
  assert.equal(doc.activeElement, get('#menu-close'));
  assert.equal(get('#main').inert, true);
  const tabKey = { key: 'Tab', preventDefault() {} };
  get('#sidebar').listeners.keydown({ ...tabKey, shiftKey: true });
  assert.equal(doc.activeElement, get('.bundle'));
  get('#sidebar').listeners.keydown(tabKey);
  assert.equal(doc.activeElement, get('#menu-close'));
  get('#scrim').listeners.click();
  assert.equal(get('#main').inert, false);
  assert.equal(doc.activeElement, get('#menu-toggle'));
  assert.ok(!get('#sidebar').classList.contains('is-open'));
  get('#menu-toggle').listeners.click();
  doc.listeners.keydown({ key: 'Escape', preventDefault() {} });
  assert.ok(!get('#sidebar').classList.contains('is-open'));

  doc.body.classList.remove('is-home');
  narrow.matches = true;
  narrow.listeners.change();
  get('#menu-toggle').listeners.click();
  narrow.matches = false;
  narrow.listeners.change();
  assert.equal(rootClasses.contains('has-drawer'), false);
  assert.equal(doc.activeElement, get('.sidebar-home'));
  assert.equal(get('#main').inert, false);

  // Search: network failure, retry, version filtering, escaping, ranking.
  get('#version').value = 'dev';
  get('#search-open').listeners.click();
  assert(get('#search-dialog').open && get('#search-input').focused);
  get('#search-input').value = 'validation';
  await get('#search-input').listeners.input();
  assert.match(get('#search-status').textContent, /could not load/);
  fail = false;
  await get('#search-input').listeners.input();
  const results = get('#search-results').children;
  assert.equal(results.length, 2);
  assert.equal(results[0].children[0].href, '/en/dev/forms/');
  assert.ok(!results[0].children[0].innerHTML.includes('<b>inputs'), 'excerpt HTML is escaped');
  assert.match(results[0].children[0].innerHTML, /<mark>validation<\/mark>/i);
  assert.equal(results[0].children[0].attributes['aria-selected'], 'true');

  // Keyboard selection wraps and Enter navigates.
  get('#search-input').listeners.keydown({ key: 'ArrowDown', preventDefault() {} });
  assert.equal(results[1].children[0].attributes['aria-selected'], 'true');
  get('#search-input').listeners.keydown({ key: 'ArrowDown', preventDefault() {} });
  assert.equal(results[0].children[0].attributes['aria-selected'], 'true');
  get('#search-input').listeners.keydown({ key: 'Enter', preventDefault() {} });
  assert.equal(context.location.href, '/en/dev/forms/');

  get('#search-input').value = 'no-such-topic';
  await get('#search-input').listeners.input();
  assert.match(get('#search-status').textContent, /No results/);
  get('#search-close').listeners.click();
  assert.equal(get('#search-dialog').open, false);
  doc.listeners.keydown({ ctrlKey: true, key: 'k', preventDefault() {} });
  assert.equal(get('#search-dialog').open, true);
  get('#search-dialog').close();
  doc.activeElement = null;
  doc.listeners.keydown({ key: '/', preventDefault() {} });
  assert.equal(get('#search-dialog').open, true);

  // Tabs switch panels on click and with Left/Right/Home/End keys.
  function checkSelected(index, list = tabList) {
    list.tabs.forEach((tab, i) => {
      assert.equal(tab.attributes['aria-selected'], String(index === i));
      assert.equal(tab.attributes.tabindex, index === i ? '0' : '-1');
      assert.equal(panelsById[tab.attributes['aria-controls']].hidden, index !== i);
    });
  }
  checkSelected(0);
  tabList.tabs[2].listeners.click();
  checkSelected(2);
  let active = 2;
  for (const [key, index] of [['ArrowRight', 3], ['ArrowRight', 4], ['ArrowRight', 0], ['ArrowLeft', 4], ['Home', 0], ['End', 4]]) {
    tabList.tabs[active].listeners.keydown({ key, preventDefault() {} });
    checkSelected(index);
    assert.equal(doc.activeElement, tabList.tabs[index]);
    active = index;
  }

  // Version navigation keeps the same guide when it exists.
  get('#version').value = '1.0'; get('#version').listeners.change();
  assert.equal(context.location.href, '/en/1.0/');
  get('#version').selectedOptions = [{ dataset: { url: '/en/1.0/intro/ai/' } }];
  get('#version').listeners.change();
  assert.equal(context.location.href, '/en/1.0/intro/ai/');
  console.log('Theme, code copying, drawer focus, showcase tabs, search (escaping, ranking, keyboard), dialog controls and version navigation passed.');
})().catch(e => { console.error(e); process.exitCode = 1; });

// Exercise the illustrated reel without real timers. A late tick must land on
// the correct frame, and switching roles or seeking must pause playback.
function checkReview() {
  const reel = new Element('figure');
  const screens = new Element();
  screens.dataset = {};
  const roles = [new Element('button'), new Element('button')];
  const fields = {};
  for (const name of ['name', 'choice', 'options', 'submit']) {
    fields['.trail-' + name] = Array.from({ length: 3 }, () => new Element());
  }
  for (const options of fields['.trail-options']) options.append(new Element(), new Element(), new Element());
  screens.querySelectorAll = selector => fields[selector];
  reel.querySelector = selector => selector === '.screens' ? screens : null;
  reel.querySelectorAll = selector => selector === '.roles button' ? roles : [];
  const play = new Element('button');
  const slider = new Element('input');
  slider.max = '12';
  slider.style = { setProperty(name, value) { this[name] = value; } };
  Object.defineProperty(slider, 'valueAsNumber', { get() { return Number(this.value); } });
  const nodes = { 'review-play': play, 'review-time': slider, 'review-elapsed': new Element(), 'review-chapter': new Element() };
  let now = 0;
  let tick;
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../static/review.js'), 'utf8'), {
    document: { querySelector: selector => selector === '.reel' ? reel : null, getElementById: id => nodes[id] },
    performance: { now: () => now },
    setInterval(fn) { tick = fn; return 1; },
    clearInterval() { tick = null; },
  });
  assert.ok(reel.classList.contains('ready'));
  assert.equal(slider.valueAsNumber, 0);
  play.listeners.click();
  now = 1000;
  tick();
  assert.equal(screens.dataset.scene, 'type');
  assert.ok(fields['.trail-name'].every(el => el.textContent === 'Alpi'));
  now = 6000;
  tick();
  assert.equal(screens.dataset.scene, 'select');
  assert.equal(slider.style['--progress'], '50%');
  roles[1].listeners.click();
  assert.equal(tick, null);
  assert.equal(roles[1].attributes['aria-pressed'], 'true');
  assert.equal(roles[0].attributes['aria-pressed'], 'false');
  assert.equal(slider.valueAsNumber, 0);
  assert.ok(fields['.trail-choice'].every(el => el.textContent === 'Weekend'));
  play.listeners.click();
  slider.value = '8';
  slider.listeners.input();
  assert.equal(tick, null);
  assert.equal(screens.dataset.scene, 'hover');
  play.listeners.click();
  now = 16000;
  tick();
  assert.equal(tick, null);
  assert.equal(slider.valueAsNumber, 12);
  assert.equal(nodes['review-elapsed'].textContent, '0:12');
  assert.ok(fields['.trail-submit'].every(el => el.textContent === '✓ Saved'));
  play.listeners.click();
  assert.equal(slider.valueAsNumber, 0);
  play.listeners.click();
  assert.equal(tick, null);
  roles[0].listeners.click();
  assert.ok(fields['.trail-submit'].every(el => el.textContent === 'Publish trail'));
  console.log('Review playback, seeking, replay and role changes passed.');
}
checkReview();
