"use strict";

const get = (id) => document.getElementById(id);
const viewNames = ["overview", "services", "config", "calls", "health"];
const labels = {
  success: "成功", tool_error: "工具错误", protocol_error: "协议或参数错误",
  triggered: "已受理", rejected: "已拒绝", unknown: "结果不明",
  published: "已发布", baseline: "启动基线", unavailable: "不可用", disabled: "未启用",
  loaded: "已加载", not_loaded: "等待首次加载", failed: "同步失败", unsupported: "非直连 MySQL，暂不支持",
  publish: "发布", rollback: "回滚", timeout: "超时",
  flow_start: "触发 Flow", process_restart: "重启进程"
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
  flow_unavailable: "Flow 暂不可用。",
  invalid_flow_target: "Flow 目标无效，请检查服务和进程选择器。",
  invalid_restart_target: "重启目标无效，请刷新服务状态。",
  self_restart_forbidden: "控制台无法重启自身进程。",
  ops_audit_unavailable: "运维审计存储暂不可用。",
  process_operations_unavailable: "进程操作暂不可用。",
  write_forbidden: "写入请求未通过来源或权限校验。请刷新后重试。"
};

let session;
let config;
let updating = false;
let callsQuery = new URLSearchParams();
let serviceStatuses = [];
let flowPreview;
let flowGeneration = 0;
let opsUpdating = false;
let statsRequest = 0;

function text(tag, value) {
  const node = document.createElement(tag);
  node.textContent = value ?? "—";
  return node;
}

function badge(label, tone = "neutral") {
  const item = text("span", label);
  item.className = "badge badge-" + tone;
  return item;
}

function processBadge(state, expected) {
  if (state === "STOPPED" && expected === "stopped") return badge("STOPPED · 预期停止");
  const tone = state === "RUNNING" ? "ok" :
    ["BACKOFF", "FATAL", "EXITED"].includes(state) ? "bad" :
    ["STARTING", "STOPPING", "STOPPED"].includes(state) ? "warn" : "neutral";
  return badge(state || "状态未知", tone);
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
    failure.payload = payload;
    throw failure;
  }
  return payload;
}

