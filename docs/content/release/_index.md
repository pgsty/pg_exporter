---
title: "Release Notes"
linkTitle: "Release"
description: "A bilingual release note for every pg_exporter repository tag"
weight: 40
type: blog
icon: fa-solid fa-tags
sidebar_root_for: self
sidebar_root_link_self: true
toc_root: true
outputs: [HTML, RSS, print, markdown]
# Show the compact table by default and offer row and card views.
blog_index: table
blog_index_toggle: true
# The whole section reads immersively: a hero opening drawn from the section
# image, no sidebar, and a term-cloud-free flow rail. The index carries the
# keys itself -- a cascade never applies to the page declaring it -- and passes
# the same recipe to every note below it.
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

This archive covers all **{{< param tagged_versions >}} repository tags**, from `v0.0.1` to `v{{< download-version >}}`, with a release note in English and Chinese for each version.

GitHub has published Releases for 38 versions. Dates use the Release publication time, or the tag commit time for `v0.0.1` and `v0.0.5`, which have tags only. All dates use Asia/Shanghai (`UTC+08:00`). The `v0.0.4` and `v0.1.0` Releases offer GitHub’s source archives but have no uploaded binaries. [Git tags](https://github.com/pgsty/pg_exporter/tags) · [GitHub Releases](https://github.com/pgsty/pg_exporter/releases)

For current packages and installation commands, use [Downloads](/download/).
