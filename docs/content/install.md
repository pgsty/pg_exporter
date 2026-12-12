---
title: "Installation"
linkTitle: "Installation"
description: "Install PG Exporter from packages, release archives, containers, Pigsty, or source"
weight: 30
icon: fa-solid fa-cloud-arrow-down
categories: [Reference]
---

Use a Linux package for a systemd service, a release archive for a standalone binary, or a container for Docker and Kubernetes. [Download](/download/) has the installation commands for each platform. See [file locations](#file-layout) for the paths and permissions each method uses.

## Pigsty {#pigsty}

[Pigsty](https://pigsty.io) deploys PG Exporter with metrics storage, alert rules, and Grafana dashboards. For an existing stack, see [the service managed by Pigsty](/deploy/#pigsty). For a new stack, download Pigsty and follow its [installation guide](https://pigsty.io/docs/setup/install/).

```bash
curl -fsSL https://repo.pigsty.io/get | bash
cd ~/pigsty
```

## Release {#release}

For a pinned version, choose an RPM, DEB, or archive from the [v{{< download-version >}} release](https://github.com/pgsty/pg_exporter/releases/tag/v{{< download-version >}}). The [download page](/download/) lists each file and its SHA-256 digest. On Debian POWER, the `ppc64el` package has a filename ending in `_ppc64le.deb`.

Download `checksums.txt` from the same release. On Linux, run `sha256sum -c checksums.txt --ignore-missing` in the download directory. Each downloaded file should report `OK`. On macOS, compare `shasum -a 256 <file>` with the matching digest.

Install an RPM with `sudo dnf install ./<package>.rpm` or a DEB with `sudo apt install ./<package>.deb`. For an archive, use the [quick start](/start/#install) to install the binary and collector YAML together. Check the installed version with `pg_exporter --version`.

> [!NOTE] RPM package rename
> Since v1.4.1 the GitHub RPM has been named `pg-exporter`. It provides and obsoletes the old name `pg_exporter`. The `1.6.1-1PGSTY` repository RPM omits that replacement metadata.

## File locations {#file-layout}

Both Linux package sources install `/usr/bin/pg_exporter` and run the service as `prometheus`. Collectors are in `/etc/pg_exporter.yml`, and systemd reads the service environment from `/etc/default/pg_exporter`.

| Installation | Service unit or executable | Configuration |
|:---|:---|:---|
| GitHub RPM / DEB (`1.8.0-1`) | RPM `/usr/lib/systemd/system/pg_exporter.service`<br>DEB `/lib/systemd/system/pg_exporter.service` | Both configuration files are `0700 prometheus:prometheus`. |
| `pigsty-infra` RPM / DEB (`1.6.1-1PGSTY`) | `/usr/lib/systemd/system/pg_exporter.service` for both | Both files are `0640`. The YAML is owned by `root:prometheus`, the environment file by `root:root`. |
| Release archive | `pg_exporter` at the archive root (`pg_exporter.exe` on Windows) | `pg_exporter.yml` and `LICENSE` at the root, with templates in `package/pg_exporter.default` and `package/pg_exporter.service`. |
| Container image | `/bin/pg_exporter`, running as root by default | Mount custom collectors read-only at `/etc/pg_exporter.yml`. Pass service settings as container environment variables. |
{.full-width .wide .expand}

GitHub packages leave service enablement and startup to you. On first install, `pigsty-infra` runs `systemctl preset`, so host policy determines whether the service is enabled at boot. With either package, set `PG_EXPORTER_URL` in `/etc/default/pg_exporter`, then run `sudo systemctl enable --now pg_exporter`. See [systemd deployment](/deploy/#systemd-deployment-rpmdeb-packages).

The archive’s unit template expects `/usr/bin/pg_exporter`. If you installed the binary in `/usr/local/bin`, update the path in `ExecStart` before using the template. On upgrade, merge the new collector YAML with any local changes to pick up SQL fixes.

## Repository {#repository}

The [`pigsty-infra` repository](https://pigsty.io/docs/repo/infra/) distributes its own builds of `pg-exporter`. Its package version can lag GitHub. Add the repository for your distribution to install and upgrade with the system package manager.

The commands below use the global host, `repo.pigsty.io`. In mainland China, use `repo.pigsty.cc` for both the signing key and the repository URL.

### YUM {#yum}

For EL distributions such as RHEL, Rocky Linux, CentOS, AlmaLinux, and Oracle Linux:

```bash
curl -fsSL https://repo.pigsty.io/key | sudo tee /etc/pki/rpm-gpg/RPM-GPG-KEY-pigsty >/dev/null
sudo tee /etc/yum.repos.d/pigsty-infra.repo > /dev/null <<-'EOF'
[pigsty-infra]
name=Pigsty Infra for $basearch
baseurl=https://repo.pigsty.io/yum/infra/$basearch
enabled = 1
gpgcheck = 1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-pigsty
module_hotfixes=1
EOF

sudo yum makecache
sudo yum install -y pg-exporter
```

### APT {#apt}

For Debian, Ubuntu and compatible Linux Distributions:

```bash
sudo apt update
sudo apt install -y curl gnupg
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://repo.pigsty.io/key | gpg --dearmor | sudo tee /etc/apt/keyrings/pigsty.gpg >/dev/null
sudo chmod 0644 /etc/apt/keyrings/pigsty.gpg
sudo tee /etc/apt/sources.list.d/pigsty-infra.list > /dev/null <<'EOF'
deb [signed-by=/etc/apt/keyrings/pigsty.gpg] https://repo.pigsty.io/apt/infra generic main
EOF

sudo apt update
sudo apt install -y pg-exporter
```

## Docker {#docker}

The [official image](https://hub.docker.com/r/pgsty/pg_exporter) supports Linux amd64 and arm64. Pull the version you intend to deploy:

```bash
docker pull pgsty/pg_exporter:{{< download-version >}}
docker run --rm pgsty/pg_exporter:{{< download-version >}} --version
```

The image includes `/etc/pg_exporter.yml`. Mount a replacement there for custom collectors. Auto-discovery is already enabled; set `PG_EXPORTER_AUTO_DISCOVERY=false` to disable it.

Use the [Docker deployment example](/deploy/#docker-deployment) to mount the connection secret and start the container. The shell-free `scratch` image includes the system CA bundle at `/etc/ssl/certs/ca-certificates.crt` and the license at `/LICENSE`. For a private CA, mount its certificate and set `sslrootcert` when using `sslmode=verify-ca` or `verify-full`.

## Build from Source {#build-from-source}

Check out the published tag and use the Go toolchain declared in its `go.mod`.

```bash
git clone --depth 1 --branch v{{< download-version >}} https://github.com/pgsty/pg_exporter.git pg_exporter-src
cd pg_exporter-src
go build -ldflags='-X pg_exporter/exporter.Version=v{{< download-version >}}' -o /tmp/pg_exporter .
/tmp/pg_exporter --version
sudo install -m 0755 /tmp/pg_exporter /usr/local/bin/pg_exporter
sudo install -m 0644 pg_exporter.yml /etc/pg_exporter.yml
```

This installs the binary at `/usr/local/bin/pg_exporter`. Use the [foreground example](/deploy/#process-settings) to run it. For a systemd service, use an RPM/DEB package; it configures the runtime account and a service unit that runs `/usr/bin/pg_exporter`.

## Compatibility {#compatibility}

The default configuration covers PostgreSQL 10 and later, including version-specific branches for PostgreSQL 19. For PostgreSQL 9.1–9.6, download the [legacy YAML from the matching published tag](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/legacy/pg_exporter.yml) alongside the binary:

```bash
curl -fSL https://raw.githubusercontent.com/pgsty/pg_exporter/v{{< download-version >}}/legacy/pg_exporter.yml -o pg_exporter-legacy.yml
pg_exporter --config=pg_exporter-legacy.yml --url='postgres://monitor@localhost:5432/postgres'
```

The v1.8.0 legacy YAML retains the v1.7.1 standby fixes. Ordinary monitoring roles on PostgreSQL 9.x standbys now see [unknown lag](/collectors/#replica-lag). [PostgreSQL 9.x compatibility](/compatibility/#shared-scrapes)

The legacy bundles in source tags v1.2.0 through v1.6.0 contain a table-size query that can fail on PostgreSQL 9.1 with `could not open relation with OID 0` for tables without TOAST storage. This drops that collector’s `pg_table_size_*` samples. The v1.6.1 source tag includes the fix, and `legacy/pg_exporter.yml` in v1.7.0 adds OID tie-breakers, catalog-privilege view rewrites, and the PgBouncer 1.26+ statistics branch. Binary archives and RPM/DEB packages ship only the default PostgreSQL 10+ config.

The bundled PgBouncer collectors require 1.8 or later. See [Compatibility](/compatibility/) for version selection, architectures, and collector prerequisites.
