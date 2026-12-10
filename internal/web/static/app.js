// Live Markdown preview (rendered server-side) and Ctrl/Cmd+S to save.
(() => {
  const src = document.getElementById("body_md");
  const out = document.getElementById("preview");
  if (!src || !out) return;
  let timer, seq = 0;
  src.addEventListener("input", () => {
    clearTimeout(timer);
    timer = setTimeout(async () => {
      const mine = ++seq;
      const res = await fetch("/preview", { method: "POST", body: src.value });
      if (res.ok && mine === seq) out.innerHTML = await res.text();
    }, 250);
  });
  document.addEventListener("keydown", (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key === "s") {
      e.preventDefault();
      src.form.requestSubmit();
    }
  });
})();
