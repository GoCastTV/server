# GoCast TV Server

GoCast TV Server is a Go REST API and web remote for a Chromecast with Google TV. It uses
Android TV Remote Protocol v2 over the local network. The host running GoCast TV Server must
be able to reach the Chromecast on TCP ports 6467 (pairing) and 6466 (control).

## Web app screenshots

| Add a Chromecast | Enter the pairing code | Use the remote | Manage saved Chromecasts |
| --- | --- | --- | --- |
| <img src="docs/screenshots/new-chromecast.png" alt="Pairing form with a Chromecast IP address and optional alias" width="180"> | <img src="docs/screenshots/pairing.png" alt="Pairing code prompt with an expiration countdown" width="180"> | <img src="docs/screenshots/remote-control.png" alt="Connected Living room remote with navigation, power, and volume controls" width="180"> | <img src="docs/screenshots/device-management.png" alt="Saved Chromecast list with the current device and options to edit its alias or forget it" width="180"> |

## Quick start with Docker

Run the latest stable image from GitHub Container Registry.
Docker selects the image for Linux AMD64 or ARM64, including a Raspberry Pi
running 64-bit Raspberry Pi OS.

```sh
docker run -d --name server --restart unless-stopped \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -p 127.0.0.1:8080:8080 \
  -v server-data:/data \
  ghcr.io/gocasttv/server:latest
```

Open `http://127.0.0.1:8080`, select the **Chromecast** heading, and choose
**Add Chromecast**. Enter the Chromecast's local IP address and the code shown
on your TV. The named volume preserves your pairings when the container is
recreated.

To use the remote from another device on a trusted LAN, replace `127.0.0.1` in
the port mapping with the Docker host's LAN IP and open
`http://<Docker host IP>:8080` from that device. The remote has no login, so
keep it on your trusted network.

## Quick start with Docker Compose

### One command

The installer downloads the Compose files into the current directory, checks
that Docker Compose v2.24 or later is installed, and starts the service. Run it
from an empty directory.

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh | bash
```

Choose the setup with flags. `--discovery` adds `compose.discovery.yaml`, and
`--autoupdate` adds `compose.autoupdate.yaml` with Watchtower.

| Setup | Command |
|---|---|
| Base | `curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh \| bash` |
| Discovery | `curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh \| bash -s -- --discovery` |
| Auto-update | `curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh \| bash -s -- --autoupdate` |
| Both | `curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh \| bash -s -- --discovery --autoupdate` |

To bind the remote to the Docker host's LAN IP and create `.env`, pass
`--bind-ip`. It implies `--env`, which creates `.env` from `example.env`.

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh | bash -s -- --discovery --bind-ip 192.168.1.20
```

Other options: `--dir <path>` installs into another directory, `--ref v0.1.0`
downloads the files from that git tag or branch, and `--no-start` writes the
files without running Compose. `--linger` enables systemd lingering for rootless
Docker and `--no-linger` skips that check. The script keeps an existing `.env`
and existing Compose files instead of overwriting them. To review it before
running, save it and read it.

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh -o install.sh
less install.sh
bash install.sh
```

The installer requires Docker with Compose v2.24 or later.

### Manual setup

Download the Compose file from GitHub and start
the service from an empty directory.

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/compose.yaml -o compose.yaml
docker compose up -d
```

Open `http://127.0.0.1:8080` on the Docker host. Docker Compose 2.24 or later
loads an optional `.env` next to `compose.yaml`. To customize the deployment,
copy the example and edit it. If you downloaded only `compose.yaml`, fetch
the example first.

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/example.env -o example.env
cp -n example.env .env
```

Set `SERVER_BIND_IP` in `.env` to the Docker host's LAN IP to use the remote
from another device on a trusted network. Application settings such as
`LOG_LEVEL` and `PAIRING_TIMEOUT` also go in `.env`. Run
`docker compose up -d` again to apply changes. The `remote-data` volume preserves
the client identity and pairings.

The downloaded `compose.yaml` contains:

```yaml
services:
  server:
    image: "${SERVER_IMAGE:-ghcr.io/gocasttv/server:latest}"
    restart: unless-stopped
    env_file:
      - path: .env
        required: false
    ports:
      - "${SERVER_BIND_IP:-127.0.0.1}:8080:8080"
    volumes:
      - remote-data:/data
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    logging:
      driver: json-file
      options:
        max-size: "5m"
        max-file: "2"
