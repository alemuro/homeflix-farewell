/* Comiat · Homeflix — renders the farewell board from /api/farewell */
(() => {
  "use strict";

  const app = document.getElementById("app");
  const summary = document.getElementById("summary");
  const updated = document.getElementById("updated");
  const refreshBtn = document.getElementById("refresh");
  const logoutBtn = document.getElementById("logout");
  const loginOverlay = document.getElementById("loginOverlay");

  const REFRESH_MS = 5 * 60 * 1000; // auto-refresh every 5 min

  function esc(s) {
    const d = document.createElement("div");
    d.textContent = s == null ? "" : String(s);
    return d.innerHTML;
  }

  function showLogin() {
    loginOverlay.classList.remove("hidden");
    app.classList.add("blurred");
  }

  function posterMarkup(item) {
    if (item.poster) {
      return `<img src="${esc(item.poster)}" alt="" loading="lazy" decoding="async">`;
    }
    const initial = (item.title || "?").trim().charAt(0).toUpperCase();
    return `<div class="poster-placeholder">${esc(initial)}</div>`;
  }

  function cardMarkup(item) {
    return `
      <a class="card" href="${esc(item.plexUrl || "#")}" target="_blank" rel="noopener">
        <div class="poster">
          ${posterMarkup(item)}
          <span class="card-hint">Obrir a Plex</span>
        </div>
        <h3 class="card-title">${esc(item.title)}</h3>
        ${item.subtitle ? `<p class="card-meta">${esc(item.subtitle)}</p>` : ""}
      </a>`;
  }

  function groupMarkup(group, gi) {
    const count = group.items.length;
    const noun = count === 1 ? "obra" : "obres";
    return `
      <section class="day" style="--delay:${gi * 0.09}s">
        <div class="day-head">
          <h2 class="day-label">${esc(group.label)}</h2>
          <span class="day-date">${esc(group.dateLabel)}</span>
          <span class="day-count">${count} ${noun}</span>
          <div class="day-rule"></div>
        </div>
        <div class="tracks">${group.items.map(cardMarkup).join("")}</div>
      </section>`;
  }

  function render() {
    const d = state.data;
    if (state.error) {
      app.innerHTML =
        `<p class="state">No he pogut parlar amb Maintainerr.</p>` +
        `<p class="state" style="margin-top:-40px;font-size:14px;font-style:italic;color:var(--ink-faint)">Torna-ho a provar en un moment.</p>`;
      return;
    }
    if (!d) return;
    if (!d.groups || d.groups.length === 0) {
      app.innerHTML =
        `<p class="state">Res a la llista, de moment.</p>` +
        `<p class="state" style="margin-top:-40px;font-size:14px;color:var(--ink-faint)">La biblioteca està segura... per ara.</p>`;
      summary.textContent = "Cap obra amenaçada";
      return;
    }
    const total = d.total;
    summary.textContent = `${total} ${total === 1 ? "obra desapareixerà" : "obres desapareixeran"} properament.`;
    app.innerHTML = d.groups.map(groupMarkup).join("");
  }

  async function load() {
    refreshBtn.classList.add("spinning");
    refreshBtn.disabled = true;
    try {
      const res = await fetch("/api/farewell", { cache: "no-store" });
      if (res.status === 401) {
        showLogin();
        return;
      }
      if (!res.ok) throw new Error("HTTP " + res.status);
      state.data = await res.json();
      state.error = null;
    } catch (err) {
      state.error = err;
    }
    render();
    const now = new Date();
    updated.textContent =
      "actualitzat · " +
      now.toLocaleTimeString("ca-ES", { hour: "2-digit", minute: "2-digit" });
    refreshBtn.classList.remove("spinning");
    refreshBtn.disabled = false;
  }

  // Check session state on load and wire logout.
  async function init() {
    try {
      const res = await fetch("/me", { cache: "no-store" });
      if (res.status === 401) {
        showLogin();
        return;
      }
      const me = await res.json();
      if (me.loggedIn) {
        logoutBtn.classList.remove("hidden");
      }
    } catch (e) {
      /* network hiccup — the board load will surface it */
    }
    load();
  }

  logoutBtn.addEventListener("click", () => {
    fetch("/logout", { method: "POST" }).then(() => {
      location.reload();
    });
  });
  refreshBtn.addEventListener("click", load);
  setInterval(load, REFRESH_MS);
  init();
})();
