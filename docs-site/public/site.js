// Search opens with the header box or Cmd/Ctrl-K; copy buttons copy their code block.
(() => {
  const dialog = document.querySelector("dialog.search-dialog");
  let ui = null;
  const open = () => {
    if (!dialog) return;
    if (!ui && window.PagefindUI) ui = new window.PagefindUI({ element: "#search", showSubResults: true, resetStyles: false });
    dialog.showModal();
    setTimeout(() => dialog.querySelector("input")?.focus(), 30);
  };
  document.querySelectorAll("[data-open-search]").forEach((b) => b.addEventListener("click", open));
  document.addEventListener("keydown", (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") { e.preventDefault(); open(); }
  });
  document.querySelectorAll("[data-toggle-nav]").forEach((b) => b.addEventListener("click", () => {
    const open = document.body.classList.toggle("nav-open");
    b.setAttribute("aria-expanded", String(open));
    b.textContent = open ? "Close" : "Menu";
  }));
  dialog?.addEventListener("click", (e) => { if (e.target === dialog) dialog.close(); });
  document.querySelectorAll("pre").forEach((pre) => {
    const host = pre.closest(".codefile")?.querySelector(".codefile-head") ?? null;
    const button = document.createElement("button");
    button.type = "button"; button.className = "copy"; button.textContent = "Copy";
    button.addEventListener("click", async () => {
      const text = (pre.querySelector("code") ?? pre).innerText.replace(/^\$ /gm, "");
      try { await navigator.clipboard.writeText(text); button.textContent = "Copied"; } catch { button.textContent = "Select and copy"; }
      setTimeout(() => (button.textContent = "Copy"), 1600);
    });
    if (host) host.appendChild(button);
    else { pre.style.position = "relative"; button.style.cssText = "position:absolute;top:8px;right:8px"; pre.appendChild(button); }
  });
})();
