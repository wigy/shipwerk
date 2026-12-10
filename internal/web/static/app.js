// Autosave for any element with data-autosave-url: a <textarea> (its text is
// PUT as the raw body) or a <form> (its fields are PUT form-encoded). The PUT
// happens after a short pause in typing. Saves are serialized so an older one
// can never overwrite a newer one. Optional attributes:
//   data-preview="id"  element whose HTML is replaced by the response body
//   data-status="id"   element showing Unsaved / Saving… / Saved
// Ctrl/Cmd+S saves immediately.
(() => {
  function autosave(src) {
    const url = src.dataset.autosaveUrl;
    const isForm = src.tagName === "FORM";
    const read = () => (isForm ? new URLSearchParams(new FormData(src)).toString() : src.value);
    const headers = isForm ? { "Content-Type": "application/x-www-form-urlencoded" } : {};
    const out = src.dataset.preview && document.getElementById(src.dataset.preview);
    const status = src.dataset.status && document.getElementById(src.dataset.status);
    let saved = read(); // last content the server has
    let inFlight = false;
    let timer;

    const show = (text, cls) => { if (status) { status.textContent = text; status.className = cls; } };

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
        show("Saved", "ok");
        src.dispatchEvent(new CustomEvent("autosaved"));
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
  document.querySelectorAll("textarea[data-autosave-url], form[data-autosave-url]").forEach(autosave);

  // While an agent run is in progress, poll and reload when it ends.
  const poll = document.querySelector("[data-poll-url]");
  if (poll) {
    const tick = async () => {
      try {
        const res = await fetch(poll.dataset.pollUrl);
        if (res.ok && !(await res.json()).running) return location.reload();
      } catch {}
      setTimeout(tick, 2000);
    };
    setTimeout(tick, 2000);
  }

  // Recolor a diagram box when its module status is saved.
  document.querySelectorAll("form.module-status").forEach((f) =>
    f.addEventListener("autosaved", () => {
      const box = document.querySelector(`.box[data-key="${CSS.escape(f.dataset.key)}"]`);
      if (!box) return;
      [...box.classList].filter((c) => c.startsWith("status-")).forEach((c) => box.classList.remove(c));
      box.classList.add("status-" + f.elements.status.value);
    }));

  // Checkpoint cards reflect their mode (color, warning) as soon as it changes.
  document.querySelectorAll("form.cp-mode").forEach((f) =>
    f.addEventListener("change", () => { f.closest(".checkpoint").dataset.mode = f.elements.mode.value; }));

  // Highlight the diagram box whose details are open (#m-<key>).
  const mark = () => {
    document.querySelectorAll(".box.selected").forEach((b) => b.classList.remove("selected"));
    const key = location.hash.startsWith("#m-") ? location.hash.slice(3) : "";
    if (key) document.querySelector(`.box[data-key="${CSS.escape(key)}"]`)?.classList.add("selected");
  };
  window.addEventListener("hashchange", mark);
  mark();
})();
