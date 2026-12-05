// HTTP redirects preserve the fragment in the browser. Resolve bookmarks
// whose headings changed when the Pigsty manuals moved to this site.
(() => {
  const { manual, home, printPages } = document.currentScript.dataset;
  const printChapters = printPages ? JSON.parse(printPages) : {};
  const moved = {
    docs: {
      "intro/#what-you-can-monitor": ["features", "scope"],
      "intro/#how-collection-works": ["why-it-exists", "design-rationale", "how-collection-works"],
      "compatibility/#database-targets": ["version-info"],
      "install/": ["installation"],
      "start/": ["quick-start"],
      "docs/#start-here": ["documentation"],
    },
    start: {
      "start/#install": ["step-1-install"],
      "start/#create-monitoring-user": ["step-2-create-a-monitoring-user"],
      "start/#run-and-verify": ["step-3-run-and-verify"],
      "start/#hook-into-prometheus": ["step-4-hook-into-prometheus"],
      "start/#troubleshoot": ["troubleshooting"],
      "start/#next": ["next-steps"],
    },
    install: {
      "install/#release": ["archive"],
      "install/#compatibility": ["legacy-config"],
    },
    deploy: {
      "cmd/": ["command-line-arguments"],
      "deploy/#systemd-deployment-rpmdeb-packages": ["systemd-deployment"],
    },
    config: {
      "config/#histogram-columns-histogram": ["histogram-columns"],
      "config/#version-compatibility": ["version-range"],
      "config/#cache-control-ttl": ["execution-control"],
      "config/#execution-model": ["fatal"],
      "config/#collector-organization": ["priority-and-skip"],
      "config/#performance-optimization": ["query-optimization-tips"],
      "compatibility/#metric-compatibility": ["metric-compatibility"],
    },
    api: {
      "api/#get-metrics": ["scrape-lifetime", "request", "response", "response-format", "请求", "响应", "响应格式"],
      "api/#self-monitoring-metrics": ["自监控指标"],
      "api/#get-up": ["get-health", "get-liveness-and-get-readiness", "response-codes", "example", "响应码", "示例"],
      "api/#get-primary": ["response-codes-1", "aliases", "example-1", "响应码-1", "别名", "示例-1"],
      "api/#get-replica": ["response-codes-2", "aliases-1", "example-2", "响应码-2", "别名-1", "示例-2"],
      "api/#get-read": ["response-codes-3", "example-3", "响应码-3", "示例-3"],
      "api/#get-reload--post-reload": ["get-reload-post-reload", "request-1", "response-1", "response-codes-4", "use-cases", "请求-1", "响应-1", "响应码-4", "使用场景"],
      "api/#get-explain": ["request-2", "response-2", "请求-2", "响应-2"],
      "api/#get-stat": ["request-3", "response-3", "请求-3", "响应-3"],
      "api/#haproxy-example": ["using-with-load-balancers", "a-note-on-nginx"],
    },
  };

  function releaseDestination(fragment) {
    const match = /^v(\d)(\d)(\d)(?:-([a-z-]+))?$/.exec(fragment);
    if (!match) return;
    const [, major, minor, patch, section] = match;
    const path = "release/v" + [major, minor, patch].join(".") + "/";
    if (!document.querySelector('a[href="' + home + path + '"]')) return;
    const id = section === "toolchain-and-validation" ? "toolchain-and-dependencies" : section;
    return id ? path + "#" + id : path;
  }

  function followBookmark() {
    if (!location.hash) return;
    let fragment;
    try {
      fragment = decodeURIComponent(location.hash.slice(1));
    } catch {
      return;
    }
    if (document.getElementById(fragment)) return;

    let destination;
    const printed = /^(pg-[a-f0-9]{32})(?:--(.+))?$/.exec(fragment);
    if (printed && Object.hasOwn(printChapters, printed[1])) {
      destination = printChapters[printed[1]] + "/" + (printed[2] ? "#" + printed[2] : "");
    } else if (manual === "release") {
      destination = releaseDestination(fragment);
    } else {
      destination = Object.entries(moved[manual]).find(([, oldHeadings]) => oldHeadings.includes(fragment))?.[0];
    }
    if (!destination) return;
    const target = new URL(home + destination, location.origin);
    target.search = location.search;
    location.replace(target.href);
  }

  followBookmark();
  window.addEventListener("hashchange", followBookmark);
})();