volumes:
  remote-data:
```

Use `docker compose logs -f` to follow startup and `docker compose down` to stop
the service while preserving its volume.

### Rootless Docker

Rootless Docker runs the daemon as a systemd **user** unit. Without lingering,
systemd stops that unit, and with it every container, as soon as the last login
session ends. The stack then only answers while an SSH session is open, so the
web remote, the mobile app and the watch app cannot reach it.

Enable lingering once for the user that runs Docker:

```sh
sudo loginctl enable-linger "$USER"
```

`scripts/install.sh` detects rootless Docker and enables lingering when it can do
so without a password prompt; otherwise it prints the command. Pass `--linger`
to always attempt it, or `--no-linger` to skip the check.

Check it with `loginctl show-user "$USER" -p Linger` (`Linger=yes`) and confirm
the service still answers after logging out.

### Automatic updates (Watchtower)

The `--autoupdate` flag adds `compose.autoupdate.yaml`, or download it next to
`compose.yaml`:

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/compose.autoupdate.yaml -o compose.autoupdate.yaml
docker compose -f compose.yaml -f compose.autoupdate.yaml up -d
```

This override adds a `watchtower` service that polls
`ghcr.io/gocasttv/server` every 300 seconds and removes the previous
image after an update. The Watchtower scope is the Compose project name, so it
only touches containers that carry the same
`com.centurylinklabs.watchtower.scope` label; other containers are left alone.
The override labels the `server` service and Watchtower itself.

Automatic updates need a mutable image tag such as `latest`. If you pin
`SERVER_IMAGE` to a fixed release like `v0.1.0`, Watchtower pulls the same
image and nothing changes.

Watchtower mounts `/var/run/docker.sock` so it can manage containers. Access to
that socket is equivalent to root on the Docker host. Run it only on a trusted
host.

**Rootless Docker.** On a rootless install, Watchtower may fail with
`permission denied while trying to connect to the docker API at
unix:///var/run/docker.sock`. Rootless Docker uses
`/run/user/<uid>/docker.sock`, while the override defaults to the system socket.
Running `scripts/install.sh --autoupdate` detects the active context and writes
`DOCKER_SOCKET` to `.env` when it is not the default. To set it yourself:

```sh
echo "DOCKER_SOCKET=/run/user/$(id -u)/docker.sock" >> .env
docker compose -f compose.yaml -f compose.autoupdate.yaml up -d
```

