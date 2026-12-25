# tinvoice

A small, self-hosted invoicing app for one freelancer. Single Go binary + SQLite, packaged as a container for TrueNAS SCALE.

![Dashboard](docs/screenshots/dashboard.png)

## What it does

- **Clients** with their billing emails, currency and payment terms.
- **Invoices** with hourly (qty × rate) and fixed lines, per-line tax, a percent or fixed discount, and live totals. Drafts are editable until you **finalize**, which gives the invoice its number (e.g. `INV-2026-001`, optionally per client) and freezes it.
- **PDFs** on US Letter with your logo, business details and payment instructions.
- **Sending through your own Gmail:** a three-step checklist downloads the PDF, opens a Gmail draft with the recipients, subject and message filled in from your templates, and records when it was sent. tinvoice never holds your Google credentials.
- **Payments**, including partial payments and overpayment warnings. Status (sent, partially paid, paid, overdue, void) is always worked out from the data.
- **Dashboard** of what's outstanding, overdue and paid; filterable invoice list.
- **CSV export** of every table (clients, projects, invoices, lines, payments), for your accountant or another app, and a **backup zip** of everything.
- Works on a phone. One user, one container, one SQLite file; no external services.

| Invoice | Editing a draft | On a phone |
|---|---|---|
| ![Invoice](docs/screenshots/invoice.png) | ![Draft](docs/screenshots/draft.png) | ![Phone](docs/screenshots/phone.png) |

## Install on TrueNAS SCALE (first time)

tinvoice runs as a **Custom App** on TrueNAS SCALE 24.10 (Electric Eel) or later, which run apps with Docker. Everything it stores (database, logo, invoice PDFs) lives in one dataset, so snapshots of that dataset are your backups.

### 1. Create the dataset

1. Go to **Datasets**, select your pool (e.g. `tank`) or an existing `apps` parent dataset, and click **Add Dataset**.
2. Name it `tinvoice` (e.g. `tank/apps/tinvoice`). Set **Dataset Preset** to **Apps**, then **Save**.
3. Select the new dataset and click **Edit** on the **Permissions** card. Set **Owner** and **Group** to `apps` (UID/GID **568**), tick **Apply Owner** and **Apply Group**, and **Save**.

The container runs as UID/GID 568 (the built-in `apps` user), so it needs write access to this dataset.

Get the dataset's exact mount path from **System → Shell**. You'll paste it into the YAML below:

```sh
zfs list -o name,mountpoint | grep tinvoice      # e.g. Pool/Apps/tinvoice  /mnt/Pool/Apps/tinvoice
```

> **Copy the path exactly, capitals included.** Paths are case-sensitive: `/mnt/pool/...` and `/mnt/Pool/...` are different folders. If the path in the YAML doesn't exist, Docker doesn't report an error. It creates an empty **root-owned** folder there, tinvoice can't write to it, and the app stops right after starting, while the dataset shows the correct `apps` owner.

### 2. Schedule snapshots (backups)

Go to **Data Protection → Periodic Snapshot Tasks → Add**, choose the `tinvoice` dataset, and pick a schedule. Daily with 30-day retention is a reasonable start. tinvoice uses SQLite in WAL mode, so a snapshot taken while the app is running restores cleanly.

For a copy kept somewhere else, **Settings → Export & backup → Download backup** saves a zip of the database, logo and PDFs. [RESTORE.md](RESTORE.md) explains restoring from either.

### 3. Install the app

1. Go to **Apps → Discover Apps**, open the **⋮** menu (top right) and choose **Install via YAML**.
2. Name the app `tinvoice` and paste the following, changing the three marked values:

   ```yaml
   services:
     tinvoice:
       image: ghcr.io/trevorwinser/tinvoice:1.0.0   # ← pin an exact release
       restart: unless-stopped
       ports:
         - "30080:8080"                              # ← host port of your choice
       environment:
         TZ: America/Toronto                         # ← your time zone
         TINVOICE_SECURE_COOKIE: "false"             # "true" only when served over HTTPS
       volumes:
         - /mnt/tank/apps/tinvoice:/data             # ← exact mountpoint from step 1 (case-sensitive)
   ```

3. Click **Save**. TrueNAS pulls the image and starts the container. When it's up, the app shows **Running**, and its health check reports **healthy** after about 30 seconds.

**About the settings:**

