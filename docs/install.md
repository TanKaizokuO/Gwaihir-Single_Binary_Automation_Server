# Install

Gwaihir is early and unreleased. There is no download yet, and these steps have
not been tried from start to finish. The commands of the `gwaihir` program
follow the project plan and may differ in your version.

At the time of writing, the web screens for scenarios, credentials, settings and
for making or editing agents are not built yet. Where these guides say "in
Settings", they mean the planned screen.

## Build from source

You need Go 1.26.12 or newer.

```sh
git clone https://github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server.git
cd Gwaihir-Single_Binary_Automation_Server
CGO_ENABLED=0 go build -trimpath -tags timetzdata -o gwaihir ./cmd/gwaihir
```

`-tags timetzdata` builds the time zone data into the program.

`./packaging/release.sh` builds archives for Linux (amd64, arm64, armv7),
macOS (amd64, arm64) and Windows (amd64) into `dist/`, with `SHA256SUMS`. Only
Linux is planned to be tested first; treat the macOS and Windows builds as
untried.

## Release archives

When releases exist, check the download before you use it:

```sh
sha256sum --ignore-missing -c SHA256SUMS
```

Signing is not set up yet. A checksum from the same place as the file only shows
that the download is complete, not who made it.

## First start

```sh
./gwaihir serve --data ./data
```

The server listens on `127.0.0.1:3000`. On the first start it prints a one-time
setup link. Open it and set the admin name and a password of at least 10
characters. Without the link nobody can create the account.

Settings come from flags, then `GWAIHIR_*` environment variables, then the
Settings screen.

## systemd, for your own user

```sh
install -D -m 0755 gwaihir ~/.local/bin/gwaihir
install -D -m 0644 packaging/systemd/gwaihir.user.service ~/.config/systemd/user/gwaihir.service
systemctl --user daemon-reload
systemctl --user enable --now gwaihir
journalctl --user -u gwaihir    # the setup link
```

Data is kept in `~/.local/share/gwaihir`. To keep the server running after you
log out: `loginctl enable-linger`.

## systemd, for the whole machine

```sh
sudo install -m 0755 gwaihir /usr/local/bin/gwaihir
sudo useradd --system --home-dir /var/lib/gwaihir --shell /usr/sbin/nologin gwaihir
sudo install -m 0644 packaging/systemd/gwaihir.service /etc/systemd/system/gwaihir.service
sudo systemctl daemon-reload
sudo systemctl enable --now gwaihir
sudo journalctl -u gwaihir      # the setup link
```

Data is kept in `/var/lib/gwaihir`. In a release archive the unit files are in
`systemd/`.

## Container

No image is published. Build your own:

```sh
docker build -t gwaihir .
docker run -d --name gwaihir -p 127.0.0.1:3000:3000 -v gwaihir-data:/data gwaihir
docker logs gwaihir             # the setup link
```

The image runs as user 65532. If you mount a folder of the host on `/data`,
that user must be able to write to it. The image holds no shell.

## Missed runs

If the machine sleeps or the server is stopped, a schedule that was missed runs
once after the server is back, not once for every time it was missed.

## Upgrades

Stop the server, make a [backup](backup.md), replace the program and start it.
Before a database upgrade Gwaihir copies the database in the data folder. An
older version refuses a database from a newer one.

## Reaching it from another machine

The program serves plain HTTP. Keep it on `127.0.0.1` and put a reverse proxy
with TLS in front of it. See [security](security.md).
