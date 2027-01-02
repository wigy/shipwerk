// Autosave for any element with data-autosave-url: a <textarea> (its text is
// PUT as the raw body) or a <form> (its fields are PUT form-encoded). The PUT
// happens after a short pause in typing. Saves are serialized so an older one
// can never overwrite a newer one. Optional attributes:
//   data-preview="id"  element whose HTML is replaced by the response body
//   data-status="id"   element showing Unsaved / Saving… / Saved
// Ctrl/Cmd+S saves immediately.
(() => {
  // Makes the current values the defaults, so that live.js sees no unsaved
  // input in them.
  function setDefaults(src) {
    for (const c of src.tagName === "FORM" ? src.elements : [src]) {
      if (c.tagName === "SELECT") for (const o of c.options) o.defaultSelected = o.selected;
      else if (c.type === "checkbox" || c.type === "radio") c.defaultChecked = c.checked;
      else if (c.tagName === "INPUT" || c.tagName === "TEXTAREA") c.defaultValue = c.value;
    }
  }

  const bound = new WeakSet();
  function autosave(src) {
    if (bound.has(src)) return;
    bound.add(src);
    const url = src.dataset.autosaveUrl;
    const isForm = src.tagName === "FORM";
    const read = () => (isForm ? new URLSearchParams(new FormData(src)).toString() : src.value);
    const headers = isForm ? { "Content-Type": "application/x-www-form-urlencoded" } : {};
    const out = src.dataset.preview && document.getElementById(src.dataset.preview);
    let saved = read(); // last content the server has
    let inFlight = false;
    let timer;

    const show = (text, cls) => {
      // Looked up each time: a page refresh may have replaced it.
      const status = src.dataset.status && document.getElementById(src.dataset.status);
      if (status) { status.textContent = text; status.className = cls; }
    };

    async function save() {
      clearTimeout(timer);
      if (inFlight || read() === saved) return;
      inFlight = true;
      const body = read();
      show("Saving…", "muted");
      try {
        const res = await fetch(url, { method: "PUT", body, headers });
        if (res.status >= 400 && res.status < 500) {
          // Rejected input: show why, and wait for the next edit.
          inFlight = false;
          show((await res.text()).trim() || "Not saved", "err");
          return;
        }
        if (!res.ok) throw new Error(res.status);
        if (out) out.innerHTML = await res.text();
        saved = body;
        if (read() === body) setDefaults(src);
        show("Saved", "ok");
        src.dispatchEvent(new CustomEvent("autosaved", { bubbles: true }));
      } catch {
        inFlight = false;
        show("Save failed – will retry", "err");
        timer = setTimeout(save, 3000);
        return;
      }
      inFlight = false;
      if (read() !== saved) schedule(); // typed while saving
    }

    function schedule() {
      clearTimeout(timer);
      timer = setTimeout(save, 500);
    }

    const changed = () => { if (read() !== saved) { show("Unsaved", "muted"); schedule(); } };
    src.addEventListener("input", changed);
    src.addEventListener("change", changed);
    src.addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key === "s") { e.preventDefault(); save(); }
    });
    // Flush on leaving the page; keepalive lets the request outlive it.
    window.addEventListener("pagehide", () => {
      const body = read();
      if (body !== saved) fetch(url, { method: "PUT", body, headers, keepalive: true });
    });
  }
  const bindAutosave = () =>
    document.querySelectorAll("textarea[data-autosave-url], form[data-autosave-url]").forEach(autosave);
  bindAutosave();

  // "Use this" puts an agent's suggested answer in the answer box, which saves it.
  document.addEventListener("click", (e) => {
    const p = e.target.closest("[data-suggestion] button")?.closest("[data-suggestion]");
    if (!p) return;
    const box = p.parentElement.querySelector("textarea");
    box.value = p.querySelector(".suggestion-text").textContent;
    box.dispatchEvent(new Event("input", { bubbles: true }));
    box.focus();
  });

  // While an agent run is in progress, poll and reload when it ends.
  // Whether a confirmation dialog is open: the page then stays as it is.
  const asking = () => !!document.querySelector("dialog[open]");

  const poll = document.querySelector("[data-poll-url]");
  if (poll) {
    const tick = async () => {
      try {
        const res = await fetch(poll.dataset.pollUrl);
        if (!asking() && res.ok && !(await res.json()).running) return location.reload();
      } catch {}
      setTimeout(tick, 2000);
    };
    setTimeout(tick, 2000);
  }

  // Forms and buttons with data-confirm ask first, in a dialog: what comes
  // after the question mark explains the question, and the button that goes on
  // is named as the one pressed, or by data-confirm-label. It is red when that
  // one is, or with data-confirm-danger. Confirming adds confirm=1, so the
  // server skips its own confirmation page (shown when JavaScript is off).
  // The page isn't refreshed while the dialog is open (live.js).
  const dialog = document.createElement("dialog");
  dialog.className = "confirm";
  dialog.setAttribute("aria-labelledby", "confirm-title");
  dialog.setAttribute("aria-describedby", "confirm-text");
  dialog.innerHTML = `<h2 id="confirm-title"></h2><p id="confirm-text"></p>
    <div class="actions"><button type="button" class="secondary">Go back</button><button type="button"></button></div>`;
  document.body.append(dialog);
  const [back, go] = dialog.querySelectorAll("button");
  let confirmed = null; // the form being sent after its question was confirmed
  let onGo = null;
  back.addEventListener("click", () => dialog.close());
  go.addEventListener("click", () => { const send = onGo; dialog.close(); send?.(); });
  // A click that both starts and ends outside the box closes it.
  let pressed = false;
  const outside = (e) => {
    const r = dialog.getBoundingClientRect();
    return e.target === dialog && (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom);
  };
  dialog.addEventListener("pointerdown", (e) => { pressed = outside(e); });
  dialog.addEventListener("click", (e) => { if (pressed && outside(e)) dialog.close(); });

  function ask(question, f, submitter) {
    const [, title, text] = question.match(/^(.*?\?)\s+(.*)$/s) ?? [null, question, ""];
    const from = submitter ?? f.querySelector("button[type=submit], button:not([type])");
    const set = (name) => submitter?.dataset[name] ?? f.dataset[name];
    const danger = set("confirmDanger") !== undefined || f.matches(".danger") || !!from?.matches(".danger, .reject");
    dialog.querySelector("h2").textContent = title;
    dialog.querySelector("p").textContent = text;
    dialog.querySelector("p").hidden = !text;
    go.textContent = set("confirmLabel") || from?.textContent.trim() || "Continue";
    go.className = danger ? "reject" : "";
    onGo = () => {
      confirmed = f;
      try { f.requestSubmit(submitter); } finally { confirmed = null; }
    };
    dialog.showModal();
    (danger ? back : go).focus();
  }

  document.addEventListener("submit", (e) => {
    const f = e.target;
    if (!(f instanceof HTMLFormElement)) return;
    const question = e.submitter?.dataset.confirm || f.dataset.confirm;
    if (!question) return;
    if (confirmed !== f) { e.preventDefault(); ask(question, f, e.submitter); return; }
    if (!f.elements.confirm) {
      const c = document.createElement("input");
      Object.assign(c, { type: "hidden", name: "confirm", value: "1" });
      f.append(c);
    }
  });

  // A form being submitted dims the button that sent it until the next
  // page arrives, and refuses a second submit meanwhile. A class, not
  // disabled: a disabled button would drop its name=value from the post.
  // On window, so it runs after the handlers above (data-confirm) and
  // sees whether one cancelled the submit.
  window.addEventListener("submit", (e) => {
    const f = e.target;
    if (!(f instanceof HTMLFormElement) || f.dataset.autosaveUrl) return;
    if (f.classList.contains("submitting")) { e.preventDefault(); return; }
    if (e.defaultPrevented) return;
    f.classList.add("submitting");
    const b = e.submitter || f.querySelector("button[type=submit], button:not([type])");
    if (b) b.classList.add("busy");
  });
  // Back/forward may show the page from cache as it was left.
  window.addEventListener("pageshow", () => {
    document.querySelectorAll("form.submitting").forEach((f) => f.classList.remove("submitting"));
    document.querySelectorAll("button.busy").forEach((b) => b.classList.remove("busy"));
  });

  // Live regions: replace the element's HTML with data-live-url every 5 s
  // while the tab is visible. Skipped while focus is inside it (keyboard
  // users keep their place) or a form in it is being submitted. A failed
  // refresh keeps the old content, marked as out of date.
  document.querySelectorAll("[data-live-url]").forEach((el) => {
    const busy = () => asking() || el.querySelector("form.submitting") || el.contains(document.activeElement);
    const note = document.createElement("p");
    note.className = "stale-note";
    note.hidden = true;
    note.textContent = "Could not refresh; this may be out of date.";
    el.before(note);
    const refresh = async () => {
      if (document.hidden || busy()) return;
      try {
        const res = await fetch(el.dataset.liveUrl, { headers: { Accept: "text/html" } });
        if (!res.ok) throw new Error(res.status);
        const html = await res.text();
        if (busy()) return;
        el.innerHTML = html;
        el.classList.remove("stale");
        note.hidden = true;
      } catch {
        el.classList.add("stale");
        note.hidden = false;
      }
    };
    setInterval(refresh, 5000);
    document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
  });

  // Recolor a diagram box when its module status is saved.
  document.addEventListener("autosaved", (e) => {
    const f = e.target;
    if (!f.matches("form.module-status")) return;
    const box = document.querySelector(`.box[data-key="${CSS.escape(f.dataset.key)}"]`);
    if (!box) return;
    [...box.classList].filter((c) => c.startsWith("status-")).forEach((c) => box.classList.remove(c));
    box.classList.add("status-" + f.elements.status.value);
  });

  // Checkpoint cards reflect their mode (color, warning) as soon as it changes.
  document.querySelectorAll("form.cp-mode").forEach((f) =>
    f.addEventListener("change", () => {
      const card = f.closest(".checkpoint");
      const mode = f.elements.mode.value;
      card.dataset.mode = mode === "inherit" ? card.dataset.global : mode;
      if (card.dataset.warnOn) card.dataset.warn = card.dataset.warnOn.split(" ").includes(card.dataset.mode) ? "on" : "";
    }));

  // Highlight the diagram box whose details are open (#m-<key>).
  const mark = () => {
    document.querySelectorAll(".box.selected").forEach((b) => b.classList.remove("selected"));
    const key = location.hash.startsWith("#m-") ? location.hash.slice(3) : "";
    if (key) document.querySelector(`.box[data-key="${CSS.escape(key)}"]`)?.classList.add("selected");
  };
  window.addEventListener("hashchange", mark);
  mark();

  // live.js has replaced parts of the page.
  document.addEventListener("refreshed", () => { bindAutosave(); mark(); });
})();