| Setting | Why it matters |
|---|---|
| `image` tag | Pin an exact version such as `1.0.0` so upgrades only happen when you change it. `latest` always means the newest **stable release** (never unreleased code), if you'd rather follow it. |
| `TZ` | Decides what "today" is, which affects due dates and when an invoice shows as overdue. Use a [tz database name](https://en.wikipedia.org/wiki/List_of_tz_database_time_zones). |
| Port | TrueNAS's own web UI uses 80/443, so pick a free high port. `30080` is just a suggestion. |
| `TINVOICE_SECURE_COOKIE` | Leave `"false"` for plain HTTP on your LAN. Set `"true"` once you access tinvoice over HTTPS (see step 5), or logins won't work over HTTP. |

### 4. First run

1. Browse to `http://<your-nas-ip>:30080`.
2. You're sent to the **setup** page. Create your username and password (at least 12 characters). This page disappears once an account exists.
3. Go to **Settings** and fill in your business profile, invoice numbering (set **Next number** if you're continuing an existing sequence), currency, payment terms and email templates.

Forgot your password? The container has no shell of its own, so run the reset from the TrueNAS host. Open **System → Shell** and run:

```sh
sudo docker ps --format '{{.Names}}' | grep tinvoice        # find the container name, e.g. ix-tinvoice-tinvoice-1
sudo docker exec -it ix-tinvoice-tinvoice-1 /tinvoice reset-password
```

This signs out every browser. If sign-in is locked after too many failed attempts, restart the app (**Apps → tinvoice → Restart**) to clear the lock.

### 5. Remote access (optional)

tinvoice isn't meant to be exposed directly to the internet. To reach it away from home, use one of:

- **Tailscale:** install the Tailscale app on TrueNAS and reach `http://<nas-tailscale-name>:30080` from your devices. To get HTTPS, use [Tailscale Serve](https://tailscale.com/kb/1312/serve) in front of the port and set `TINVOICE_SECURE_COOKIE: "true"`.
- **An existing reverse proxy** (Nginx Proxy Manager, Caddy, Traefik) that terminates TLS and limits access, also with `TINVOICE_SECURE_COOKIE: "true"`.

### Upgrading

1. Read the new version's notes in [`CHANGELOG.md`](CHANGELOG.md) or on the GitHub Releases page.
2. Take a manual snapshot of the `tinvoice` dataset (**Datasets → tinvoice → Data Protection → Create Snapshot**).
3. **Apps → tinvoice → Edit**: change the image tag (e.g. `1.0.0` → `1.0.1`) and **Save**. TrueNAS pulls the new image and recreates the container. Database migrations run automatically on startup, and tinvoice saves its own copy of the database to `backups/` before migrating.

Check the version in the footer of any page (or **Settings → About**) afterwards.

**Use a version tag, not `latest`.** Docker downloads an image only when its tag is new to the machine. With `latest`, TrueNAS keeps running the copy it downloaded the first time: restarting the app or saving the YAML unchanged doesn't fetch a newer one. A version tag also makes it clear what's running and makes rolling back a one-number change. (If you do use `latest`, upgrade with `sudo docker pull ghcr.io/trevorwinser/tinvoice:latest` in the TrueNAS shell, then stop and start the app.)

**Rolling back:** stop the app, roll the dataset back to the snapshot from step 2, set the previous image tag, and start the app again. Going back to an older version without rolling back the data won't work: tinvoice refuses to start on a database written by a newer version.

### Troubleshooting

| Symptom | Likely cause |
|---|---|
| App stops right after start; logs mention `/data` isn't writable | First compare the YAML volume path with `zfs list -o name,mountpoint` **character for character**. A mismatch (often capitalisation) makes Docker mount a new root-owned folder instead of the dataset. If the paths match, check ownership with `stat -c '%U:%G' <path>`, and fix it with step 1.3 or `sudo chown 568:568 <path>`. |
| App stops before you can read its logs | Run `sudo docker ps -a` (it includes stopped containers), then `sudo docker logs <name>`. |
| Image pull fails with "denied" or "unauthorized" | The GHCR package is private. Make it public, or add a GHCR read-only token under **Apps → Configuration → Manage Container Image Registries**. |
| Can't stay logged in | `TINVOICE_SECURE_COOKIE` is `"true"` but you're using plain `http://`. |
| Invoices show overdue a day early or late | `TZ` isn't set to your time zone. |
| Still on the old version after a release | The image tag is `latest`, which Docker doesn't re-download by itself. Set the version tag (e.g. `1.0.0`) instead; see Upgrading. |

Logs are under **Apps → tinvoice → Logs**.

## Configuration

All settings are environment variables; everything else is set in the app under **Settings**.

| Variable | Default | Meaning |
|---|---|---|
| `TZ` | `UTC` | Time zone that decides "today" (due dates, overdue). A tz database name such as `America/Toronto`. |
| `TINVOICE_SECURE_COOKIE` | `false` | Mark the sign-in cookie HTTPS-only. Set `true` when served over HTTPS. |
| `TINVOICE_SESSION_TTL` | `720h` | How long you stay signed in without using the app (sliding). A Go duration, at least `1m`. |
| `TINVOICE_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. Logs are JSON on stdout. |
| `TINVOICE_ADDR` | `:8080` | Listen address inside the container. Change the published port instead. |
| `TINVOICE_DATA_DIR` | `/data` | Where the database, `uploads/`, `pdfs/` and `backups/` live. Mount your dataset here. |

The container runs as UID/GID 568, has a built-in health check (`/tinvoice healthcheck`), and needs no other volumes.

## Command-line client and API

The same `tinvoice` program is also a command-line client for your server's API. Download it for macOS, Linux or Windows from the [latest release](https://github.com/trevorwinser/tinvoice/releases/latest), unpack it and put it on your PATH (or run it from its folder: `./tinvoice`, or `.\tinvoice.exe` in Windows PowerShell). On macOS, if Gatekeeper blocks it, run `xattr -d com.apple.quarantine tinvoice` once.

```sh
tinvoice login --url http://nas.local:8080   # then paste the API token (it isn't shown) and press Enter
tinvoice invoices list --status unpaid
tinvoice invoices get ACME-2026-1
tinvoice invoices pdf ACME-2026-1   # saves ACME-2026-1.pdf
tinvoice payments list --from 2026-01-01 --json
tinvoice export all --from 2026-01-01   # every table as CSV, in one zip
tinvoice help                       # every command, with examples
tinvoice help invoices list         # one command's options and examples (or: tinvoice invoices list --help)
```

### Importing invoices from Harvest

In Harvest, export the **invoice report** and the **invoice line item report** (Reports → Detailed invoice reports, as CSV), create a **read and write** token in Settings → API tokens, then:

```sh
tinvoice import harvest --dry-run harvest_invoice_report.csv harvest_invoice_line_item_report.csv   # shows what it would do
tinvoice import harvest harvest_invoice_report.csv harvest_invoice_line_item_report.csv
```

Invoices keep their Harvest numbers, dates, lines and payments; clients and projects are matched by name or created. Invoices already in tinvoice are skipped, so it's safe to run again. Invoices with a discount, tax or a credit note are listed to add by hand. `tinvoice help import harvest` has the details.

Create the token in the app under **Settings → API tokens**. The CLI takes the server and token from `--url`/`--token`, else `TINVOICE_URL`/`TINVOICE_API_TOKEN`, else `~/.config/tinvoice/config.json` (written by `tinvoice login`). Scripts can call the API directly at `/api/v1/` with `Authorization: Bearer <token>` (a read-and-write token can also create clients, projects, drafts and payments, and import invoices), e.g. `curl -H "Authorization: Bearer $TOKEN" http://nas.local:8080/api/v1/invoices`; the in-app **Help → API and command line** lists the endpoints, and [design §8.4](docs/design.md#84-api-m13m14-issue-22) has the details.

In the container nothing changes: the image still runs the server (`tinvoice server`; the old `serve` still works).

## Security

- One account, argon2id-hashed password, sessions and API tokens stored as hashes; sign-in is throttled after repeated failures.
- Strict Content-Security-Policy, cross-origin form posts refused, pages never cached.
- Uploads are checked by content (PNG/JPEG logo only, 1 MB).
- Meant for your LAN or a private network such as Tailscale; don't expose it directly to the internet.

## Docs

- In the app: **Help** (user guide) and **Help → Acceptance criteria** (a printable test checklist)
- [Product requirements](docs/prd.md)
- [Design](docs/design.md)
- [Implementation plan](docs/plan.md)
- [Restoring from a backup or snapshot](RESTORE.md)
- [Releasing](RELEASING.md) and [changelog](CHANGELOG.md)

## Development

Requires Go (see `go.mod` for the minimum version).

```sh
go run ./cmd/tinvoice        # run
go test ./...                # test
```

Or with `make`: `make run`, `make test`, `make lint`, `make build`.
