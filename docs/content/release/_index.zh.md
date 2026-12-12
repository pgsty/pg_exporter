---
title: "发布注记"
linkTitle: "发布"
description: "pg_exporter 每个仓库标签对应一篇双语发布注记"
weight: 40
type: blog
icon: fa-solid fa-tags
sidebar_root_for: self
sidebar_root_link_self: true
toc_root: true
outputs: [HTML, RSS, print, markdown]
# 归档默认使用紧凑表格，也可切换到行列表或卡片视图。
blog_index: table
blog_index_toggle: true
# 整个板块采用沉浸式阅读：由板块配图铺开的通栏封面、无侧边栏，以及不带术语云的
# 随文目录栏。索引页自己携带这些键（cascade 从不作用于声明它的页面），
# 并把同一套配方传给下面的每一篇注记。
images: [img/pg_exporter-release.webp]
featured_image: hero
sidebar_enabled: false
toc_taxonomies: false
cascade:
  type: blog
  outputs: [HTML, print, markdown]
  images: [img/pg_exporter-release.webp]
  featured_image: hero
  toc_style: flow
  toc_taxonomies: false
  sidebar_enabled: false
  reading_time: true
  share: [x, linkedin, reddit, hackernews, telegram, weibo, email, copy]
---

归档覆盖从 `v0.0.1` 到 `v{{< download-version >}}` 的全部 **{{< param tagged_versions >}} 个仓库标签**，每个版本都有中文和英文发布注记。

其中 40 个版本有 GitHub Release，日期取自 Release 发布时间。`v0.0.1` 和 `v0.0.5` 只有 Git 标签，日期取自标签指向的提交。日期统一采用上海时区（`UTC+08:00`）。`v0.0.4` 和 `v0.1.0` 的 Release 提供 GitHub 生成的源码归档，未上传二进制附件。[Git 标签](https://github.com/pgsty/pg_exporter/tags) · [GitHub Releases](https://github.com/pgsty/pg_exporter/releases)

当前软件包和安装命令见[下载页](/zh/download/)。
