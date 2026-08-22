/* Comiat · Homeflix — renders the farewell board from /api/farewell */
(() => {
  "use strict";

  const app = document.getElementById("app");
  const summary = document.getElementById("summary");
  const updated = document.getElementById("updated");
  const refreshBtn = document.getElementById("refresh");
  const logoutBtn = document.getElementById("logout");
  const userChip = document.getElementById("userChip");
  const userAvatar = document.getElementById("userAvatar");
  const userAvatarLetter = document.getElementById("userAvatarLetter");
  const userName = document.getElementById("userName");
  const loginOverlay = document.getElementById("loginOverlay");
  const loginBtn = document.getElementById("loginBtn");
  const loginSpinner = document.getElementById("loginSpinner");
  const loginStatus = document.getElementById("loginStatus");

  const REFRESH_MS = 5 * 60 * 1000; // auto-refresh every 5 min
  const LOGIN_POLL_MS = 2000;
  const LOGIN_TIMEOUT_MS = 2 * 60 * 1000;

  const state = { data: null, error: null };

  function esc(s) {
    const d = document.createElement("div");
    d.textContent = s == null ? "" : String(s);
    return d.innerHTML;
  }

  function setLoginStatus(msg, isErr) {
    loginStatus.textContent = msg || "";
    loginStatus.classList.toggle("err", !!isErr);
  }

  function setLoginBusy(busy) {
    loginSpinner.classList.toggle("hidden", !busy);
    loginBtn.disabled = busy;
    loginBtn.classList.toggle("hidden", busy);
  }

  function showLogin() {
    loginOverlay.classList.remove("hidden");
    app.classList.add("blurred");
  }

  // Renders the top-right user chip with the Plex avatar (falling back to
  // the username initial) and the username, plus the logout button.
  function renderUser(me) {
    userName.textContent = me.username || "";
    const initial = (me.username || "?").trim().charAt(0).toUpperCase();
    userAvatarLetter.textContent = initial;
    if (me.avatar) {
      userAvatar.src = me.avatar;
      userAvatar.onerror = () => {
        userAvatar.classList.add("hidden");
        userAvatarLetter.classList.remove("hidden");
      };
    } else {
      userAvatar.classList.add("hidden");
      userAvatarLetter.classList.remove("hidden");
    }
    userChip.classList.remove("hidden");
  }

  // Seerr-style login. The popup MUST be opened synchronously inside the
  // click handler (user gesture), otherwise the browser popup blocker
  // rejects window.open once an await has run. The popup is then navigated
  // to the Plex auth URL once /login/start returns, and this page keeps
  // polling /login/status, so the flow completes even if the popup is
  // closed or blocked (fallback link shown instead).
  function onLoginClick() {
    const popup = window.open("", "plexAuth", "width=500,height=680,popup=yes");
    startPlexLogin(popup);
  }

  async function startPlexLogin(popup) {
    setLoginBusy(true);
    setLoginStatus("Preparant la connexió amb Plex...");
    try {
      const res = await fetch("/login/start", { cache: "no-store" });
      if (!res.ok) throw new Error("HTTP " + res.status);
      const { state, authUrl } = await res.json();
      if (popup) {
        popup.location.href = authUrl;
        setLoginStatus("Obre la finestra de Plex i autoritza l'accés. Esperant...");
      } else {
        // Popup blocked: offer a manual link; the polling below still
        // completes the login once the user authorizes.
        loginStatus.innerHTML =
          "El navegador ha bloquejat la finestra de Plex. " +
          `<a class="login-link" href="${esc(authUrl)}" target="_blank" rel="noopener">Obre el login de Plex en una pestanya nova</a> ` +
          "i autoritza-hi l'accés.";
        loginStatus.classList.remove("err");
      }
      pollLoginStatus(state, popup);
    } catch (e) {
      setLoginBusy(false);
      setLoginStatus("No s'ha pogut iniciar el login. Torna-ho a provar.", true);
    }
  }

  function pollLoginStatus(state, popup) {
    let finished = false;
    const timer = setInterval(async () => {
      try {
        const res = await fetch("/login/status?state=" + encodeURIComponent(state), {
          cache: "no-store",
        });
        const data = await res.json();
        if (data.status === "ok") {
          finished = true;
          clearInterval(timer);
          if (popup && !popup.closed) popup.close();
          location.reload();
        } else if (data.status === "denied") {
          finished = true;
          clearInterval(timer);
          setLoginBusy(false);
          setLoginStatus("El teu usuari de Plex no té accés a aquesta biblioteca.", true);
        } else if (data.status === "expired") {
          finished = true;
          clearInterval(timer);
          setLoginBusy(false);
          setLoginStatus("La petició ha caducat. Torna-ho a provar.", true);
        } else if (data.status === "error") {
          finished = true;
          clearInterval(timer);
          setLoginBusy(false);
          setLoginStatus("Error en connectar amb Plex. Torna-ho a provar.", true);
        }
      } catch (e) {
        /* network hiccup — keep polling */
      }
    }, LOGIN_POLL_MS);
    setTimeout(() => {
      if (!finished) {
        clearInterval(timer);
        setLoginBusy(false);
        setLoginStatus(
          "S'ha esgotat el temps. Si la finestra de Plex s'ha tancat, torna-ho a provar.",
          true
        );
      }
    }, LOGIN_TIMEOUT_MS);
  }

  function posterMarkup(item) {
    if (item.poster) {
      return `<img src="${esc(item.poster)}" alt="" loading="lazy" decoding="async">`;
    }
    const initial = (item.title || "?").trim().charAt(0).toUpperCase();
    return `<div class="poster-placeholder">${esc(initial)}</div>`;
  }

  function formatBytes(bytes) {
    if (!bytes || typeof bytes !== "number" || bytes <= 0) return "";
    const units = ["B", "KB", "MB", "GB", "TB", "PB"];
    let val = bytes;
    let i = 0;
    while (val >= 1024 && i < units.length - 1) {
      val /= 1024;
      i++;
    }
    if (i === 0) return `${val} B`;
    const formatted = val >= 100 ? val.toFixed(0) : val.toFixed(1).replace(/\.0$/, "");
    return `${formatted} ${units[i]}`;
  }

  function cardMarkup(item) {
    const sizeStr = formatBytes(item.size);
    let meta = "";
    if (item.subtitle && sizeStr) {
      meta = `${esc(item.subtitle)} · ${esc(sizeStr)}`;
    } else if (item.subtitle) {
      meta = esc(item.subtitle);
    } else if (sizeStr) {
      meta = esc(sizeStr);
    }

    return `
      <a class="card" href="${esc(item.plexUrl || "#")}" target="_blank" rel="noopener">
        <div class="poster">
          ${posterMarkup(item)}
          <span class="card-hint">Obrir a Plex</span>
        </div>
        <h3 class="card-title">${esc(item.title)}</h3>
        ${meta ? `<p class="card-meta">${meta}</p>` : ""}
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
      // auth=none (public board): no login overlay, no user chip.
      if (me.auth === "plex" && me.loggedIn) {
        renderUser(me);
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
  loginBtn.addEventListener("click", onLoginClick);
  refreshBtn.addEventListener("click", load);
  setInterval(load, REFRESH_MS);
  init();
})();
