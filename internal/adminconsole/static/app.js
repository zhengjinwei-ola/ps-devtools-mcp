"use strict";

const get = (id) => document.getElementById(id);
const viewNames = ["overview", "config", "calls"];
const labels = {
  success: "成功", tool_error: "工具错误", protocol_error: "协议或参数错误",
  triggered: "已受理", rejected: "已拒绝", unknown: "结果不明",
  published: "已发布", baseline: "启动基线", unavailable: "不可用", disabled: "未启用",
  loaded: "已加载", not_loaded: "等待首次加载", failed: "同步失败", unsupported: "非直连 MySQL，暂不支持",
  publish: "发布", rollback: "回滚"
};
const errors = {
  invalid_input: "输入无效，请检查输入范围。",
  invalid_filter: "筛选条件无效。时间范围最长为 30 天。",
  version_not_found: "源版本不存在。",
  version_conflict: "当前发布版本已变化。请核对最新版本后再操作。",
  backend_unsupported: "当前查询后端不支持热配置。",
  commit_unknown_read_current: "提交结果不明。请核对当前发布版本及审计记录。",
  storage_unavailable: "管理存储暂不可用。",
  access_denied: "当前账号没有访问权限。",
  write_forbidden: "写入请求未通过来源或权限校验。请刷新后重试。"
};

let session;
let config;
let updating = false;
let callsQuery = new URLSearchParams();

function text(tag, value) {
  const node = document.createElement(tag);
  node.textContent = value ?? "—";
  return node;
}

function formatDate(value) {
  return value && !value.startsWith("0001-") ? new Date(value).toLocaleString("zh-CN") : "—";
}

function version(value) {
  return value == null ? "—" : value === 0 ? "启动基线" : String(value);
}

async function api(path, body) {
  const options = body === undefined ? {} : {
    method: "POST",
    headers: {"Content-Type": "application/json", "X-Devtools-CSRF": session.csrf_token},
    body: JSON.stringify(body)
  };
  const response = await fetch(path, { ...options, credentials: "same-origin", redirect: "error" });
  const payload = await response.json();
  if (!response.ok) {
    const failure = new Error(errors[payload.error] || `请求失败（${response.status}）`);
    failure.code = payload.error;
    throw failure;
  }
  return payload;
}

function metrics(id, values) {
  get(id).replaceChildren(...values.map(([label, value]) => {
    const item = document.createElement("div");
    item.append(text("dt", label), text("dd", value));
    return item;
  }));
}

function table(id, captions, data, empty = "暂无记录") {
  const container = get(id);
  if (!data.length) {
    container.replaceChildren(text("p", empty));
    return;
  }
  const result = document.createElement("table");
  const header = result.createTHead().insertRow();
  for (const caption of captions) {
    const th = text("th", caption);
    th.scope = "col";
    header.append(th);
  }
  const tbody = result.createTBody();
  for (const values of data) {
    const row = tbody.insertRow();
    for (const value of values) {
      const cell = row.insertCell();
      if (value instanceof HTMLElement) cell.append(value);
      else cell.textContent = value ?? "—";
    }
  }
  container.replaceChildren(result);
}

function configMetrics(id, snapshot) {
  const live = snapshot.effective;
  metrics(id, [
    ["发布版本", snapshot.published ? version(snapshot.published.id) : labels[snapshot.publish_state]],
    ["已发布行数上限", snapshot.published?.max_rows],
    ["生效版本", snapshot.supported ? version(live?.snapshot?.version) : "暂不支持"],
    ["生效行数上限", snapshot.supported ? live?.snapshot?.max_rows : null],
    ["最近同步", labels[live?.sync] ?? live?.sync],
    ["尝试时间", formatDate(live?.checked_at)]
  ]);
}

function auditMetrics(id, stats) {
  const fields = {
    written: "已记录", dropped: "总丢弃", queue_full: "队列满丢弃",
    write_failed: "写入失败丢弃", closed: "关闭丢弃", prune_failed: "清理失败"
  };
  if (!stats) {
    metrics(id, [["覆盖状态", "未启用"]]);
    return;
  }
  const counts = Object.entries(stats).filter(([, value]) => typeof value === "number")
    .map(([key, value]) => [fields[key] || key, value]);
  metrics(id, [["覆盖状态", stats.degraded ? "降级 · 本进程存在审计缺口" : "尽力记录"], ...counts]);
}

async function loadOverview() {
  const overview = await api("/api/overview");
  const runtime = overview.runtime || {};
  metrics("runtime", [
    ["MCP 版本", runtime.version], ["构建版本", runtime.revision], ["传输方式", runtime.transport],
    ["启动时间", formatDate(runtime.started_at)], ["运行时长（秒）", runtime.uptime_seconds]
  ]);
  configMetrics("overview-config", overview.config);
  auditMetrics("audit-stats", overview.audit_stats);
  const history = overview.flow_history?.deployments || overview.flow_history || [];
  table("flow-history", ["时间", "服务", "触发标识", "状态"], history.map((entry) =>
    [formatDate(entry.started_at), entry.service, entry.deployment_id, labels[entry.status] || entry.status]),
  overview.flow_history_state === "available" ? "暂无触发记录" : labels[overview.flow_history_state]);
}