// A log that grows shows its end, until someone scrolls up in it.
(() => {
  const left = new WeakSet();
  const follow = () => document.querySelectorAll("pre[data-follow]").forEach((el) => {
    if (!left.has(el)) el.scrollTop = el.scrollHeight;
  });
  document.addEventListener("scroll", (e) => {
    const el = e.target;
    if (!(el instanceof Element) || !el.matches("pre[data-follow]")) return;
    if (el.scrollHeight - el.scrollTop - el.clientHeight < 20) left.delete(el);
    else left.add(el);
  }, true);
  document.addEventListener("refreshed", follow);
  follow();
})();

// Deployment forms: show the fields of the chosen kind of server, and
// submit only those (two kinds have a directory field).
document.querySelectorAll("form.deploy-form").forEach((form) => {
  const section = form.closest("[data-kind]");
  const apply = () => {
    const kind = form.querySelector("input[name=kind]:checked")?.value || "ssh";
    if (section) section.dataset.kind = kind;
    // Choosing no server removes the one there is: saving asks first.
    const save = form.querySelector("[data-confirm-none]");
    if (save && kind === "none") save.dataset.confirm = save.dataset.confirmNone;
    else if (save) delete save.dataset.confirm;
    form.querySelectorAll(".only-ssh input, .only-local input, .only-runner input").forEach((input) => {
      input.disabled = !input.closest(".only-" + kind);
    });
  };
  form.querySelectorAll("input[name=kind]").forEach((r) => r.addEventListener("change", apply));
  apply();
});

// Endless animations (boats, agents, job bars) follow the clock: one whose
// element a refresh replaced or moved, or whose page was loaded again, goes
// on where it was instead of jumping to its beginning.
(() => {
  function sync() {
    for (const a of document.getAnimations?.() ?? []) {
      const t = a.effect?.getComputedTiming();
      if (t?.iterations !== Infinity || !(t.duration > 0)) continue;
      const start = -(performance.timeOrigin % t.duration);
      if (a.startTime === null || Math.abs(a.startTime - start) > 1) a.startTime = start;
    }
  }
  sync();
  document.addEventListener("refreshed", sync);
})();
