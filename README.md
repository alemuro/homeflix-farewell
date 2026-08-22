# Homeflix Farewell · Comiat

Web minimalista que mostra quines pel·lícules i sèries estan a punt de desaparèixer de la
biblioteca de Plex. Les dades surten de les col·leccions de [Maintainerr](https://maintainerr.immaleix.casa)
que tenen una acció de borrat: l'app calcula la data d'eliminació de cada obra
(`addDate` de l'ítem + `deleteAfterDays` de la col·lecció) i l'agrupa per dia, amb
labels naturals en català ("Avui", "Demà", "D'aqui 3 dies", "D'aqui una setmana"...).

Clic a un pòster → s'obre el deep link directe al títol a Plex.

## Stack

- **Go** (només llibreria estàndard: `net/http`, `embed`, `time/tzdata`) → un únic binari estàtic.
- Frontend vanilla (HTML/CSS/JS) incrustat al binari.
- Imatge Docker final: **~10 MB** (`scratch`).

## Estructura

```
.
├── main.go          # servidor HTTP, configuració (env), embeds del frontend
├── maintainerr.go   # client de l'API de Maintainerr + models
├── farewell.go      # agregació, agrupació per dia, labels en català
├── web/             # frontend (index.html, style.css, app.js)
└── Dockerfile       # multi-stage golang:alpine → scratch
```

## Endpoints

| Ruta | Descripció |
|---|---|
| `/` | Frontend (pàgina "Comiat") |
| `/api/farewell` | JSON amb les obres agrupades per dia d'eliminació (cada obra inclou el seu tamany en bytes) |
| `/health` | Healthcheck (liveness/readiness) |

### `/api/farewell` (exemple)

```json
{
  "generatedAt": "2026-08-12T22:46:27+02:00",
  "total": 20,
  "plexBase": "https://plex.immaleix.casa/web/index.html#!/server/<id>/details?key=",
  "groups": [
    {
      "date": "2026-08-19",
      "label": "D'aqui una setmana",
      "dateLabel": "19 d'agost",
      "items": [
        { "key": "29014", "title": "Black Mirror", "subtitle": "Temporada 6", "size": 25099823677,
          "type": "season", "poster": "https://image.tmdb.org/...", "plexUrl": "..." }
      ]
    }
  ]
}
```

## Configuració (env)

| Variable | Defecte | Descripció |
|---|---|---|
| `MAINTAINTERR_URL` | `https://maintainerr.immaleix.casa` | Base URL de l'API |
| `MAINTAINTERR_API_KEY` | — | Opcional, s'envia com a `x-api-key` si es defineix |
| `PLEX_BASE_URL` | `https://plex.immaleix.casa` | Base URL de la web de Plex |
| `PLEX_MACHINE_ID` | — | Opcional; si no es defineix, es resol via `/api/settings/plex/devices/servers` |
| `PLEX_OAUTH_CLIENT_ID` | `homeflix-farewell` | Client ID estable per al flux OAuth de Plex |
| `PLEX_OWNER_TOKEN` | — | Opcional; si no es defineix, es resol via Maintainerr (token del servidor Plex) |
| `AUTH` | `none` | Mode d'autenticació: `none` (web pública, sense login) o `plex` (login amb Plex OAuth) |
| `SESSION_SECRET` | aleatori per boot | Clau HMAC de la cookie de sessió (30 dies). **Cal definir-la** perquè les sessions sobrevisquin als reinicis |
| `COOKIE_SECURE` | `true` | Cookie amb atribut `Secure` (posa-la a `false` només per HTTP local) |
| `PORT` | `3000` | Port HTTP |
| `CACHE_TTL_SECONDS` | `60` | TTL de la cache in-memory |

## Autenticació (Plex OAuth)

Amb `AUTH=plex`, la web demana login amb el compte de Plex (flux PIN d'OAuth,
el mateix que fa servir Seerr/Overseerr). Poden entrar:
- els usuaris del teu **Plex home**, i
- els **amics** amb qui comparteixes biblioteques del servidor principal
  (via `GET plex.tv/api/users`, filtrats pel machine id del servidor).

La llista (home + amics) es cacheja 1 hora. Un cop dins, apareix a dalt a la
dreta el chip amb l'avatar i el nom d'usuari.

Amb `AUTH=none` (default) la web és pública: no hi ha login ni chip.

Amb `AUTH=plex`:

- `GET /login` → crea un PIN a plex.tv i redirigeix a `app.plex.tv/auth#...`
- `GET /login/status?state=...` → el frontend fa polling fins que el servidor
  completa la sessió (el token de Plex mai surt del servidor)
- `POST /logout` → tanca la sessió
- `GET /me` → estat de la sessió (per al frontend)
- Tot menys `/health` i `/login*` requereix sessió; `/api/farewell` → `401`

### Per què la pantalla d'autorització mostra "Homeflix Farewell"

**No cal registrar l'app a Plex** (l'endpoint públic `POST /api/v2/applications`
no existeix actualment). El nom que mostra la pantalla d'autorització ve de la
capçalera **`X-Plex-Product` enviada quan es crea el PIN** (`POST /api/v2/pins`):
`pins/info` la retorna com a `source` i el auth-form la renderitza com a
"{source} would like to sign in to your Plex account". Si el PIN es crea sense
aquesta capçalera, el nom queda com a "0" (genèric).

## Build & run

```bash
docker build -t homeflix-farewell .
docker run --rm -p 3000:3000 -e SESSION_SECRET=foo -e COOKIE_SECURE=false homeflix-farewell
```

## Desplegament

L'app es desplega al homelab (K8s + ArgoCD) des de `argocd-homelab`
(`applications/homeflix/apps/farewell.yaml`) com a `farewell.immaleix.casa`.

### Regles de negoci (importants)

- Només es tenen en compte les col·leccions **actives** amb **acció de borrat**
  (`ServarrAction` 0/1/2/5: DELETE, UNMONITOR_DELETE_ALL, UNMONITOR_DELETE_EXISTING,
  DELETE_SHOW_IF_EMPTY) i amb `deleteAfterDays > 0`.
- La data d'eliminació = `media.addDate` + `collection.deleteAfterDays` (Europe/Madrid).
- Els ítems duplicats entre col·leccions es dedupeixen pel primer (el que s'elimini abans).
