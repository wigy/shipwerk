// Autosave for any <textarea data-autosave-url>: after a short pause in typing
// the text is PUT to that URL. Saves are serialized so an older one can never
// overwrite a newer one. Optional attributes:
//   data-preview="id"  element whose HTML is replaced by the response body
//   data-status="id"   element showing Unsaved / Saving… / Saved
// Ctrl/Cmd+S saves the focused textarea immediately.
(() => {
  function autosave(src) {
    const url = src.dataset.autosaveUrl;
    const out = src.dataset.preview && document.getElementById(src.dataset.preview);
    const status = src.dataset.status && document.getElementById(src.dataset.status);
    let saved = src.value; // last content the server has
    let inFlight = false;
    let timer;

    const show = (text, cls) => { if (status) { status.textContent = text; status.className = cls; } };

    async function save() {
      clearTimeout(timer);
      if (inFlight || src.value === saved) return;
      inFlight = true;
      const body = src.value;
      show("Saving…", "muted");
      try {
        const res = await fetch(url, { method: "PUT", body });
        if (!res.ok) throw new Error(res.status);
        if (out) out.innerHTML = await res.text();
        saved = body;
        show("Saved", "ok");
      } catch {
        inFlight = false;
        show("Save failed – will retry", "err");
        timer = setTimeout(save, 3000);
        return;
      }
      inFlight = false;
      if (src.value !== saved) schedule(); // typed while saving
    }

    function schedule() {
      clearTimeout(timer);
      timer = setTimeout(save, 500);
    }

    src.addEventListener("input", () => { show("Unsaved", "muted"); schedule(); });
    src.addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key === "s") { e.preventDefault(); save(); }
    });
    // Flush on leaving the page; keepalive lets the request outlive it.
    window.addEventListener("pagehide", () => {
      if (src.value !== saved) fetch(url, { method: "PUT", body: src.value, keepalive: true });
    });
  }
  document.querySelectorAll("textarea[data-autosave-url]").forEach(autosave);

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

  // Highlight the diagram box whose details are open (#m-<key>).
  const mark = () => {
    document.querySelectorAll(".box.selected").forEach((b) => b.classList.remove("selected"));
    const key = location.hash.startsWith("#m-") ? location.hash.slice(3) : "";
    if (key) document.querySelector(`.box[data-key="${CSS.escape(key)}"]`)?.classList.add("selected");
  };
  window.addEventListener("hashchange", mark);
  mark();
})();