function metrics(id, values) {
  get(id).replaceChildren(...values.map(([label, value]) => {
    const item = document.createElement("div");
    const detail = value instanceof HTMLElement ? document.createElement("dd") : text("dd", value);
    if (value instanceof HTMLElement) detail.append(value);
    item.append(text("dt", label), detail);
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
  const settings = live?.snapshot?.settings ?? live?.snapshot ?? snapshot.settings;
  metrics(id, [
    ["发布版本", snapshot.published ? version(snapshot.published.id) : labels[snapshot.publish_state]],
    ["生效版本", snapshot.supported ? version(live?.snapshot?.version) : "暂不支持"],
    ["同步状态", badge(labels[live?.sync] ?? live?.sync ?? "状态未知",
      live?.sync === "loaded" ? "ok" : live?.sync === "failed" ? "bad" : "neutral")],
    ["已发布行数上限", snapshot.published?.max_rows],
    ["生效行数上限", snapshot.supported ? live?.snapshot?.max_rows : null],
    ["Redis 条目上限", settings?.redis_max_items],
    ["只读 API 超时（秒）", settings?.readonly_api_timeout_sec],
    ["只读 API 响应上限（KB）", settings?.readonly_api_max_kb],
    ["停用工具", settings?.disabled_tools?.join("、") || "无"],
    ["TestBot 预留号段", settings?.testbot_ranges == null ? "沿用启动配置" :
      settings.testbot_ranges.length ? JSON.stringify(settings.testbot_ranges) : "全部停用"],
    ["尝试时间", formatDate(live?.checked_at)]
  ]);
}

function auditMetrics(id, stats) {
  const fields = {
    written: "已记录", dropped: "总丢弃", queue_full: "队列满丢弃",
    write_failed: "写入失败丢弃", closed: "关闭丢弃", prune_failed: "清理失败"
  };
  if (!stats) {
    metrics(id, [["覆盖状态", badge("未启用")]]);
    return;
  }
  const counts = Object.entries(stats).filter(([, value]) => typeof value === "number")
    .map(([key, value]) => [fields[key] || key, value]);
  metrics(id, [["覆盖状态", stats.degraded ? badge("降级 · 本进程存在审计缺口", "warn") :
    badge("尽力记录")], ...counts]);
}

async function loadOverview() {
  const overview = await api("api/overview");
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
  config = await api("api/config/current");
  configMetrics("config-state", config);
  const form = get("publish");
  form.hidden = !canWrite();
  form.elements.maxRows.max = config.baseline_rows;
  form.elements.maxRows.value = config.published?.max_rows ?? "";
  form.elements.maxRows.readOnly = config.query_rows_supported === false;
  const settings = config.settings ?? config.published?.settings ?? {};
  form.elements.redisMaxItems.value = settings.redis_max_items ?? 500;
  form.elements.apiTimeout.value = settings.readonly_api_timeout_sec ?? 12;
  form.elements.apiMaxKB.value = settings.readonly_api_max_kb ?? 2048;
  form.elements.testbotRanges.value = JSON.stringify(settings.testbot_ranges ?? null, null, 2);
  form.elements.disabledTools.replaceChildren(...(config.disableable_tools ?? []).map((tool) => {
    const option = choice(tool);
    option.selected = (settings.disabled_tools ?? []).includes(tool);
    return option;
  }));
  const notice = get("config-unavailable");
  notice.textContent = !config.supported ? labels.unsupported : config.published ? "" : "无法读取当前发布版本。";
  notice.hidden = notice.textContent === "";
}

async function loadPage(buttonId, path, cursor, render) {
  const url = new URL(path, location.href);
  if (cursor) url.searchParams.set("cursor", cursor);
  const button = get(buttonId);
  button.hidden = true;
  let page;
  try {
    page = await api(url);
  } catch (error) {
    render([], error.message);
    return;
  }
  render(page.items || [], "暂无记录");
  button.hidden = !page.next;
  button.onclick = () => viewAction(() => loadPage(buttonId, path, page.next, render));
}

function loadVersions() {
  return loadPage("versions-next", "api/config/versions", "", (items, empty) => {
    const columns = ["版本", "行数上限", "Redis 条目", "API 超时（秒）", "API 上限（KB）", "停用工具", "TestBot 预留号段", "回滚来源", "创建时间"];
    if (canWrite()) columns.push("操作");
    table("versions", columns, items.map((item) => {
      const settings = item.settings ?? config.baseline_settings ?? {};
      const values = [version(item.id), item.max_rows, settings.redis_max_items,
        settings.readonly_api_timeout_sec, settings.readonly_api_max_kb, settings.disabled_tools?.join("、") || "无",
        settings.testbot_ranges == null ? "沿用启动配置" : JSON.stringify(settings.testbot_ranges),
        version(item.rollback_from), formatDate(item.created_at)];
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
  return loadPage("admin-audit-next", "api/config/audit", "", (items, empty) => {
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
    const result = await api(`api/config/${action}`, {base_version: base, ...body});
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
  return loadPage("calls-next", "api/calls" + suffix, "", (items, empty) => {
    table("calls-list", ["时间", "请求标识", "工具", "身份", "耗时（ms）", "结果", "配置版本"],
      items.map((item) => [formatDate(item.started_at), item.request_id, item.tool,
        item.actor, item.duration_ms, item.outcome === "disabled" ? "维护停用" : labels[item.outcome] || item.outcome, item.config_version || "—"]), empty);
  });
}

function choice(value, label = value) {
  const option = text("option", label);
  option.value = value;
  return option;
}

function setChoices(id, choices, placeholder) {
  const target = get(id);
  const previous = target.value;
  target.replaceChildren(...choices);
  if (!choices.length && placeholder) target.append(choice("", placeholder));
  if (choices.some((option) => option.value === previous)) target.value = previous;
}

function renderRestartTargets() {
  const service = serviceStatuses.find((row) => row.service === get("restart-service").value);
  const targets = (service?.processes ?? []).filter((row) => row.process && !row.process.includes("ps-devtools-mcp"));
  setChoices("restart-targets", targets.map((row) => choice(row.process)), "暂无可重启进程");
}

async function loadServiceStatus() {
  const data = await api("api/services/status");
  serviceStatuses = data.services ?? [];
  table("service-status", ["服务", "分组", "进程", "状态", "PID", "运行信息"], serviceStatuses.flatMap((entry) => {
    const rows = entry.processes ?? [];
    const processRows = rows.map((item) => [entry.service, item.group, item.process, processBadge(item.state, item.expected), item.pid, item.detail]);
    if (entry.status_error === "status_partial") processRows.push([entry.service, "—", "—", badge("状态不完整", "warn"), "—", "—"]);
    return processRows.length ? processRows
      : [[entry.service, "—", "—", entry.status_error ? badge("查询失败", "bad") : badge("暂无进程"), "—", "—"]];
  }));
  table("service-runtime", ["服务", "二进制", "Go 版本", "构建版本", "VCS 修订", "VCS 时间"], serviceStatuses.flatMap((entry) => {
    const binaries = entry.runtime?.binaries ?? [];
    return binaries.length ? binaries.map((item) => [entry.service, item.name, item.go_version,
      item.version, item.vcs_revision, formatDate(item.vcs_time)])
      : [[entry.service, "版本未核验"]];
  }));
  setChoices("restart-service", serviceStatuses.filter((row) =>
    ["psl-be-partystar", "psl-be-room"].includes(row.service) && row.processes?.length)
    .map((row) => choice(row.service)), "暂无可重启服务");
  renderRestartTargets();
}

async function loadLogSources() {
  const data = await api("api/logs/sources");
  const sources = (data.sources ?? []).map((name) => choice("source:" + name, "进程 · " + name));
  const files = (data.files ?? []).map((file) => choice("file:" + file.name, "文件 · " + file.name));
  setChoices("log-target", [...sources, ...files], "暂无日志目标");
  get("logs-status").textContent = data.files_error ? "日志目录读取失败。" : "";
}

async function loadLogTail(form) {
  const target = form.elements.target.value;
  if (!target) return;
  const separator = target.indexOf(":");
  const query = new URLSearchParams({
    [target.slice(0, separator)]: target.slice(separator + 1),
    lines: form.elements.lines.value
  });
  get("logs-output").replaceChildren();
  const status = get("logs-status");
  status.textContent = "正在读取…";
  try {
    const data = await api("api/logs/tail?" + query);
    const files = data.files ?? [];
    get("logs-output").replaceChildren(...files.flatMap((file) => [
      text("h3", file.file), text("pre", file.error ? "日志读取失败。" : (file.lines ?? []).join("\n"))
    ]));
    status.textContent = files.length ? "" : "暂无日志。";
  } catch (error) {
    status.textContent = error.message;
  }
}

function resetFlowPreview() {
  flowGeneration++;
  flowPreview = undefined;
  get("flow-plan").hidden = true;
  get("flow-start").disabled = true;
}

async function loadFlowServices() {
  resetFlowPreview();
  const data = await api("api/ops/flow/services");
  setChoices("flow-service", (data.services ?? []).map((service) => choice(service)), "暂无已配置服务");
}

async function previewFlow(form) {
  resetFlowPreview();
  const generation = flowGeneration;
  const service = form.elements.service.value;
  const processes = form.elements.processes.value.split(",").map((value) => value.trim()).filter(Boolean);
  const status = get("flow-status");
  const query = new URLSearchParams({service});
  if (processes.length) query.set("processes", processes.join(","));
  status.textContent = "正在预演…";
  try {
    const plan = await api("api/ops/flow/plan?" + query);
    if (generation !== flowGeneration) return;
    flowPreview = {service, processes, output: plan.output};
    get("flow-plan").textContent = plan.output;
    get("flow-plan").hidden = false;
    get("flow-start").disabled = opsUpdating;
    status.textContent = "";
  } catch (error) {
    if (generation === flowGeneration) status.textContent = error.message;
  }
}

function loadOpsAudit() {
  return loadPage("ops-audit-next", "api/ops/audit", "", (items, empty) => {
    table("ops-audit", ["时间", "操作人", "操作", "服务", "目标", "结果", "详情"], items.map((item) =>
      [formatDate(item.created_at), item.actor, labels[item.action] || item.action, item.service,
        item.targets?.join("、"), labels[item.outcome] || item.outcome, item.detail]), empty);
  });
}

async function loadServices() {
  get("flow-start").hidden = !session?.csrf_token;
  get("restart-panel").hidden = !session?.csrf_token;
  const results = await Promise.allSettled([loadServiceStatus(), loadLogSources(), loadFlowServices(), loadOpsAudit()]);
  const names = ["服务状态", "日志源", "Flow 服务", "运维审计"];
  const failed = results.flatMap((result, index) => result.status === "rejected" ? [names[index] + "加载失败"] : []);
  if (failed.length) throw new Error(failed.join("，"));
}

async function runOperation(path, body, summary, statusId, button) {
  if (!session?.csrf_token || opsUpdating || !window.confirm(summary)) return;
  const status = get(statusId);
  opsUpdating = true;
  resetFlowPreview();
  button.disabled = true;
  status.textContent = "正在执行…";
  const display = (result) => {
    const outcome = result.outcome === "triggered" ? "Flow 已受理触发请求。" :
      result.outcome === "failed" ? "执行失败。" : (labels[result.outcome] || result.outcome);
    const id = result.deployment_id ? " 触发标识 " + result.deployment_id : "";
    const processes = (result.processes ?? []).map((row) => `${row.process} ${row.state ?? ""}`).join("、");
    status.textContent = [outcome + id, processes, result.audit_recorded ? "" : "运维审计未记录。"].filter(Boolean).join(" ");
  };
  try {
    display(await api(path, body));
  } catch (error) {
    if (typeof error.payload?.audit_recorded === "boolean") display(error.payload);
    else status.textContent = error.message;
  } finally {
    opsUpdating = false;
    button.disabled = false;
    get("flow-start").disabled = !flowPreview;
  }
  await loadOpsAudit();
}

function percent(success, count) {
  return count ? (100 * success / count).toFixed(1) + "%" : "—";
}

async function loadCallStats() {
  const request = ++statsRequest;
  const status = get("calls-stats-status");
  const ranking = get("calls-ranking");
  status.textContent = "正在加载统计…";
  for (const id of ["calls-totals", "calls-ranking", "calls-by-tool", "calls-by-actor"]) {
    get(id).replaceChildren();
  }
  const hours = Number(get("stats-filter").elements.window.value);
  const to = new Date();
  const from = new Date(to.getTime() - hours * 3600000);
  const query = new URLSearchParams({from: from.toISOString(), to: to.toISOString()});
  let data;
  try {
    data = await api("api/calls/stats?" + query);
  } catch (error) {
    if (request === statsRequest) status.textContent = "统计加载失败：" + error.message;
    return;
  }
  if (request !== statsRequest) return;
  const total = data.total;
  if (!total) {
    status.textContent = "暂无统计数据";
    return;
  }
  const tools = [...(data.by_tool ?? [])].sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
  const top = tools.filter((tool) => tool.count > 0).slice(0, 5);
  status.textContent = top.length ? "" : "当前统计窗口暂无工具调用";
  ranking.replaceChildren(...top.map(({name, count}) => {
    const row = document.createElement("li");
    const bar = document.createElement("progress");
    bar.max = top[0].count;
    bar.value = count;
    bar.setAttribute("aria-hidden", "true");
    const item = document.createElement("div");
    item.append(text("span", name), text("strong", count), bar);
    row.append(item);
    return row;
  }));
  metrics("calls-totals", [
    ["调用总数", total.count], ["成功率", percent(total.success, total.count)],
    ["工具错误", total.outcomes?.tool_error ?? 0], ["协议或参数错误", total.outcomes?.protocol_error ?? 0],
    ["维护停用", total.outcomes?.disabled ?? 0]
  ]);
  const columns = ["调用数", "成功", "成功率", "工具错误", "协议错误", "维护停用", "平均（ms）", "P95（ms）", "最大（ms）"];
  const rows = (buckets) => (buckets ?? []).map((bucket) => [bucket.name, bucket.count,
    bucket.success, percent(bucket.success, bucket.count), bucket.outcomes?.tool_error ?? 0,
    bucket.outcomes?.protocol_error ?? 0, bucket.outcomes?.disabled ?? 0,
    bucket.avg_ms?.toFixed(1), bucket.p95_ms, bucket.max_ms]);
  table("calls-by-tool", ["工具", ...columns], rows(tools));
  table("calls-by-actor", ["调用身份", ...columns], rows(data.by_actor));
}

async function loadObservability() {
  await Promise.all([loadCalls(), loadCallStats()]);
}

async function loadHealth() {
  const data = await api("api/health/modules");
  table("health-modules", ["模块", "状态", "模式", "检测耗时（ms）"], (data.modules ?? []).map((item) =>
    [item.module, !item.enabled ? badge("未启用") : item.ok === true ? badge("正常", "ok") :
      item.ok === false ? badge("异常", "bad") : badge("状态未知"), item.mode, item.duration_ms]));
}

function readConfig(form) {
  const fields = form.elements;
  let ranges;
  try {
    ranges = JSON.parse(fields.testbotRanges.value);
  } catch {
    throw new Error("TestBot 号段必须是有效的 JSON 数组或 null。");
  }
  if (ranges !== null && !Array.isArray(ranges)) {
    throw new Error("TestBot 号段必须是有效的 JSON 数组或 null。");
  }
  return {
    query_max_rows: fields.maxRows.valueAsNumber,
    settings: {
      redis_max_items: fields.redisMaxItems.valueAsNumber,
      readonly_api_timeout_sec: fields.apiTimeout.valueAsNumber,
      readonly_api_max_kb: fields.apiMaxKB.valueAsNumber,
      disabled_tools: Array.from(fields.disabledTools.selectedOptions, (option) => option.value),
      testbot_ranges: ranges
    }
  };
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
  return viewAction({overview: loadOverview, services: loadServices, config: loadConfig,
    calls: loadObservability, health: loadHealth}[page]);
}

get("overview-refresh").onclick = () => viewAction(loadOverview);
get("config-refresh").onclick = () => viewAction(loadConfig);
get("publish").onsubmit = (event) => {
  event.preventDefault();
  try {
    return changeConfig("publish", readConfig(event.currentTarget));
  } catch (error) {
    get("config-message").textContent = error.message;
  }
};
get("validate").onclick = async () => {
  const form = get("publish");
  if (!form.reportValidity()) return;
  const message = get("config-message");
  try {
    await api("api/config/validate", readConfig(form));
    message.textContent = "校验通过。";
  } catch (error) {
    message.textContent = error.message;
  }
};
get("services-refresh").onclick = () => viewAction(loadServices);
get("health-refresh").onclick = () => viewAction(loadHealth);
get("logs-filter").onsubmit = (event) => {
  event.preventDefault();
  return loadLogTail(event.currentTarget);
};
get("flow-form").oninput = () => {
  resetFlowPreview();
  get("flow-status").textContent = "";
};
get("flow-form").onsubmit = (event) => {
  event.preventDefault();
  return previewFlow(event.currentTarget);
};
get("flow-start").onclick = (event) => {
  if (!flowPreview) return;
  const {service, processes, output} = flowPreview;
  return viewAction(() => runOperation("api/ops/flow/start", {service, processes},
    `确认触发 Flow？\n服务：${service}\n${output}`, "flow-status", event.currentTarget));
};
get("restart-service").onchange = renderRestartTargets;
get("restart-form").onsubmit = (event) => {
  event.preventDefault();
  const service = event.currentTarget.elements.service.value;
  const processes = Array.from(event.currentTarget.elements.processes.selectedOptions, (option) => option.value);
  if (!service || !processes.length) return;
  return viewAction(() => runOperation("api/ops/processes/restart", {service, processes},
    `确认重启进程？\n服务：${service}\n进程：${processes.join("、")}`, "restart-status", get("restart-submit")));
};
get("stats-filter").onsubmit = (event) => {
  event.preventDefault();
  return viewAction(loadCallStats);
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
  session = await api("api/session");
  get("session").textContent = `${session.actor} · ${session.role === "admin" ? "管理员" : "查看者"}`;
  window.addEventListener("hashchange", showView);
  await showView();
});
