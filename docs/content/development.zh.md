---
title: "开发指南"
linkTitle: "开发指南"
description: "构建与测试 pg_exporter、编写采集器、重建配置并理解发布流水线"
weight: 120
icon: fa-solid fa-code-branch
categories: [指南]
---

PG Exporter 将 SQL 和指标定义放在 YAML 中，由 Go 运行时加载定义、采集结果并提供 HTTP 服务。修改功能时，先确定行为由哪一层负责。

用户手册以 **v{{< param version >}}** 源码为准。独立的 `snort` 开发分支包含实验性的 Composite、Patroni、pgBackRest 和 PostgreSQL 日志功能。[设计归档](/zh/design/)

## 仓库结构 {#repository-layout}

| 路径 | 用途 |
|:---|:---|
| `exporter/` | 应用内部 Go 包（`cli.go`、`config.go`、`schema.go`、`pgurl.go`、`exporter.go`、`server.go`、`collector.go`、`histogram.go`、`convert.go`、`metrics.go`、`health.go`、`http.go`、`log.go`，以及 `arch_test.go` 中的 AST 架构守卫） |
| `config/` | 面向 PostgreSQL 10–19 与 PgBouncer 的 57 个采集器文件和 1 个配置参考文件 |
| `pg_exporter.yml` | 生成的默认单体配置（`make conf`） |
| `legacy/config/` | PostgreSQL 9.1-9.6 采集器定义 |
| `legacy/pg_exporter.yml` | 生成的 Legacy 单体配置（`make conf9`） |
| `docs/` | 基于 Hugo + OINK 的双语文档站点（`exp.pgsty.com`），包含使用手册、[设计归档](/zh/design/)与发布注记 |
| `monitor/` | Grafana 仪表盘与数据库初始化辅助脚本 |
| `package/` | systemd 环境/单元文件与软件包脚本 |
| `.goreleaser.yml` | 跨平台压缩包、RPM/DEB、校验和、Docker 镜像与 GitHub Release |
{.full-width}

## 工具链 {#toolchain}

`go.mod` 声明的最低 Go 版本在 `main` 分支上为 **1.27.5**，在 `v1.7.1` 标签上为 **1.27.4**。以下命令构建已发布的标签。

```bash
git clone --branch v{{< download-version >}} https://github.com/pgsty/pg_exporter.git
cd pg_exporter
go mod download
make build
./pg_exporter --version
```

`make build` 和 GoReleaser 都会注入版本、分支、提交和构建日期。发布产物关闭 CGO。分支构建可能保留默认发布版本号，因此识别二进制时需要同时检查提交号。

修改代码前，先选择源代码版本，再运行 `git status --short --branch` 确认当前分支和本地改动。

## 改动前后运行测试 {#test-before-and-after-a-change}

```bash
make check    # 依次检查 go mod tidy -diff、生成配置一致性、-race、go1.21 mux 与 go vet
make lint     # 运行 golangci-lint（配置文件 .golangci.yml）
```

也可直接分步运行 Go 检查命令：

```bash
go mod tidy -diff
go test -race -count=1 ./...
GODEBUG=httpmuxgo121=1 go test -count=1 ./...
go vet ./...
```

配置测试覆盖 PostgreSQL 与 PgBouncer 分支选择、旧版采集器、生成文件一致性、指标名、标签、谓词和快照直方图。运行时测试覆盖并发抓取、重载和 HTTP 处理器。SQL 兼容性还需要在每个受影响数据库版本上，以监控角色执行查询来验证。

修改运行时时，还应交叉构建六个发布目标：Linux amd64/arm64/ppc64le、Darwin amd64/arm64、Windows amd64。已有辅助命令：

```bash
make goreleaser-build
```

此命令会在需要时安装 GoReleaser，并将交叉编译的二进制写入 `dist/`。需要同时构建压缩包和软件包时，使用 `make goreleaser-snapshot`。两个目标都会先清理 `dist/`。构建产物不应加入 Git。

## 修改或新增采集器 {#change-or-add-a-collector}

1. 选择数字分组与唯一的顶层分支名。
2. 多个版本/角色分支需要输出同一指标族时，用 `name` 固定指标命名空间。
3. SQL 使用显式结果列清单。
4. 尽可能精确地添加 `min_version` / `max_version`、角色标签、事实标签与谓词。
5. 在 `metrics` 下声明要作为指标或标签导出的结果列。查询多返回的列会被忽略。
6. 根据运维开销与失败影响选择 `ttl`、`timeout`、`fatal`、`skip`。
7. 运行配置测试，重建合并文件并检查 Diff。
8. 以监控角色在每个相关服务器版本与角色上测试查询。
9. 公共指标变化时更新[内置采集器](/zh/collectors/)和相关手册，版本发布时再补充发布说明。

请阅读本次修改所基于版本中的 `config/0000-doc.yml`。当前[配置手册](/zh/config/)解释稳定版格式。

