---
title: "安装指南"
linkTitle: "安装指南"
description: "通过软件包、发布压缩包、容器、Pigsty 或源码安装 PG Exporter"
weight: 30
icon: fa-solid fa-download
categories: [参考]
---

Linux 上运行 systemd 服务可用软件包，独立运行可用压缩包，Docker 与 Kubernetes 可用容器镜像。各平台的安装命令见[下载页](/zh/download/)，安装后的路径与权限见[文件位置](#file-layout)。

## Pigsty {#pigsty}

[Pigsty](https://pigsty.cc) 将 PG Exporter 与指标存储、告警规则和 Grafana 仪表盘一起部署。已有监控栈可直接使用 [Pigsty 管理的服务](/zh/deploy/#pigsty)。首次部署请下载 Pigsty，再按[安装指南](https://pigsty.cc/docs/setup/install/)配置监控栈。

```bash
curl -fsSL https://repo.pigsty.cc/get | bash
cd ~/pigsty
```

## 发布版本 {#release}

需要固定版本时，从 [v{{< download-version >}} 发布页](https://github.com/pgsty/pg_exporter/releases/tag/v{{< download-version >}})选择 RPM、DEB 或压缩包。[下载页](/zh/download/)列出了各文件及其 SHA-256 摘要。Debian POWER 的包架构为 `ppc64el`，对应的文件名以 `_ppc64le.deb` 结尾。

从同一发布页下载 `checksums.txt`。Linux 可在下载目录运行 `sha256sum -c checksums.txt --ignore-missing`，已下载的每个文件都应显示 `OK`。macOS 可运行 `shasum -a 256 <file>`，与对应摘要比对。

RPM 用 `sudo dnf install ./<package>.rpm` 安装，DEB 用 `sudo apt install ./<package>.deb`。使用压缩包时，按[快速上手](/zh/start/#install)同时安装程序和采集器 YAML。安装后运行 `pg_exporter --version` 确认版本。

> [!NOTE] RPM 包名变更
> 从 v1.4.1 起，GitHub 发布的 RPM 改名为 `pg-exporter`，并通过 Provides 和 Obsoletes 兼容并替换旧包名 `pg_exporter`。仓库中的 `1.6.1-1PGSTY` RPM 未声明这项替换关系。

## 文件位置 {#file-layout}

两个来源的 Linux 软件包都将程序安装到 `/usr/bin/pg_exporter`，服务均以 `prometheus` 用户运行。采集器配置位于 `/etc/pg_exporter.yml`，systemd 从 `/etc/default/pg_exporter` 读取运行环境。

| 安装来源 | 服务单元或程序 | 配置 |
|:---|:---|:---|
| GitHub RPM / DEB（`1.8.0-1`） | RPM 为 `/usr/lib/systemd/system/pg_exporter.service`<br>DEB 为 `/lib/systemd/system/pg_exporter.service` | 两份配置文件均为 `0700 prometheus:prometheus`。 |
| `pigsty-infra` RPM / DEB（`1.6.1-1PGSTY`） | 两者均为 `/usr/lib/systemd/system/pg_exporter.service` | 两份文件的权限均为 `0640`。YAML 属于 `root:prometheus`，环境文件属于 `root:root`。 |
| 发布压缩包 | 根目录下的 `pg_exporter`（Windows 为 `pg_exporter.exe`） | 根目录含 `pg_exporter.yml` 和 `LICENSE`，另附 `package/pg_exporter.default` 和 `package/pg_exporter.service` 两个模板。 |
| 容器镜像 | `/bin/pg_exporter`，默认以 root 运行 | 自定义采集器可只读挂载到 `/etc/pg_exporter.yml`。通过容器环境变量传入运行设置。 |
{.full-width .wide .expand}

GitHub 包由管理员启用并启动服务。`pigsty-infra` 包首次安装时会执行 `systemctl preset`，按主机策略设置是否开机自启。两种包都应先在 `/etc/default/pg_exporter` 中设置 `PG_EXPORTER_URL`，再运行 `sudo systemctl enable --now pg_exporter`。详见 [systemd 部署](/zh/deploy/#systemd-deployment-rpmdeb-packages)。

压缩包中的单元模板使用 `/usr/bin/pg_exporter`。如果程序装在 `/usr/local/bin`，使用模板前请修改 `ExecStart` 中的路径。升级时将新版采集器 YAML 与本地改动合并，才能用上新版 SQL 的修正。

## 软件仓库 {#repository}

[`pigsty-infra` 仓库](https://pigsty.cc/docs/repo/infra/)提供自行打包的 `pg-exporter`，版本可能晚于 GitHub。添加适合发行版的仓库后，即可使用系统包管理器安装和升级。

以下命令使用中国大陆镜像 `repo.pigsty.cc`。使用全球站点时，将签名密钥与软件源地址中的主机名都改为 `repo.pigsty.io`。

### YUM {#yum}

适用于 RHEL、RockyLinux、CentOS、Alma Linux、OracleLinux 等 EL 系发行版：

```bash
curl -fsSL https://repo.pigsty.cc/key | sudo tee /etc/pki/rpm-gpg/RPM-GPG-KEY-pigsty >/dev/null
sudo tee /etc/yum.repos.d/pigsty-infra.repo > /dev/null <<-'EOF'
[pigsty-infra]
name=Pigsty Infra for $basearch
baseurl=https://repo.pigsty.cc/yum/infra/$basearch
enabled = 1
gpgcheck = 1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-pigsty
module_hotfixes=1
EOF

sudo yum makecache
sudo yum install -y pg-exporter
```

### APT {#apt}

适用于 Debian、Ubuntu 及兼容的 Linux 发行版：

```bash
sudo apt update
sudo apt install -y curl gnupg
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://repo.pigsty.cc/key | gpg --dearmor | sudo tee /etc/apt/keyrings/pigsty.gpg >/dev/null
sudo chmod 0644 /etc/apt/keyrings/pigsty.gpg
sudo tee /etc/apt/sources.list.d/pigsty-infra.list > /dev/null <<'EOF'
deb [signed-by=/etc/apt/keyrings/pigsty.gpg] https://repo.pigsty.cc/apt/infra generic main
EOF

sudo apt update
sudo apt install -y pg-exporter
```

## Docker {#docker}

[官方镜像](https://hub.docker.com/r/pgsty/pg_exporter)支持 Linux amd64 与 arm64。拉取并确认需要部署的版本：

```bash
docker pull pgsty/pg_exporter:{{< download-version >}}
docker run --rm pgsty/pg_exporter:{{< download-version >}} --version
```

镜像内置 `/etc/pg_exporter.yml`，自定义采集器可挂载到该路径。自动发现默认启用，设置 `PG_EXPORTER_AUTO_DISCOVERY=false` 即可关闭。

按 [Docker 部署示例](/zh/deploy/#docker-deployment)挂载连接密钥并启动容器。`scratch` 镜像不含 shell，系统 CA 证书包位于 `/etc/ssl/certs/ca-certificates.crt`，许可证位于 `/LICENSE`。使用私有 CA 且启用 `sslmode=verify-ca` 或 `verify-full` 时，请挂载相应证书并设置 `sslrootcert`。

## 从源码构建 {#build-from-source}

检出已发布的标签，使用其 `go.mod` 指定的 Go 工具链。

```bash
git clone --depth 1 --branch v{{< download-version >}} https://github.com/pgsty/pg_exporter.git pg_exporter-src
cd pg_exporter-src
go build -ldflags='-X pg_exporter/exporter.Version=v{{< download-version >}}' -o /tmp/pg_exporter .
/tmp/pg_exporter --version
sudo install -m 0755 /tmp/pg_exporter /usr/local/bin/pg_exporter
sudo install -m 0644 pg_exporter.yml /etc/pg_exporter.yml
```

源码安装的二进制位于 `/usr/local/bin/pg_exporter`，可按[前台运行示例](/zh/deploy/#process-settings)启动。需要 systemd 服务时，推荐安装 RPM/DEB 软件包；软件包会配置运行账号及使用 `/usr/bin/pg_exporter` 的服务单元。

## 兼容性 {#compatibility}

PostgreSQL 10 及更高版本使用默认配置，其中包含 PostgreSQL 19 专用分支。使用 PostgreSQL 9.1–9.6 时，请另行下载 [对应发布标签中的 legacy YAML](https://github.com/pgsty/pg_exporter/blob/v{{< download-version >}}/legacy/pg_exporter.yml)，与二进制配套使用：

```bash
curl -fSL https://raw.githubusercontent.com/pgsty/pg_exporter/v{{< download-version >}}/legacy/pg_exporter.yml -o pg_exporter-legacy.yml
pg_exporter --config=pg_exporter-legacy.yml --url='postgres://monitor@localhost:5432/postgres'
```

v1.8.0 的 legacy 配置保留了 v1.7.1 的备库修复。普通监控账号在 PG9.x 备库上读到的[复制延迟](/zh/collectors/#replica-lag)为 `NaN`。[PostgreSQL 9.x 兼容性](/zh/compatibility/#shared-scrapes)

v1.2.0 至 v1.6.0 源码标签中的 legacy 表大小查询在 PostgreSQL 9.1 上遇到没有 TOAST 存储的表时，可能报 `could not open relation with OID 0`，导致该采集器的 `pg_table_size_*` 样本整组缺失。v1.6.1 已修复该问题，v1.7.0 的 `legacy/pg_exporter.yml` 进一步包含 OID 消歧、系统统计视图权限重写与 PgBouncer 1.26+ 登录统计分支。二进制压缩包和 RPM／DEB 只附带面向 PostgreSQL 10+ 的默认配置。

内置 PgBouncer 采集器要求 1.8 或更高版本。版本选择、体系结构与采集器前置条件见[兼容性](/zh/compatibility/)。
