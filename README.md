# gocast-tv

gocast-tv is a Go REST API and web remote for a Chromecast with Google TV. It uses
Android TV Remote Protocol v2 over the local network. The host running gocast-tv must
be able to reach the Chromecast on TCP ports 6467 (pairing) and 6466 (control).

## Quick start with Docker

Once `v0.1.0` is published to GitHub Container Registry, run it directly.
Docker selects the image for Linux AMD64 or ARM64, including a Raspberry Pi
running 64-bit Raspberry Pi OS.

```sh
docker run -d --name gocast-tv --restart unless-stopped \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -p 127.0.0.1:8080:8080 \
  -v gocast-tv-data:/data \
  ghcr.io/lucasmenendez/gocast-tv:v0.1.0
```

Open `http://127.0.0.1:8080`, select the **Chromecast** heading, and choose
**Add Chromecast**. Enter the Chromecast's local IP address and the code shown
on your TV. The named volume preserves your pairings when the container is
recreated.

To use the remote from another device on a trusted LAN, replace `127.0.0.1` in
the port mapping with the Docker host's LAN IP and open
`http://<Docker host IP>:8080` from that device. The remote has no login, so
keep it on your trusted network.

## Try it on macOS

With Go 1.27.4, run these commands from the project root.

```sh
make proto
go run ./cmd/certgen -data-dir ./data
go run ./cmd/gocast-tv
```

Open `http://127.0.0.1:8080` to use the web remote. On first use, enter the
**Chromecast's local IP address** and the six-character code shown on the TV.
Select the heading above the remote to manage saved devices. In that dialog,
use **Add Chromecast** to pair, **Use** to switch devices, **Edit alias** to
rename a device, or **Forget** to remove it from gocast-tv. An optional alias
replaces “Chromecast” in the web remote heading when that device is selected. The
status indicator reflects the selected device's control channel.

You can also use the API from another terminal. Replace the example address with
your Chromecast's IP address.

```sh
BASE=http://127.0.0.1:8080
curl -i "$BASE/api/pairing" -H 'Content-Type: application/json' \
  -d '{"ip":"192.168.1.38"}'
curl -i "$BASE/api/pairing/confirm" -H 'Content-Type: application/json' \
  -d '{"id":"<session ID>","code":"<code shown on the TV>"}'
curl -i "$BASE/api/key" -H 'Content-Type: application/json' \
  -d '{"ip":"192.168.1.38","key":"home"}'
```

Starting a pairing session returns `201` with an ID that expires after 120
seconds by default. Confirming it returns `204`. The available commands are
`up`, `down`, `left`, `right`, `select`, `back`, `home`, `power`,
`volume_up`, and `volume_down`.

For key presses, `204` confirms that the message was written to the socket.
Check the device to verify the result. Power and volume behavior depends on the
Chromecast's state, HDMI-CEC, and the audio setup. To test the Chromecast's own
volume, select Chromecast under **Set up remote buttons → Volume control**.
[Google support](https://support.google.com/chromecast/answer/10094150)

List saved devices with `GET /api/devices`. Each entry includes its `ip`,
`alias`, `paired_at`, and control `state`. Include an optional `alias` in
`POST /api/pairing` to save it when pairing succeeds. Change it with
`PATCH /api/devices/192.168.1.38` and a JSON body such as
`{"alias":"Living room"}`. Use `{"alias":""}` to clear it. Aliases may contain
up to 48 characters. To test the control channel without pressing
a key, send `POST /api/connect` with `{"ip":"192.168.1.38"}`. Use
`DELETE /api/devices/192.168.1.38` to remove that pairing from gocast-tv. Removal
closes its control connection and affects only the specified address.

The device registry is `DATA_DIR/devices.json` and the credentials are in
`DATA_DIR/identity/`. Keep both when migrating an installation. A legacy
`DATA_DIR/device.json` is imported automatically the first time the registry
is opened. gocast-tv uses the Chromecast's IP address as its identifier. Give each
device a DHCP reservation if possible. If an address changes, pair the new
address and forget the old entry.

## Deploy on 64-bit Raspberry Pi OS

Build the ARM64 image on the Mac and load it on the Raspberry Pi.

```sh
docker buildx build --platform linux/arm64 -t gocast-tv:local --load .
docker save gocast-tv:local | ssh user@raspberry docker load
```

With `compose.yaml` on the Raspberry Pi, set `GOCAST_TV_BIND_IP` in `.env` to its
LAN address and start the service.

```sh
docker compose up -d --no-build
docker compose logs
```

LAN devices can open `http://<Raspberry Pi IP>:8080`. Compose binds to loopback
by default. The API has no authentication and accepts RFC1918 IPv4 destinations
on the two fixed ports. Limit access to a trusted LAN and, where appropriate, use
a firewall to restrict outbound traffic to the Chromecast subnet.

The container runs `certgen` as UID 10001 and stores data on a named volume.
To verify persistence, send a key after `docker compose restart` or
`docker compose up -d --no-build --force-recreate`. An incomplete or invalid
identity causes the initializer to exit before the server starts.
`docker compose down -v` removes the volume and the identity.

If you are upgrading an existing deployment, use the same Compose project
name and volume. The service is now called `gocast-tv`. Run Compose with
`--remove-orphans` on the first update to replace the old service container
while keeping its data. Existing `GOTV_IMAGE` and `GOTV_BIND_IP` settings
remain valid as fallbacks for the new `GOCAST_TV_*` names.

### Deploy a published image

Set `GOCAST_TV_IMAGE=ghcr.io/lucasmenendez/gocast-tv:<version>` in the Raspberry Pi's
`.env` file, using a published version such as `v0.1.0`. Leave `GOCAST_TV_BIND_IP`
set to the Pi's LAN address and run:

```sh
docker compose pull
docker compose up -d --no-build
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

`certgen -data-dir` overrides `DATA_DIR`. The command reuses valid existing
credentials.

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
generate the Go bindings in `internal/remote/protocol/` automatically. See the [third-party
notices](THIRD_PARTY_NOTICES.md) for the schema revisions.

Project code is licensed under [AGPL v3](LICENSE).

## CI and releases

CI checks Go formatting, modules, race tests, JavaScript syntax, vulnerabilities,
and container startup on pull requests and pushes to `main`. Dependabot checks
Go modules, GitHub Actions, and Docker bases weekly. Dependency review runs in
public repositories. For a private repository with GitHub Code Security or
GitHub Advanced Security enabled, set the Actions variable
`ENABLE_DEPENDENCY_REVIEW=true`.

A push of a version tag such as `v1.2.3` runs CI, publishes the
`linux/amd64` and `linux/arm64` image under `ghcr.io/lucasmenendez/gocast-tv`,
and smoke-tests the published image on both architectures. The workflow then
creates a GitHub Release with `certgen` and `gocast-tv` archives for
Linux and macOS (amd64 and arm64) and a `SHA256SUMS` file. The image includes
provenance and an SBOM. Stable tags update `latest`. A tag such as
`v1.2.3-rc.1` publishes a prerelease with its own image tag.

The workflow uses the repository's `GITHUB_TOKEN`. If a package already exists
in GHCR, grant the repository Actions access to that package.