公共接口或架构决策写入 `docs/content/blog/design/` 下的双语[设计归档](/zh/design/)，说明源代码版本、决策、备选方案和交付状态。标签和产物发布前，将新行为标为未发布。小型代码修复补充测试和相关手册即可，无需新建设计文章。

### 列规则 {#column-rules}

- `LABEL` 变为 Prometheus 标签，应避免无边界或敏感值。
- `GAUGE` 用于可双向变化的值。
- `COUNTER` 用于源端单调递增值（服务器重启/统计重置仍会归零）。
- `HISTOGRAM` 从 SQL 行构建快照分布；其 `_bucket`、`_count`、`_sum` 序列是可下降的 Gauge，不能应用 `rate()` 或 `increase()`。
- `DISCARD` 忽略结果列，不对外导出。
- `rename`、`default`、`scale` 会改变输出名称/值语义，需要兼容性审查。

采集器包含直方图时，`le` 是保留标签。指标名与标签名在加载配置时完成校验，非法名称会在抓取前失败。

## 重建配置 {#regenerate-configs}

```bash
make conf     # config/*.yml -> pg_exporter.yml
make conf9    # legacy/config/*.yml -> legacy/pg_exporter.yml

git diff -- pg_exporter.yml legacy/pg_exporter.yml
```

这两个生成的 YAML 文件已由 Git 跟踪。CI 会检查它们与有序源文件是否一致。修改配置片段后重新生成 YAML，并将两者一起纳入改动。

## 本地验证采集器 {#exercise-a-collector-locally}

```bash
# 只验证语法/Schema，不需要目标
./pg_exporter --config=./config --dry-run

# 生成目标特定计划并退出
PG_EXPORTER_URL='postgres://monitor@localhost/postgres' \
  ./pg_exporter --config=./config --explain --fail-fast

# 运行并查看规划、耗时与错误
PG_EXPORTER_URL='postgres://monitor@localhost/postgres' \
  ./pg_exporter --config=./config --log.level=debug
# 在另一个终端中执行
curl -fsS localhost:9630/metrics >/dev/null
curl -fsS localhost:9630/explain
curl -fsS localhost:9630/stat
```

`--explain --fail-fast` 先执行目标元数据预检，再打印选中的采集器。抓取 `/metrics` 才会执行谓词和采集 SQL，可据此验证监控角色的权限。测试时应覆盖有数据和零行两种结果。只要缺少声明的 `LABEL` 或 `HISTOGRAM` 列，整组采集结果都会被拒绝。

在实验分支 `snort` 上开发可选组件时，还应测试组件关闭、故障隔离、重载和退出。日志持久化状态的测试需覆盖重启、轮转、截断、不完整记录和状态文件权限。

## 发布流水线 {#release-pipeline}

GoReleaser 会生成：

- Linux、macOS、Windows 压缩包；
- RPM 与 DEB 软件包；
- SHA256 `checksums.txt`；
- amd64/arm64 Docker 镜像与多架构 Manifest；
- 对应标签的 GitHub Release。

打标签前，对齐 `exporter.Version`、Makefile、`Dockerfile` 和独立打包配置 `package/nfpm-*.yaml` 的版本号，运行 `TestArchVersionSingleSourceOfTruth` 校验。同步更新手册、发布说明草稿、首页，以及 `docs/hugo.yaml` 中对应源码的 `params.version`。

发布后，核验二进制构建提交、容器清单及发布文件的校验和，同时更新 `docs/data/download/pg-exporter.yaml` 中的版本和校验和。下载页和安装示例都从这份清单读取已发布版本。按实际标签和发布日期公开发布说明，再更新发布计数及相关设计记录中的交付状态。

本地快照构建用于检查打包，不会发布版本。带标签产物通过发布工作流交付；部署后另行验证实际安装的版本。

## 文档工作流 {#documentation-workflow}

本站源码位于仓库内的 `docs/` 目录（通过 `docs/go.mod` 作为独立 Go 子模块边界），使用 Hugo Extended 和 [OINK 主题](https://github.com/pgsty/oink)。英文（`.md`）与中文（`.zh.md`）页面成对维护。注意 [v1.6.1 源码标签](https://github.com/pgsty/pg_exporter/tree/v1.6.1) 发布时，`docs/` 尚未合入主仓库 `main`。

在 `docs/content/` 下编辑手册、设计记录和发布注记，并从仓库根目录运行：

```bash
make docs-serve   # 本地生产模式预览
make docs-build   # 清理并压缩构建到 docs/public
make docs-check   # 校验 Hugo 模块并输出双语路径与多语言警告
```

提交前请在两种语言的渲染页面中核对命令、表格和章节链接。

PG Exporter 源码采用 [Apache 2.0](https://github.com/pgsty/pg_exporter/blob/main/LICENSE)，`docs/` 下的本站原创文档采用 [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)。
