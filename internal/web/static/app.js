// Autosave: after a short pause in typing, the Markdown is PUT to the server,
// which stores it and returns the rendered preview. Saves are serialized so an
// older one can never overwrite a newer one. Ctrl/Cmd+S saves immediately.
(() => {
  const editor = document.querySelector(".editor[data-save-url]");
  if (!editor) return;
  const url = editor.dataset.saveUrl;
  const src = document.getElementById("body_md");
  const out = document.getElementById("preview");
  const status = document.getElementById("save-status");

  let saved = src.value; // last content the server has
  let inFlight = false;
  let timer;

  const show = (text, cls) => { status.textContent = text; status.className = cls; };

  async function save() {
    clearTimeout(timer);
    if (inFlight || src.value === saved) return;
    inFlight = true;
    const body = src.value;
    show("Saving…", "muted");
    try {
      const res = await fetch(url, { method: "PUT", body });
      if (!res.ok) throw new Error(res.status);
      out.innerHTML = await res.text();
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
  document.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === "s") { e.preventDefault(); save(); }
  });
  // Flush on leaving the page; keepalive lets the request outlive it.
  window.addEventListener("pagehide", () => {
    if (src.value !== saved) fetch(url, { method: "PUT", body: src.value, keepalive: true });
  });
})();