The socket is only one of two rootless caveats: the daemon also needs systemd
lingering to keep running after logout. See [Rootless Docker](#rootless-docker).

### Discover nearby Chromecasts

Opening **Add Chromecast** looks for Android TV Remote devices on the local
network. If a device appears, select **Use this** to fill in its address and
alias, then continue with **Show code**. You can still enter an IP address
manually.
Discovery does not pair devices or change saved addresses.

On Linux, including Raspberry Pi OS, use the host-network override so mDNS
multicast can reach the container. With the installer, run it from the same
directory as your existing Compose files to keep the same volume:

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/scripts/install.sh | bash -s -- --discovery
```

If you downloaded the Compose files manually, fetch the override and start both:

```sh
curl -fsSL https://raw.githubusercontent.com/GoCastTV/server/main/compose.discovery.yaml -o compose.discovery.yaml
docker compose -f compose.yaml -f compose.discovery.yaml up -d
```

This override requires Docker Compose v2.24 or newer because it uses the
`!reset` tag.

This uses `SERVER_BIND_IP` and port 8080 directly on the host. For native
macOS development, no Compose override is needed. Docker Desktop's network
behavior can prevent LAN multicast, so use the native binary to test
discovery on macOS.

## Try it on macOS

With Go 1.27.4, run these commands from the project root.

```sh
make proto
go run ./cmd/certgen -data-dir ./data
go run ./cmd/server
```

Open `http://127.0.0.1:8080` to use the web remote. On first use, enter the
**Chromecast's local IP address** and the six-character code shown on the TV.
Select the heading above the remote to manage saved devices. In that dialog,
use **Add Chromecast** to pair, **Use** to switch devices, **Edit alias** to
rename a device, or **Forget** to remove it from GoCast TV Server. An optional alias
replaces “Chromecast” in the web remote heading when that device is selected. The
status indicator reflects the selected device's control channel. The keyboard
button in the header opens **Send text**. The dialog reads the focused text
field on the TV, shows its current text, and replaces the whole field when you
send. It does not overwrite anything you type while it loads. If the field
cannot be read, the dialog says so and sending appends at the cursor instead. An
empty input clears a non-empty field that was read. After a non-empty send the
dialog also presses Enter to submit the field; a clear does not.

You can also use the API from another terminal. Replace the example address with
your Chromecast's IP address.

```sh
BASE=http://127.0.0.1:8080
curl -i "$BASE/api/pairing" -H 'Content-Type: application/json' \
  -d '{"ip":"192.168.1.38"}'
curl -i "$BASE/api/pairing/confirm" -H 'Content-Type: application/json' \
  -d '{"id":"<session ID>","code":"<code shown on the TV>"}'
curl -i "$BASE/api/connect" -H 'Content-Type: application/json' \
  -d '{"ip":"192.168.1.38"}'
curl -i "$BASE/api/key" -H 'Content-Type: application/json' \
  -d '{"ip":"192.168.1.38","key":"home"}'
curl -i "$BASE/api/text" -H 'Content-Type: application/json' \
  -d '{"ip":"192.168.1.38","text":"The Lord of the Rings"}'
curl -i "$BASE/api/text/192.168.1.38"
```

Starting a pairing session returns `201` with an ID that expires after 120
seconds by default. Confirming it returns `204`. `POST /api/key` and
`POST /api/text` return `202` once the action is admitted. The available
commands are `up`, `down`, `left`, `right`, `select`, `back`, `home`, `power`,
`volume_up`, `volume_down`, and `enter`.

`POST /api/key` admits a key press and returns `202` with no body. `202` means
the press was queued, not that it ran or reached the TV: the action may execute
a moment later, or be dropped if it cannot run promptly. Check the device to
verify the result. A full queue returns `429` with `queue_full`; the press was
not accepted, so wait for pending actions and retry. `POST /api/connect` opens
the control channel without pressing a key and returns `204` when it is ready,
so call it first to prewarm a cold device. Treat `202` and `204` as success:
other endpoints still return `204`, and clients should accept both.
Power and volume behavior depends on the Chromecast's state, HDMI-CEC, and the
audio setup. To test the Chromecast's own volume, select Chromecast under
**Set up remote buttons → Volume control**.
[Google support](https://support.google.com/chromecast/answer/10094150)

`POST /api/text` appends `text` at the cursor of the focused text field on the
TV and returns `202` when the edit is admitted; that is a queue acknowledgement,
not confirmation that the TV applied it. This is the default when `replace` is
absent or `false`, and it does not replace existing text; the raw endpoint does
not press Enter, so focus a text field on the TV first. The web dialog sends
Enter after a non-empty send; use `POST /api/key` with
`{"ip":"192.168.1.38","key":"enter"}` when calling the raw API and you want to
submit the field.

Send `"replace": true` to replace the whole focused field instead. When the TV
has reported the current field, GoCast TV Server replaces its full range, and an empty
`text` clears a non-empty field. If the field is unknown or not safe to replace,
the request appends instead. Clearing is checked at admission: an empty `text`
with no known non-empty field to clear returns `400` with `invalid_text` instead
of being queued.

`GET /api/text/{ip}` returns the focused field from an existing control session
without connecting to the TV, with `Cache-Control: no-store`:

```json
{"available":true,"text":"The Lord of the Rings","start":0,"end":21,"label":"Search"}
```

When there is no session, or the TV has not reported a field that GoCast TV Server can
replace safely, it returns `{"available":false,"text":"","start":0,"end":0}`.
`start` and `end` are the selection bounds reported by the TV, and `label` is
omitted when the TV sends none. A device that is not saved returns `404`; an
invalid or non-private IPv4 address returns `400`. The field comes from an
existing control session, so open one first with `POST /api/connect`, a key
press, or a text request. `POST /api/connect` is the reliable way to prewarm:
key and text requests return `202` as soon as they are queued and may not have
connected yet.

A field is available for replacement only when its value is valid UTF-8,
single-line, at most 4 KiB (4096 bytes), free of control characters (U+0000 to
U+001F, U+007F to U+009F) and U+2028/U+2029, and has coherent `start`/`end`
bounds. GoCast TV Server keeps the latest field the TV reports, drops the old value
when the app changes without a new status, and clears it when the connection
closes.

For append, `text` must contain a non-space character, fit on a single line,
contain no control characters (U+0000 to U+001F, U+007F to U+009F) or
U+2028/U+2029, and be valid UTF-8. The JSON body is limited to 4 KiB, and
GoCast TV Server does not store or log the text. Unpaired JSON surrogate escapes are
replaced with U+FFFD.

The field text is transient and LAN-only. GoCast TV Server holds it in memory for the
life of the control session, and never persists, logs or caches it or puts it
in a URL. The TV decides what it reports: GoCast TV Server does not detect or mask
password fields, so keep the web remote and API on a trusted network.

Both forms queue one IME batch edit on the control connection and return `202`
when it is admitted. Admission is not delivery: the edit may run later, or be
dropped if it cannot run promptly, so a `202` does not confirm that the TV
received or applied the text. There is no automatic retry, and a timeout may
still have delivered the text. IME support is negotiated with the device:
without it, text input returns `409` with `ime_not_supported` while key presses
keep working. How the focused app applies the edit varies, and some apps ignore
or reformat it.

The web dialog sends Enter after a non-empty text send, so a search field
submits. It does not send Enter when clearing a field. Enter behavior is still
app-specific: in a multi-line field it may insert a newline instead of
submitting. If Enter fails after the text was written, the dialog closes and the
footer reports the Enter error; the text is already in the field.

Replacement counts the reported field in Unicode code points. Whether the TV
counts UTF-16 units instead for characters outside the Basic Multilingual Plane,
such as many emoji, is not yet confirmed on hardware, so replacing a field that
contains them may be inaccurate.

List saved devices with `GET /api/devices`. Each entry includes its `ip`,
`alias`, `paired_at`, and control `state`. Include an optional `alias` in
`POST /api/pairing` to save it when pairing succeeds. Change it with
`PATCH /api/devices/192.168.1.38` and a JSON body such as
`{"alias":"Living room"}`. Use `{"alias":""}` to clear it. Aliases may contain
up to 48 characters. To test the control channel without pressing
a key, send `POST /api/connect` with `{"ip":"192.168.1.38"}`. Use
`DELETE /api/devices/192.168.1.38` to remove that pairing from GoCast TV Server. Removal
closes its control connection and affects only the specified address.

Use `GET /api/discover` to browse for up to three seconds for
`_androidtvremote2._tcp.local.` services. The response is an array of objects
with `name`, `hostname`, `ip`, and `paired`. The `paired` flag is based on
the saved IP address. An empty array means no compatible announcements were
received. Keep the server and Chromecast on the same multicast-capable LAN.

The device registry is `DATA_DIR/devices.json` and the credentials are in
`DATA_DIR/identity/`. Keep both when migrating an installation. A legacy
`DATA_DIR/device.json` is imported automatically the first time the registry
is opened. GoCast TV Server uses the Chromecast's IP address as its identifier. Give each
device a DHCP reservation if possible. If an address changes, pair the new
address and forget the old entry.

## Deploy on 64-bit Raspberry Pi OS

Build the ARM64 image on the Mac and load it on the Raspberry Pi.

```sh
docker buildx build --platform linux/arm64 -t server:local --load .
docker save server:local | ssh user@raspberry docker load
```

With `compose.yaml` on the Raspberry Pi, set `SERVER_BIND_IP` in `.env` to its
LAN address. Select the local image you just loaded and start the service.

```sh
SERVER_IMAGE=server:local docker compose up -d --pull never
docker compose logs
```

LAN devices can open `http://<Raspberry Pi IP>:8080`. Compose binds to loopback
by default. The API has no authentication and accepts RFC1918 IPv4 destinations
on the two fixed ports. Limit access to a trusted LAN and, where appropriate, use
a firewall to restrict outbound traffic to the Chromecast subnet.

The container runs `certgen` as UID 10001 and stores data on a named volume.
To verify persistence, send a key after `docker compose restart` or
`docker compose up -d --force-recreate`. An incomplete or invalid
identity causes the initializer to exit before the server starts.
`docker compose down -v` removes the volume and the identity.

### Deploy a published image

Compose uses `latest` by default. To pin a published release such as `v0.1.0`,
set `SERVER_IMAGE=ghcr.io/gocasttv/server:v0.1.0` in the Raspberry
Pi's `.env` file. Leave `SERVER_BIND_IP` set to the Pi's LAN address and run:

```sh
docker compose pull
docker compose up -d
```

The registry selects the ARM64 image automatically. For a private GHCR package,
authenticate Docker with an account that can read the package before pulling.

## Configuration

| Variable | Default outside Docker |
|---|---|
| `HTTP_ADDR` | `127.0.0.1:8080` |
| `DATA_DIR` | `./data` |
| `LOG_LEVEL` | `info` |
| `PAIRING_TIMEOUT` | `120s` |
| `CONNECT_TIMEOUT` | `5s` |
| `HANDSHAKE_TIMEOUT` | `10s` |
| `PROTOCOL_TIMEOUT` | `10s` |
| `WRITE_TIMEOUT` | `1s` |
| `REMOTE_IDLE_TIMEOUT` | `20s` |
| `ACTION_QUEUE_CAPACITY` | `64` |
| `ACTION_TTL` | `3s` |

`certgen -data-dir` overrides `DATA_DIR`. The command reuses valid existing
credentials.

## Action queue

`POST /api/key` and `POST /api/text` share one FIFO queue per server process,
served by a single worker. The queue holds `ACTION_QUEUE_CAPACITY` pending
actions, 64 by default with bounds 1..1024, plus one action in flight. Every
device uses that same queue, so a slow device or operation delays the actions
behind it (head-of-line blocking). A full queue returns `429` with
`queue_full`; see [the API notes](#try-it-on-macos) for the response contract.

`ACTION_TTL` is an absolute deadline measured from admission, not a per-action
execution budget: it defaults to 3s with bounds 100ms..30s. An action still
pending or in flight when its deadline passes is dropped. Accepted actions are
not persisted and are not retried, and pending actions are dropped on shutdown,
so a `202` does not guarantee the action reaches the TV.

Because the TTL is short, call `POST /api/connect` to prewarm a cold device
before a burst of actions; the web remote does this automatically. There is no
per-action status endpoint, so after a `202` check the TV to confirm the effect.

The defaults above apply only when the variable is unset. An explicit zero, or
any value outside the stated bounds, fails at startup.

## Development

```sh
make proto
go test ./...
go test -race -cover ./...
go vet ./...
```

The repository tracks the Protobuf schemas in `proto/`. Run `make proto` before using
`go build`, `go run`, or `go test` from a fresh checkout. The generator
reuses matching tools on your PATH or installs `protoc` 33.2 and
`protoc-gen-go` v1.36.11 temporarily. Downloading `protoc` requires
`curl`, `unzip`, and `shasum`. Docker builds, CI, and release archives
generate the Go bindings in `internal/remote/protocol/` automatically. The
package declaration is checked in so dependency tools can resolve it before
generation. See the [third-party
notices](THIRD_PARTY_NOTICES.md) for the schema revisions.

Project code is licensed under [AGPL v3](LICENSE).

## CI and releases

CI checks Go formatting, modules, race tests, JavaScript syntax, vulnerabilities,
and container startup on pull requests and pushes to `main`. Dependabot groups
scheduled updates for Go modules, GitHub Actions, and Docker images into a
single weekly pull request. Dependency review runs in public repositories. For a private repository with GitHub Code Security or
GitHub Advanced Security enabled, set the Actions variable
`ENABLE_DEPENDENCY_REVIEW=true`.

A push of a version tag such as `v1.2.3` runs CI, publishes the
`linux/amd64` and `linux/arm64` image under `ghcr.io/gocasttv/server`,
and smoke-tests the published image on both architectures. The workflow then
creates a GitHub Release with `certgen` and `server` archives for
Linux and macOS (amd64 and arm64) and a `SHA256SUMS` file. The image includes
provenance and an SBOM. Stable tags update `latest`. A tag such as
`v1.2.3-rc.1` publishes a prerelease with its own image tag.

The workflow uses the repository's `GITHUB_TOKEN`. If a package already exists
in GHCR, grant the repository Actions access to that package.
