---
title: Install
description: Install Pinion from the release binaries, Docker, Docker Compose or the source, run it as a systemd, Windows or launchd service, and upgrade or remove it.
---

Pinion is a single binary (`pinion`, or `pinion.exe` on Windows) that is both the server and the client. It is written with the Go standard library only, so it needs no shared libraries or runtime. This page covers every way to install it, the settings for running it like a production service, and how to upgrade and uninstall it. To simply try it out, start with the [Quickstart](/quickstart/).

## Choose a method

| Method | Best for |
|---|---|
| [Release binaries](#use-the-release-binaries) | Installing directly on a Linux, macOS or Windows machine |
| [Docker](#run-with-docker) | Containers, CI and test environments |
| [Docker Compose](#run-with-docker-compose) | Managing the container with a configuration file |
| [Build from source](#build-from-source) | Trying unreleased changes, or platforms without a release build |

The releases ship six builds:

| OS | CPU | File |
|---|---|---|
| Linux | amd64 (x86_64) | `pinion_{{version}}_linux_amd64.tar.gz` |
| Linux | arm64 (aarch64) | `pinion_{{version}}_linux_arm64.tar.gz` |
| macOS | amd64 (Intel) | `pinion_{{version}}_darwin_amd64.tar.gz` |
| macOS | arm64 (Apple silicon) | `pinion_{{version}}_darwin_arm64.tar.gz` |
| Windows | amd64 | `pinion_{{version}}_windows_amd64.zip` |
| Windows | arm64 | `pinion_{{version}}_windows_arm64.zip` |

Each archive contains one directory with the same name (for example `pinion_{{version}}_linux_amd64/`). It holds the binary, the licenses (`LICENSE-MIT`, `LICENSE-APACHE`) and `README.md`.

> [!NOTE]
> {{version}} is a release candidate for 1.0. Versions with a suffix such as `-rc.N` are published as GitHub pre-releases and do not move the `latest` image tag. Always name the version explicitly.

## Use the release binaries

The files are on the [GitHub releases](https://github.com/paps-jp/pinion/releases) page. After downloading, verify the checksum as described in the next section.

### Linux

1. Download and extract the archive. On arm64 machines, replace `amd64` with `arm64`.

   ```sh
   curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_linux_amd64.tar.gz
   tar -xzf pinion_{{version}}_linux_amd64.tar.gz
   ```

2. Copy the whole folder to `/usr/local/lib/pinion` and link the command into your PATH. Keep the files together: text search needs `pinion-search-text` and `plugins/` next to `pinion` (the server follows the link to find them).

   ```sh
   sudo mkdir -p /usr/local/lib/pinion /usr/local/bin
   sudo cp -R pinion_{{version}}_linux_amd64/. /usr/local/lib/pinion/
   sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion
   ```

3. Print the version to check that it runs.

   ```sh
   pinion version
   ```

   ```text
   pinion {{version}} (commit 45cccea, go1.27.0, linux/amd64, on-disk format v3)
   ```

   `on-disk format` is the version of the data format this build writes.

### macOS

1. Use `darwin_arm64` on Apple silicon and `darwin_amd64` on Intel Macs. As on Linux, the whole folder goes to `/usr/local/lib/pinion` so that text search finds its plugin.

   ```sh
   curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_darwin_arm64.tar.gz
   tar -xzf pinion_{{version}}_darwin_arm64.tar.gz
   sudo mkdir -p /usr/local/lib/pinion /usr/local/bin
   sudo cp -R pinion_{{version}}_darwin_arm64/. /usr/local/lib/pinion/
   sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion
   pinion version
   ```

> [!TIP]
> When a file was downloaded with a browser, macOS may refuse to run it because the developer cannot be verified. After checking the file, remove the download mark with `sudo xattr -dr com.apple.quarantine /usr/local/lib/pinion`. Files downloaded with `curl` do not get this mark.

To keep the server running at boot, see [Run as a launchd service on macOS](#run-as-a-launchd-service-on-macos).

### Windows

Run this in PowerShell:

```powershell
irm https://paps-jp.github.io/pinion/install.ps1 | iex
```

The script downloads the newest release for your PC (amd64 or arm64), checks it against the release's `SHA256SUMS`, installs `pinion.exe` with the bundled text search plugin and adds the folder to PATH:

| Run as | Folder | PATH |
|---|---|---|
| your user | `%LOCALAPPDATA%\Programs\pinion` | yours |
| administrator | `C:\Program Files\Pinion` | every user's |

Run it again to upgrade; as administrator, it also stops and restarts the [Pinion services](#run-as-a-windows-service) that run from the folder. To choose the release or the folder, set `$env:PINION_VERSION = "{{version}}"` or `$env:PINION_INSTALL_DIR = "D:\Tools\pinion"` first. To read the script before running it, save it with `irm https://paps-jp.github.io/pinion/install.ps1 -OutFile install.ps1`, then run `.\install.ps1 -Version {{version}}` (also `-Dir DIR` and `-NoPath`).

Open a new PowerShell window and check that it runs:

```powershell
pinion version
```

To install by hand, extract the zip (`windows_arm64` on arm64 PCs) and copy the **whole folder's contents**, not only `pinion.exe`: text search needs `pinion-search-text.exe` and `plugins\` next to it.

```powershell
Invoke-WebRequest -Uri https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_windows_amd64.zip -OutFile pinion_{{version}}_windows_amd64.zip
Expand-Archive pinion_{{version}}_windows_amd64.zip -DestinationPath .
$dir = "$env:LOCALAPPDATA\Programs\pinion"
New-Item -ItemType Directory -Force $dir | Out-Null
Copy-Item .\pinion_{{version}}_windows_amd64\* $dir -Recurse -Force
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$dir", "User")
```

See [Windows notes](#windows-notes) for details that are specific to Windows.

## Verify the checksum

Every release has a `SHA256SUMS` file with the SHA-256 of each archive. Use it to make sure the download is complete and has not been replaced.

1. Download `SHA256SUMS` from the same release.

   ```sh
   curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/SHA256SUMS
   ```

2. Check the archive in the directory where you downloaded it.

   - Linux:

     ```sh
     sha256sum --check --ignore-missing SHA256SUMS
     ```

   - macOS:

     ```sh
     grep _darwin_arm64.tar.gz SHA256SUMS | shasum -a 256 -c
     ```

   - Windows (PowerShell):

     ```powershell
     $file = "pinion_{{version}}_windows_amd64.zip"
     $expected = (Select-String -Path SHA256SUMS -Pattern $file -SimpleMatch).Line.Split(" ")[0]
     $actual = (Get-FileHash $file -Algorithm SHA256).Hash.ToLower()
     if ($actual -eq $expected) { "OK" } else { "MISMATCH" }
     ```

3. A matching file is reported with `OK` after its name (the Windows example prints only `OK`).

   ```text
   pinion_{{version}}_linux_amd64.tar.gz: OK
   ```

> [!WARNING]
> Do not use a file reported as `FAILED` or `MISMATCH`. If a fresh download still does not match, report it in a [GitHub issue](https://github.com/paps-jp/pinion/issues).

## Run with Docker

The container image is published as `ghcr.io/paps-jp/pinion:{{version}}`, and the same image is on Docker Hub as `papsjp/pinion:{{version}}`. It is a multi-architecture image for linux/amd64 and linux/arm64.

The image is built as follows (see the [Dockerfile](https://github.com/paps-jp/pinion/blob/main/Dockerfile)):

| Item | Value |
|---|---|
| Base image | `gcr.io/distroless/static-debian12:nonroot` (a minimal image without a shell or package manager) |
| User | `nonroot` (UID and GID 65532) |
| Binary | `/usr/bin/pinion` |
| ENTRYPOINT / CMD | `["/usr/bin/pinion"]` / `["server", "/data"]` |
| Data | `/data` (VOLUME) |
| Configuration directory | `/home/nonroot/.pinion` (`PINION_CONFIG_DIR`) |
| Exposed ports | `9000` (S3 API) and `9001` (Web Console) |
| Health check | `pinion wait --timeout 2s http://127.0.0.1:9000` every 5 seconds |

Because the ENTRYPOINT is `pinion`, anything after the image name in `docker run` is a `pinion` subcommand, in the same `server /data` form as the MinIO image.

### Start a container

1. Choose the root credentials and start the container. Data goes to the named volume `pinion-data`.

   ```sh
   docker run -d --name pinion \
     -p 9000:9000 -p 9001:9001 \
     -e PINION_ROOT_USER=admin \
     -e PINION_ROOT_PASSWORD='change-me-to-a-long-secret' \
     -v pinion-data:/data \
     ghcr.io/paps-jp/pinion:{{version}}
   ```

2. Check the startup banner.

   ```sh
   docker logs pinion
   ```

   ```text
   Pinion {{version}}  (S3 compatible, MinIO compatible)
     S3 API     : http://127.0.0.1:9000
     Console    : http://127.0.0.1:9001
     Data       : /data
     Root user  : admin
     Credentials: environment
     Health     : http://127.0.0.1:9000/minio/health/ready
     Protection : level 0 - single drive, no redundancy: a disk failure loses data
     Next step  : pinion mb local/my-bucket   (alias "local" points to this server)
   ```

   The URLs are seen from inside the container. From the host, use the ports published with `-p` (`http://localhost:9000` and `http://localhost:9001` in this example).

3. Use the CLI inside the container. The server registered the alias `local` there at startup.

   ```sh
   docker exec pinion pinion mb local/photos
   docker exec pinion pinion ls local
   ```

The MinIO variable names (`MINIO_ROOT_USER`, `MINIO_ROOT_PASSWORD` and so on) work too. All variables are listed in the [environment variable reference](/reference/environment/).

### Keep the credentials and the data

> [!WARNING]
> Without `PINION_ROOT_USER` and `PINION_ROOT_PASSWORD`, the server generates a key and saves it in `/home/nonroot/.pinion/credentials.json` inside the container. That directory is not a volume, so recreating the container generates a different key. IAM data such as users is stored in `/data`, encrypted with a key derived from the root credentials, and becomes unreadable when the root key changes. In production, pass the credentials as environment variables, or mount a volume at `/home/nonroot/.pinion` as well.

When you bind-mount a host directory, make it writable for UID 65532:

```sh
sudo mkdir -p /srv/pinion/data
sudo chown -R 65532:65532 /srv/pinion/data
docker run -d --name pinion -p 9000:9000 -p 9001:9001 \
  -e PINION_ROOT_USER=admin -e PINION_ROOT_PASSWORD='change-me-to-a-long-secret' \
  -v /srv/pinion/data:/data \
  ghcr.io/paps-jp/pinion:{{version}}
```

Named volumes take the owner of `/data` from the image, so they need no extra step.

Data written by a server that ran as root (the binary started by root, or a container started with `--user 0:0`) cannot be opened by the image's user. The server then stops at startup with `permission denied`, names the file and its owner, and suggests the two fixes: start the container as the owner of the data (`--user 0:0`), or stop it and give the data to UID 65532 (`sudo chown -R 65532:65532 /srv/pinion/data`).

### Development and tests

With `--dev`, the credentials are fixed to `pinionadmin` / `pinionadmin` and fsync (forcing writes to disk) is skipped for speed. In CI, `PINION_BUCKETS` creates buckets at startup.

```sh
docker run --rm -p 9000:9000 -e PINION_BUCKETS=artifacts,cache \
  ghcr.io/paps-jp/pinion:{{version}} server --dev /data
```

For GitHub Actions, see [CI](/ci/).

### Health check

The image's health check runs `pinion wait local` inside the container. The server points the `local` alias at itself once it is ready, with its scheme, port and address, so the check works with TLS (HTTPS), a cluster certificate or another `--address` port. When `docker ps` shows `(healthy)` in the `STATUS` column, the server is ready.

> [!CAUTION]
> With `--no-alias`, or when the configuration directory already has a `local` alias for another server, the built-in health check keeps failing. The image has no shell, so `docker run --health-cmd` does not work. Override `healthcheck.test` in Docker Compose with the `CMD` form instead, for example `["CMD", "/usr/bin/pinion", "wait", "--insecure", "--timeout", "2s", "https://127.0.0.1:9000"]`.

### Build the image yourself

Run `docker build` at the repository root. The build stage cross-compiles for the target CPU, so `docker buildx` can build multi-architecture images as well.

```sh
docker build -t pinion .
docker run -p 9000:9000 -p 9001:9001 -e PINION_ROOT_USER=admin -e PINION_ROOT_PASSWORD=change-me-please pinion server /data
```

## Run with Docker Compose

1. Create `compose.yaml` with the following content. It keeps both the credentials and the data in volumes.

   ```yaml
   services:
     pinion:
       image: ghcr.io/paps-jp/pinion:{{version}}
       command: ["server", "/data"]
       ports:
         - "9000:9000"
         - "9001:9001"
       environment:
         PINION_ROOT_USER: admin
         PINION_ROOT_PASSWORD: ${PINION_ROOT_PASSWORD:?set PINION_ROOT_PASSWORD}
         PINION_TRASH_DEFAULT: 7d
       volumes:
         - pinion-data:/data
         - pinion-config:/home/nonroot/.pinion
       restart: unless-stopped

   volumes:
     pinion-data:
     pinion-config:
   ```

   `PINION_TRASH_DEFAULT: 7d` keeps deleted and overwritten data for 7 days in every new bucket (see [Protect data](/data-protection/)). Remove it if you do not want that.

2. Put the password in a `.env` file next to `compose.yaml`; Compose reads it automatically.

   ```ini
   PINION_ROOT_PASSWORD=change-me-to-a-long-secret
   ```

3. Start the service and check it.

   ```sh
   docker compose up -d
   docker compose ps
   docker compose exec pinion pinion ls local
   ```

To spread data over four drives (erasure coding), mount four volumes and set `command` to `["server", "/data{1...4}"]`. See [Distributed setup](/distributed/).

## Build from source

You need Go 1.27 or later. Pinion has no external dependencies (apart from those used by tests), so the build works offline.

```sh
git clone https://github.com/paps-jp/pinion.git
cd pinion
go build -o pinion ./cmd/pinion
./pinion version
```

On Windows, use `go build -o pinion.exe ./cmd/pinion`. Set `GOOS` and `GOARCH` to build for another platform (for example `GOOS=linux GOARCH=arm64 go build -o pinion ./cmd/pinion`).

Such a build reports the commit as `unknown`. To embed the commit as the release builds do, add `-ldflags`:

```sh
go build -trimpath -ldflags "-s -w -X github.com/paps-jp/pinion/internal/version.Commit=$(git rev-parse --short HEAD)" -o pinion ./cmd/pinion
```

## Run as a systemd service on Linux

To start the server at boot and restart it when it fails, run it as a systemd service. This example runs it as a dedicated user `pinion` and keeps the data in `/var/lib/pinion`.

1. Install Pinion into `/usr/local/lib/pinion`, with the command `/usr/local/bin/pinion` (see [Linux](#linux)).

2. Create the user and the data directory.

   ```sh
   sudo useradd --system --home-dir /var/lib/pinion --shell /usr/sbin/nologin pinion
   sudo install -d -o pinion -g pinion -m 750 /var/lib/pinion /var/lib/pinion/data
   ```

3. Create the environment file `/etc/pinion/pinion.env`. It holds the password, so only root and the `pinion` group may read it.

   ```sh
   sudo install -d -m 755 /etc/pinion
   sudo install -m 640 -o root -g pinion /dev/null /etc/pinion/pinion.env
   sudoedit /etc/pinion/pinion.env
   ```

   ```ini
   # Root credentials (password of 8 or more characters, e.g. from openssl rand -base64 24)
   PINION_ROOT_USER=admin
   PINION_ROOT_PASSWORD=replace-with-a-long-random-secret
   # Data location and CLI configuration directory
   PINION_VOLUMES=/var/lib/pinion/data
   PINION_CONFIG_DIR=/var/lib/pinion/config
   # Listen addresses (same as the defaults)
   PINION_ADDRESS=:9000
   PINION_CONSOLE_ADDRESS=:9001
   # For TLS, point to the directory with public.crt and private.key
   # PINION_CERTS_DIR=/etc/pinion/certs
   ```

4. Create the unit file `/etc/systemd/system/pinion.service`.

   ```ini
   [Unit]
   Description=Pinion object storage (S3 compatible)
   Documentation=https://github.com/paps-jp/pinion
   Wants=network-online.target
   After=network-online.target

   [Service]
   Type=simple
   User=pinion
   Group=pinion
   EnvironmentFile=/etc/pinion/pinion.env
   ExecStart=/usr/local/bin/pinion server
   Restart=on-failure
   RestartSec=5s
   LimitNOFILE=65536
   NoNewPrivileges=true
   ProtectSystem=full
   PrivateTmp=true

   [Install]
   WantedBy=multi-user.target
   ```

5. Enable and start the service, then check it.

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now pinion
   systemctl status pinion
   journalctl -u pinion -f
   ```

   The log starts with the startup banner (`S3 API`, `Console`, `Data` and so on). Because the credentials come from the environment, `Credentials` shows `environment` and the password is not printed.

6. On an administrator's machine, register an alias and use it.

   ```sh
   pinion alias set prod http://127.0.0.1:9000 admin 'replace-with-a-long-random-secret'
   pinion status prod
   ```

> [!NOTE]
> `systemctl stop` sends SIGTERM. Pinion waits up to 10 seconds for requests in progress, then exits. fsync is on by default outside dev mode (`PINION_FSYNC=0` turns it off, which is not recommended because a power failure can then lose data).

For several drives, write `PINION_VOLUMES=/mnt/disk{1...4}/pinion`. For TLS, metrics and logging, see [Operations](/operations/).

## Run as a Windows service

`pinion service` registers the server as a Windows service. It starts at boot without anyone signing in, and Windows restarts it when it fails (after 5 seconds, then 5 seconds, then 30 seconds). Run these commands in PowerShell opened with **Run as administrator**.

1. Install Pinion for every user (into `C:\Program Files\Pinion`, on the system PATH; see [Windows](#windows)). The service runs the files where they are.

   ```powershell
   irm https://paps-jp.github.io/pinion/install.ps1 | iex
   ```

2. Install the service. Arguments after the service's own flags go to `pinion server`; here the data goes to `D:\pinion-data`. Without a data path it goes to `C:\ProgramData\pinion\data`.

   ```powershell
   pinion service install D:\pinion-data
   ```

   The service runs as LocalSystem. Its folder `C:\ProgramData\pinion` holds the settings file, the log, the generated credentials and the CLI configuration; only SYSTEM and Administrators may open it.

3. To choose the root user and password, write them to `C:\ProgramData\pinion\pinion.env` before the first start (one `KEY=VALUE` per line). Any setting of `pinion server` can go there, for example `PINION_ADDRESS` or `PINION_PLUGINS_DIR`. Without the file, the server generates credentials into `C:\ProgramData\pinion\credentials.json`.

   ```ini
   PINION_ROOT_USER=admin
   PINION_ROOT_PASSWORD=replace-with-a-long-random-secret
   ```

4. Start the service and check it.

   ```powershell
   pinion service start
   pinion service status
   Get-Content C:\ProgramData\pinion\pinion.log -Tail 20 -Wait
   ```

   When the server cannot start (a port in use, a drive missing), `pinion service start` prints the end of the log. The log is moved to `pinion.log.1` at 32 MiB.

   The service does not register the `local` alias. Register it for your own user:

   ```powershell
   pinion alias set local http://127.0.0.1:9000 admin 'replace-with-a-long-random-secret'
   ```

5. Let other computers reach it. Windows Defender Firewall does not ask for a service, so allow the ports yourself:

   ```powershell
   New-NetFirewallRule -DisplayName Pinion -Direction Inbound -Protocol TCP -LocalPort 9000,9001 -Action Allow
   ```

| Command | What it does |
|---|---|
| `pinion service install [--name pinion] [--config-dir DIR] [--manual] [SERVER ARGS...]` | Register the service (`--manual`: do not start at boot) |
| `pinion service start` / `stop` | Start, or stop and wait until it has stopped |
| `pinion service status` | State, process, start mode, command line and the folder |
| `pinion service uninstall` | Stop and remove the service; the folder and the data are kept |

`--name` runs several servers side by side, each with its own folder (`C:\ProgramData\NAME`) and its own ports. To change the arguments, run `pinion service uninstall` and install again; the data stays. `services.msc` and `Get-Service pinion` show the service too.

## Run as a launchd service on macOS

To start the server at boot, before anyone signs in, and restart it when it fails, run it as a launchd daemon. This example keeps everything in `/usr/local/var/pinion` and runs the server as one account of the Mac.

1. Install Pinion into `/usr/local/lib/pinion`, with the command `/usr/local/bin/pinion` (see [macOS](#macos)).

2. Choose the account that runs the server (here your own; a separate standard account, made in System Settings → Users & Groups, keeps the data apart from your files) and create its folders.

   ```sh
   PINION_USER=$(whoami)
   sudo mkdir -p /usr/local/var/pinion/data /usr/local/var/pinion/config
   sudo chown -R "$PINION_USER" /usr/local/var/pinion
   sudo chmod 700 /usr/local/var/pinion
   ```

3. To choose the root user and password, write them to `credentials.json` in the configuration folder before the first start. Do not put them in the plist: files in `/Library/LaunchDaemons` are readable by every user. Without this file, the server generates one at the first start.

   ```sh
   sudo -u "$PINION_USER" sh -c 'umask 077; cat > /usr/local/var/pinion/config/credentials.json' <<'EOF'
   {"accessKey": "admin", "secretKey": "replace-with-a-long-random-secret"}
   EOF
   ```

4. Create the daemon's plist. The server writes its log to `/usr/local/var/pinion/pinion.log`.

   ```sh
   sudo tee /Library/LaunchDaemons/io.github.paps-jp.pinion.plist >/dev/null <<EOF
   <?xml version="1.0" encoding="UTF-8"?>
   <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
   <plist version="1.0">
   <dict>
     <key>Label</key><string>io.github.paps-jp.pinion</string>
     <key>ProgramArguments</key>
     <array>
       <string>/usr/local/bin/pinion</string>
       <string>server</string>
       <string>--no-alias</string>
       <string>/usr/local/var/pinion/data</string>
     </array>
     <key>UserName</key><string>$PINION_USER</string>
     <key>EnvironmentVariables</key>
     <dict>
       <key>PINION_CONFIG_DIR</key><string>/usr/local/var/pinion/config</string>
     </dict>
     <key>RunAtLoad</key><true/>
     <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
     <key>ThrottleInterval</key><integer>5</integer>
     <key>SoftResourceLimits</key><dict><key>NumberOfFiles</key><integer>65536</integer></dict>
     <key>StandardOutPath</key><string>/usr/local/var/pinion/pinion.log</string>
     <key>StandardErrorPath</key><string>/usr/local/var/pinion/pinion.log</string>
   </dict>
   </plist>
   EOF
   sudo chown root:wheel /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   sudo chmod 644 /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   plutil -lint /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   ```

   Other settings of `pinion server` go into `EnvironmentVariables` as well, for example `PINION_ADDRESS`. `KeepAlive` restarts the server when it exits with an error or crashes, not when it is stopped.

5. Start the daemon and check it.

   ```sh
   sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   sudo launchctl print system/io.github.paps-jp.pinion | grep -E 'state|pid|last exit'
   tail -f /usr/local/var/pinion/pinion.log
   ```

6. Register the alias for your own user (the daemon does not, `--no-alias`), and, when the macOS firewall is on, let other computers in.

   ```sh
   pinion alias set local http://127.0.0.1:9000 admin 'replace-with-a-long-random-secret'
   sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add /usr/local/lib/pinion/pinion
   sudo /usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp /usr/local/lib/pinion/pinion
   ```

| Command | What it does |
|---|---|
| `sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.paps-jp.pinion.plist` | Start (and start at boot from now on) |
| `sudo launchctl bootout system/io.github.paps-jp.pinion` | Stop (the server gets SIGTERM; it starts again at the next boot) |
| `sudo launchctl kickstart -k system/io.github.paps-jp.pinion` | Restart |
| `sudo launchctl print system/io.github.paps-jp.pinion` | State, process and last exit code |

To change the arguments, stop the daemon, edit the plist and start it again. To remove it, stop it and delete the plist.

## Windows notes

- The configuration directory is `%USERPROFILE%\.pinion` (for example `C:\Users\you\.pinion`). Data goes to `%USERPROFILE%\.pinion\data` by default.
- By default the server listens on every network, so Windows Defender Firewall may ask for permission the first time. To use it only on this PC, run `pinion server --address 127.0.0.1:9000 --console-address 127.0.0.1:9001`.
- To keep the server running without anyone signed in, run it as a service ([Run as a Windows service](#run-as-a-windows-service)).
- Ctrl+C stops the server.
- When the CLI takes a local file, a path with a drive letter (`C:\photos\cat.jpg`) or one starting with `.` (`.\cat.jpg`) is always read as local.
- The temporary data of `pinion server --dev` goes under `%TEMP%` and is deleted on exit.

## Where files live

These are the default locations. `~` is the home directory on Linux and macOS and `%USERPROFILE%` on Windows. The environment variable `PINION_CONFIG_DIR` moves the configuration directory (`~/.pinion`).

| Path | Contents | How to change it |
|---|---|---|
| `~/.pinion/data` | Object data (when no drive is given on the command line) | `pinion server DIR`, `PINION_VOLUMES` |
| `<data>/.pinion.sys/` | Internal data such as IAM (users, policies) and bucket settings; IAM data is stored encrypted | Follows the data location |
| `~/.pinion/credentials.json` | Generated root credentials (mode 0600); not used with credentials from the environment or with `--dev` | `PINION_ROOT_USER`, `PINION_ROOT_PASSWORD` |
| `~/.pinion/config.json` | CLI aliases (`pinion alias`); the server registers `local` here at startup | `PINION_CONFIG_DIR`, `--no-alias` |
| `~/.pinion/certs/` | `public.crt` and `private.key`, used for TLS automatically when present | `--certs-dir`, `PINION_TLS_CERT`, `PINION_TLS_KEY` |
| `~/.pinion/certs-dev/` | Self-signed development certificate created by `--tls` | none |
| `~/.pinion/cluster/` | Cluster settings and certificates from `pinion cluster init` / `join` | `--cluster-dir`, `PINION_CLUSTER_DIR` |
| `~/.pinion/migrate/` | Progress of `pinion migrate` (for resuming) | `--state` of `pinion migrate` |

> [!NOTE]
> In the default layout, the data (`~/.pinion/data`) is inside the configuration directory: removing `~/.pinion` removes the data too. In production, keep the data on a dedicated disk or directory.

## Upgrade

1. Read the [release notes](https://github.com/paps-jp/pinion/releases) and the [CHANGELOG](https://github.com/paps-jp/pinion/blob/main/CHANGELOG.md) for data format changes and other notes.

2. Back up the configuration and the data. IAM and bucket settings can be exported to one file encrypted with a passphrase:

   ```sh
   export BACKUP_PASS='a-long-passphrase'
   pinion admin backup-config prod --out pinion-config-backup.json --passphrase-env BACKUP_PASS
   ```

3. Stop the server, replace the files and start it again.

   ```sh
   sudo systemctl stop pinion
   sudo mkdir -p /usr/local/lib/pinion
   sudo cp -R pinion_{{version}}_linux_amd64/. /usr/local/lib/pinion/
   sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion   # replaces a pinion installed alone by older steps
   sudo systemctl start pinion
   ```

   On Windows, run the [install script](#windows) again (as administrator for a Windows service: it stops the service, replaces the files and starts it again).

   On macOS with the launchd daemon, stop it first and replace the folder rather than copying over it (macOS may refuse to run a signed executable that was rewritten in place):

   ```sh
   sudo launchctl bootout system/io.github.paps-jp.pinion
   sudo rm -rf /usr/local/lib/pinion
   sudo mkdir -p /usr/local/lib/pinion
   sudo cp -R pinion_{{version}}_darwin_arm64/. /usr/local/lib/pinion/
   sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   ```

   With Docker Compose, change the `image` tag to the new version, then run:

   ```sh
   docker compose pull
   docker compose up -d
   ```

4. Check the version and the server.

   ```sh
   pinion version
   pinion doctor prod
   ```

> [!CAUTION]
> When a new version upgrades the on-disk format, older versions cannot read the data. For example, since v1.0.0-rc.5 single drives are upgraded to format v3, and earlier builds refuse v3 drives. Going back to an older version after an upgrade is not supported, so always take a backup first. v1.0.0-rc.13 changes the format of new objects on erasure sets and, while the server runs, of single drives; see [Upgrades](/operations/#upgrades).

> [!NOTE]
> There is no documented procedure yet for rolling upgrades of a distributed setup (updating one node at a time without downtime). Stop every node, install the same version on all of them, then start them.

## Uninstall

1. Stop the server.

   - systemd:

     ```sh
     sudo systemctl disable --now pinion
     sudo rm /etc/systemd/system/pinion.service
     sudo systemctl daemon-reload
     ```

   - Windows service: `pinion service uninstall` (in an administrator PowerShell)
   - launchd on macOS: `sudo launchctl bootout system/io.github.paps-jp.pinion`, then `sudo rm /Library/LaunchDaemons/io.github.paps-jp.pinion.plist`
   - Docker: `docker rm -f pinion`
   - Docker Compose: `docker compose down`

2. Remove the program (for example `sudo rm -r /usr/local/lib/pinion /usr/local/bin/pinion`; on Windows, delete the folder and remove it from PATH).

3. Remove the data and the configuration. Move any data you still need elsewhere first.

   ```sh
   rm -rf ~/.pinion                      # default configuration directory (includes the default data)
   sudo rm -rf /var/lib/pinion /etc/pinion   # created in the systemd example
   Remove-Item -Recurse C:\ProgramData\pinion  # Windows service (PowerShell as administrator)
   sudo rm -rf /usr/local/var/pinion          # created in the launchd example
   docker volume rm pinion-data           # Docker named volume
   ```

> [!WARNING]
> Objects cannot be recovered after the data directory or volume is removed.

## Related

- [Quickstart](/quickstart/)
- [Web Console](/console/)
- [Use from clients](/client/)
- [Operations](/operations/)
- [Distributed setup](/distributed/)
- [CI](/ci/)
- [Environment variable reference](/reference/environment/)
- [CLI reference](/reference/cli/)
