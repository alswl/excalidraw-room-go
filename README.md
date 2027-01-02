# Excalidraw Collaboration Server (Go)

[excalidraw-room](https://github.com/excalidraw/excalidraw-room) is Excalidraw's
official collaboration server (Node.js/Socket.IO, a reference example) that
enables real-time multi-user drawing. This project reimplements it in Go as a
single static binary — same `excalidraw-room` Socket.IO protocol, lighter and
easier to deploy.

```mermaid
flowchart LR
  Client[Excalidraw Client] --> HTTP[HTTP Server]
  HTTP --> SocketIO[Socket.IO /socket.io/]
  HTTP --> API[HTTP: / /health /ready]
  HTTP --> Static[Static Files]
```

## Native drawing CLI

`excalidraw-cli` creates and joins Excalidraw collaboration rooms, queries and
edits drawings, and exports Excalidraw JSON, PNG, and SVG. The Go CLI supports
macOS and Linux on amd64 and arm64. Its local session uses a Unix socket.

- [CLI guide](docs/agent-cli-core.md) covers room setup, command examples, and
  machine-readable output.
- [Excalidraw CLI Skill](https://github.com/alswl/excalidraw-collaboration/blob/master/skills/excalidraw-cli/SKILL.md)
  provides the agent workflow and lives in the collaboration repository.

### Install the latest stable release

```sh
curl -fsSL https://raw.githubusercontent.com/alswl/excalidraw-room-go/master/install.sh | sh
```

The installer checks the archive against the SHA-256 manifest from the same
release and installs to `$XDG_BIN_HOME` or `~/.local/bin`. Add that directory
to your `PATH` if needed, then run `excalidraw-cli --version`.

Set `EXCALIDRAW_CLI_VERSION` and `EXCALIDRAW_CLI_INSTALL_DIR` on the `sh`
side of the pipe to pin a release and choose a directory.

```sh
curl -fsSL https://raw.githubusercontent.com/alswl/excalidraw-room-go/master/install.sh |
  EXCALIDRAW_CLI_VERSION=v0.2.0 EXCALIDRAW_CLI_INSTALL_DIR="$HOME/bin" sh
```

### Install from source

Install from the current `master` with Go 1.26.5 or later. Substitute a commit
SHA for `master` to pin a revision.

```sh
go install github.com/alswl/excalidraw-room-go/cmd/excalidraw-cli@master
excalidraw-cli --version
```

Go installs the binary into `GOBIN`, or into `$(go env GOPATH)/bin` if `GOBIN`
is unset. Add that directory to your `PATH`.

### Download and verify a release binary

Download both `checksums.txt` and the matching
`excalidraw-cli-<tag>-<os>-<arch>.tar.gz` from the same
[GitHub Release](https://github.com/alswl/excalidraw-room-go/releases). Use
`darwin` for macOS and `linux` for Linux. Choose `amd64` for 64-bit Intel/AMD
or `arm64` for Apple Silicon and 64-bit Arm Linux.

In the download directory, set `archive` to the exact filename. Verify the
matching checksum before unpacking and running the binary.

```sh
archive='excalidraw-cli-<tag>-<os>-<arch>.tar.gz'
awk -v archive="$archive" '$2 == archive' checksums.txt |
  shasum -a 256 -c - &&
  tar -xzf "$archive" &&
  ./excalidraw-cli --version
```

Move the verified `excalidraw-cli` binary to a directory on your `PATH`.

## Run

```sh
go run ./cmd/server
```

The server listens on `:8080` by default.

## Configuration

| Environment variable | Default | Description |
| --- | --- | --- |
| `PORT` | `8080` | HTTP port (1–65535) |
| `CORS_ORIGIN` | `*` | Allowed Socket.IO origin |
| `PUBLIC_DIR` | `public` | Static asset directory |
| `MAX_HTTP_BUFFER_SIZE` | `5242880` | Max bytes per Socket.IO message (5MB; raise for very large scenes) |

Use `.env.example` as a configuration reference.

Set a specific `CORS_ORIGIN` to the browser application's origin, including its
scheme, host, and port if non-default. For an app at
`https://draw.example.com:8443` using a relay at `https://relay.example.com`, set
`CORS_ORIGIN=https://draw.example.com:8443`. After the Socket.IO Go v3 upgrade,
this setting applies to both HTTP polling and WebSocket handshakes. Check that
the value in your existing deployment matches the origin users open in their
browsers.

## Endpoints

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/` | Service status text |
| `GET` | `/health` | Liveness probe |
| `GET` | `/ready` | Readiness probe |
| `GET` | `/*` | Files in `PUBLIC_DIR` |
| Socket.IO | `/socket.io/` | Excalidraw realtime collaboration |

## Development

```sh
make test
make vet
make build
```

Docker:

```sh
docker build -t excalidraw-room-go .
docker run --rm -p 8080:8080 excalidraw-room-go

# Pre-built image on Docker Hub: https://hub.docker.com/r/alswl/excalidraw-room-go
docker run --rm -p 8080:8080 alswl/excalidraw-room-go:latest
```
