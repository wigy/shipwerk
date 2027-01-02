// Keeps the page up to date. While the tab is visible it asks for the change
// token every few seconds; when it differs from the one the page was made
// with (<body data-changes>), <main data-live> is fetched again from the
// page's own address and only what differs is replaced, so scroll position,
// open details and listeners stay. Pages without data-live refresh only the
// project sidebar (data-nav-url).
//
// A form or autosaved field is replaced as a whole, and never while someone
// is using it: while it has focus or unsaved input (guarded). It then keeps
// the version it was made with, so the server refuses it if it is stale.
(() => {
  const INTERVAL = 3000;
  const ATOMIC = "form, [data-autosave-url]";
  const main = document.querySelector("main[data-live]");
  const nav = document.querySelector("[data-nav-url]");
  let token = document.body.dataset.changes;
  if (!token || (!main && !nav)) return;

  const isElement = (n) => n.nodeType === Node.ELEMENT_NODE;
  const controls = (el) => (el.tagName === "FORM" ? [...el.elements] : [el]);

  function dirty(c) {
    if (c.tagName === "SELECT") {
      const options = [...c.options];
      const preset = options.some((o) => o.defaultSelected);
      return options.some((o, i) => o.selected !== (preset ? o.defaultSelected : !c.multiple && i === 0));
    }
    if (c.type === "checkbox" || c.type === "radio") return c.checked !== c.defaultChecked;
    if (c.type === "hidden") return false;
    return (c.tagName === "INPUT" || c.tagName === "TEXTAREA") && c.value !== c.defaultValue;
  }
  const guarded = (el) => {
    const active = document.activeElement;
    return (el.contains(active) && active.matches("input, textarea, select")) || controls(el).some(dirty);
  };
  const atomics = (n) => (isElement(n) ? [...(n.matches(ATOMIC) ? [n] : []), ...n.querySelectorAll(ATOMIC)] : []);

  // key identifies an element among its siblings across refreshes; null if
  // nothing does.
  function key(n) {
    if (!isElement(n)) return null;
    if (n.tagName === "FORM") {
      const names = [...n.elements].filter((c) => c.type !== "hidden" && c.tagName !== "BUTTON").map((c) => c.name);
      return ["form", n.getAttribute("action"), n.dataset.autosaveUrl, ...names].join(" ");
    }
    if (n.dataset.autosaveUrl) return "autosave " + n.dataset.autosaveUrl;
    return n.id ? "#" + n.id : null;
  }

  // Whether the server sent each <details> open; where it differs now, a
  // person opened or closed it.
  const sentOpen = new WeakMap();
  const allDetails = (n) => (isElement(n) ? [...(n.matches("details") ? [n] : []), ...n.querySelectorAll("details")] : []);
  const noteSent = (root) => allDetails(root).forEach((d) => { if (!sentOpen.has(d)) sentOpen.set(d, d.open); });
  const toggled = (n) => allDetails(n).filter((d) => sentOpen.has(d) && d.open !== sentOpen.get(d));
  const summary = (d) => d.querySelector("summary")?.textContent.trim() ?? "";

  // same tells whether the server sent o and n alike, whatever a person has
  // opened or closed in o since.
  function same(o, n) {
    if (!toggled(o).length) return o.isEqualNode(n);
    const copy = o.cloneNode(true);
    const now = allDetails(o);
    allDetails(copy).forEach((d, i) => { d.toggleAttribute("open", sentOpen.get(now[i]) ?? now[i].open); });
    return copy.isEqualNode(n);
  }

  // pair finds for each new child the old one it continues, or undefined.
  function pair(olds, news) {
    const free = new Set(olds);
    const pairs = new Map();
    const match = (fits) => {
      for (const n of news) {
        if (pairs.has(n)) continue;
        for (const o of free) {
          if (o.nodeName === n.nodeName && fits(o, n)) { pairs.set(n, o); free.delete(o); break; }
        }
      }
    };
    const keys = new Map([...olds, ...news].map((n) => [n, key(n)]));
    match((o, n) => keys.get(n) !== null && keys.get(o) === keys.get(n));
    // What holds a form in use continues as what holds that form now.
    const inUse = new Map(olds.map((o) => [o, atomics(o).filter(guarded).map(key)]));
    if ([...inUse.values()].some((k) => k.length)) {
      match((o, n) => keys.get(o) === keys.get(n) && inUse.get(o).length > 0 &&
        atomics(n).some((a) => inUse.get(o).includes(key(a))));
    }
    match(same);
    // What holds something a person opened or closed, when it has changed too
    // (sections may come and go above it).
    const opened = new Map(olds.map((o) => [o, toggled(o).map(summary)]));
    if ([...opened.values()].some((t) => t.length)) {
      match((o, n) => keys.get(o) === keys.get(n) && opened.get(o).length > 0 &&
        allDetails(n).some((d) => opened.get(o).includes(summary(d))));
    }
    match((o, n) => keys.get(o) === null && keys.get(n) === null);
    return { pairs, free };
  }

  noteSent(document.body);

  // What was left as it was because someone was using it. Once they are done
  // the page refreshes again, changed or not.
  let skipped = [];

  // A card in use may have moved, e.g. a question to the answered ones. It
  // stays where it is for now, so the new page's copy of it is left out.
  function dropMoved(old, now) {
    const path = (el, root) => {
      const names = [];
      for (; el && el !== root; el = el.parentElement) names.push(el.nodeName);
      return names.join(" ");
    };
    for (const a of atomics(old).filter(guarded)) {
      const card = a.parentElement.closest("[id]");
      if (!card || !old.contains(card) || card === old) continue;
      const copy = now.querySelector("#" + CSS.escape(card.id));
      if (copy && path(copy, now) !== path(card, old)) copy.remove();
    }
  }

  function update(old, now) {
    if (old.isEqualNode(now)) return;
    if (!isElement(old)) { old.nodeValue = now.nodeValue; return; }
    if (old.matches(ATOMIC)) {
      if (guarded(old)) skipped.push(old);
      else old.replaceWith(document.importNode(now, true));
      return;
    }
    // "Save failed" and the like stay with the input they are about.
    if (old.id) {
      const src = document.querySelector(`[data-status="${CSS.escape(old.id)}"]`);
      if (src && guarded(src)) return;
    }
    if (old.tagName === "DETAILS") sentOpen.set(old, now.open);
    for (const a of [...old.attributes]) {
      if (!now.hasAttribute(a.name) && !(old.tagName === "DETAILS" && a.name === "open")) old.removeAttribute(a.name);
    }
    for (const a of now.attributes) {
      if (old.getAttribute(a.name) !== a.value && !(old.tagName === "DETAILS" && a.name === "open")) old.setAttribute(a.name, a.value);
    }
    const news = [...now.childNodes];
    const { pairs, free } = pair([...old.childNodes], news);
    const kept = new Set(); // gone from the page, but someone is typing there
    for (const o of free) {
      const using = atomics(o).filter(guarded);
      if (using.length) { kept.add(o); skipped.push(...using); } else o.remove();
    }
    let at = old.firstChild;
    for (const n of news) {
      while (at && kept.has(at)) at = at.nextSibling;
      const o = pairs.get(n);
      if (!o) {
        old.insertBefore(document.importNode(n, true), at);
      } else {
        if (o === at) at = at.nextSibling;
        else old.insertBefore(o, at);
        update(o, n);
      }
    }
  }

  const note = document.createElement("p");
  note.className = "stale-note live-note";
  note.setAttribute("role", "status");
  note.hidden = true;
  note.textContent = "Could not refresh; this page may be out of date.";
  document.body.append(note);

  // A refresh that was under way when someone edited or submitted something
  // is dropped: it may show the state from before.
  let edits = 0;
  let submitting = false;
  for (const type of ["input", "change", "autosaved"]) document.addEventListener(type, () => { edits++; });
  document.addEventListener("submit", (e) => { if (!e.defaultPrevented) submitting = true; });
  window.addEventListener("pageshow", () => { submitting = false; });

  async function load(url) {
    const res = await fetch(url, { cache: "no-store" });
    // A redirect leads elsewhere, e.g. to the sign-in page.
    if (!res.ok || res.redirected) throw new Error(res.status);
    return res.text();
  }

  // The styles and scripts a page was made with; a new version of Shipwerk
  // has others.
  const assets = (doc) => [...doc.querySelectorAll('link[rel="stylesheet"], script[src]')]
    .map((el) => el.getAttribute("href") || el.getAttribute("src")).join(" ");

  // The question in an open dialog is about a form on the page as it is.
  const asking = () => !!document.querySelector("dialog[open]");

  let busy = false;
  async function refresh() {
    if (busy || submitting || asking() || document.hidden) return;
    busy = true;
    try {
      const latest = await load("/changes");
      if (latest !== token || skipped.some((el) => !guarded(el))) {
        const before = edits;
        const url = main ? location.pathname + location.search : nav.dataset.navUrl;
        const doc = new DOMParser().parseFromString(await load(url), "text/html");
        if (submitting || asking() || edits !== before) return;
        const newMain = doc.querySelector("main[data-live]");
        const newNav = doc.querySelector("[data-nav-url]");
        if (main && !newMain) throw new Error("not the same page");
        // New content needs its own styles: load the page afresh, once nobody
        // is using a form on it.
        if (main && assets(doc) !== assets(document)) {
          if (!atomics(main).some(guarded)) location.reload();
          return;
        }
        skipped = [];
        if (main) { dropMoved(main, newMain); update(main, newMain); document.title = doc.title; }
        if (nav && newNav) update(nav, newNav);
        noteSent(document.body);
        token = latest;
        document.dispatchEvent(new CustomEvent("refreshed"));
      }
      note.hidden = true;
    } catch {
      note.hidden = false;
    } finally {
      busy = false;
    }
  }
  setInterval(refresh, INTERVAL);
  document.addEventListener("visibilitychange", refresh);
})();