function canWrite() {
  return Boolean(session?.csrf_token && config?.supported && config?.published);
}

async function loadCurrent() {
  config = await api("/api/config/current");
  configMetrics("config-state", config);
  const form = get("publish");
  form.hidden = !canWrite();
  form.elements.maxRows.max = config.baseline_rows;
  form.elements.maxRows.value = config.published?.max_rows ?? "";
  const notice = get("config-unavailable");
  notice.textContent = !config.supported ? labels.unsupported : config.published ? "" : "无法读取当前发布版本。";
  notice.hidden = notice.textContent === "";
}

async function loadPage(buttonId, path, cursor, render) {
  const url = new URL(path, location.origin);
  if (cursor) url.searchParams.set("cursor", cursor);
  const button = get(buttonId);
  button.hidden = true;
  let page;
  try {
    page = await api(url.pathname + url.search);
  } catch (error) {
    render([], error.message);
    return;
  }
  render(page.items || [], "暂无记录");
  button.hidden = !page.next;
  button.onclick = () => viewAction(() => loadPage(buttonId, path, page.next, render));
}

function loadVersions() {
  return loadPage("versions-next", "/api/config/versions", "", (items, empty) => {
    const columns = ["版本", "行数上限", "回滚来源", "创建时间"];
    if (canWrite()) columns.push("操作");
    table("versions", columns, items.map((item) => {
      const values = [version(item.id), item.max_rows, version(item.rollback_from), formatDate(item.created_at)];
      if (canWrite()) {
        const button = text("button", "回滚到此版本");
        button.onclick = () => changeConfig("rollback", {source_version: item.id});
        values.push(button);
      }
      return values;
    }), empty);
  });
}

function loadAdminAudit() {
  return loadPage("admin-audit-next", "/api/config/audit", "", (items, empty) => {
    table("admin-audit", ["时间", "操作人", "操作", "基准版本", "结果版本"], items.map((item) =>
      [formatDate(item.created_at), item.actor, labels[item.action] || item.action,
        version(item.previous_version ?? 0), version(item.version_id)]), empty);
  });
}

async function loadConfig() {
  await loadCurrent();
  await Promise.all([loadVersions(), loadAdminAudit()]);
}

async function changeConfig(action, body) {
  if (updating || !canWrite()) return;
  const message = get("config-message");
  const base = config.published.id;
  updating = true;
  message.textContent = "正在提交…";
  try {
    const result = await api(`/api/config/${action}`, {base_version: base, ...body});
    message.textContent = `版本 ${result.id} 已发布，等待进程同步。`;
    await loadConfig();
  } catch (error) {
    message.textContent = error.message;
    if (["version_conflict", "commit_unknown_read_current"].includes(error.code)) {
      config = null;
      get("publish").hidden = true;
      try {
        await loadConfig();
      } catch {
        message.textContent += " 当前发布版本暂不可读。";
      }
    }
  } finally {
    updating = false;
  }
}

function loadCalls() {
  const suffix = callsQuery.size ? "?" + callsQuery.toString() : "";
  get("calls-status").textContent = "";
  return loadPage("calls-next", "/api/calls" + suffix, "", (items, empty) => {
    table("calls-list", ["时间", "请求标识", "工具", "身份", "耗时（ms）", "结果", "配置版本"],
      items.map((item) => [formatDate(item.started_at), item.request_id, item.tool,
        item.actor, item.duration_ms, labels[item.outcome] || item.outcome, item.config_version || "—"]), empty);
  });
}

async function viewAction(action) {
  const errorNode = get("page-error");
  errorNode.textContent = "";
  try {
    await action();
  } catch (error) {
    errorNode.textContent = error.message;
  }
}

function showView() {
  const selection = location.hash.slice(1);
  const page = viewNames.includes(selection) ? selection : "overview";
  for (const name of viewNames) {
    get(name).hidden = name !== page;
    const link = document.querySelector(`nav a[href="#${name}"]`);
    if (name === page) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }
  return viewAction({overview: loadOverview, config: loadConfig, calls: loadCalls}[page]);
}

get("overview-refresh").onclick = () => viewAction(loadOverview);
get("config-refresh").onclick = () => viewAction(loadConfig);
get("publish").onsubmit = (event) => {
  event.preventDefault();
  changeConfig("publish", {query_max_rows: event.currentTarget.elements.maxRows.valueAsNumber});
};
get("validate").onclick = async () => {
  const field = get("publish").elements.maxRows;
  if (!field.reportValidity()) return;
  const message = get("config-message");
  try {
    await api("/api/config/validate", {query_max_rows: field.valueAsNumber});
    message.textContent = "校验通过。";
  } catch (error) {
    message.textContent = error.message;
  }
};
get("calls-filter").onsubmit = (event) => {
  event.preventDefault();
  callsQuery = new URLSearchParams();
  for (const [name, value] of new FormData(event.currentTarget)) {
    if (value) callsQuery.set(name, name === "from" || name === "to" ? new Date(value).toISOString() : value);
  }
  viewAction(loadCalls);
};

viewAction(async () => {
  session = await api("/api/session");
  get("session").textContent = `${session.actor} · ${session.role === "admin" ? "管理员" : "查看者"}`;
  window.addEventListener("hashchange", showView);
  await showView();
});
