"use strict";

const SVG_NS = "http://www.w3.org/2000/svg";
const THEME_STORAGE_KEY = "psdt.theme.v1";
const LAYOUT_STORAGE_KEY = "psdt.layout.v1";
const DEFAULT_CARD_ORDER = ["calls-trend", "resource-telemetry", "service-matrix", "live-events", "system-meta"];

const get = (id) => document.getElementById(id);
const viewNames = ["overview", "services", "config", "calls", "health", "lab"];

const labels = {
  success: "成功", tool_error: "工具错误", protocol_error: "协议或参数错误",
  triggered: "已受理", rejected: "已拒绝", unknown: "结果不明",
  published: "已发布", baseline: "启动基线", unavailable: "不可用", disabled: "未启用",
  loaded: "已加载", not_loaded: "等待首次加载", failed: "同步失败", unsupported: "非直连 MySQL，暂不支持",
  publish: "发布", rollback: "回滚", timeout: "超时",
  flow_start: "触发 Flow", process_restart: "重启进程",
  mcp_call: "MCP 调用", config: "配置变更", ops: "运维操作",
  process_state: "进程状态", observation_gap: "观测恢复", audit_drop: "审计降级"
};

const errors = {
  invalid_input: "输入无效，请检查输入范围与号段格式。",
  invalid_filter: "筛选条件无效。时间范围最长为 30 天。",
  invalid_monitor_filter: "监控指标筛选参数无效。",
  monitor_unavailable: "资源采集未启用（需设置 PS_DEVTOOLS_MONITOR=1）。",
  monitor_target_forbidden: "目标服务或进程不在授权监控目录内。",
  monitor_busy: "监控查询繁忙，请稍后重试。",
  version_not_found: "源版本不存在。",
  version_conflict: "当前发布版本已变化。请核对最新版本差异后再操作。",
  backend_unsupported: "当前查询后端不支持热配置。",
  commit_unknown_read_current: "提交结果不明。请核对当前发布版本及审计记录。",
  storage_unavailable: "管理存储暂不可用。",
  call_stats_unavailable: "调用统计存储暂不可用。",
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
const expandedCards = new Set();
let latestSnapshot = null;
let latestSeries = null;
let eventCursor = "";
let eventFeed = [];
let eventGapDetected = false;
let versionCache = [];
let flowPreview;
let flowGeneration = 0;
let opsUpdating = false;
let statsRequest = 0;
let seriesRequest = 0;
let draftValidated = false;
let jsonModeActive = false;
let jsonDirtyInvalid = false;
let lastValidRangesState = {mode: "inherit", rows: [{prefix: "55501000", from: 0, to: 9}]};
let drawerState = {open: false, service: "", process: "", trigger: null};
let cmdkCandidates = [];
let cmdkIndex = 0;
let pollFailures = 0;
let nextPollAt = 0;
let lastSeriesPollAt = 0;
const inflightReads = new Map();

function text(tag, value, className) {
  const node = document.createElement(tag);
  node.textContent = value ?? "—";
  if (className) node.className = className;
  return node;
}

function svgEl(tag, attrs = {}) {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [key, value] of Object.entries(attrs)) {
    if (value !== undefined && value !== null) node.setAttribute(key, String(value));
  }
  return node;
}

function badge(label, tone = "neutral") {
  const item = text("span", label);
  item.className = "badge" + (tone && tone !== "neutral" ? " badge-" + tone : "");
  return item;
}

function inferProcessGroup(name) {
  if (!name) return "other";
  let clean = String(name);
  const colon = clean.indexOf(":");
  if (colon >= 0) clean = clean.slice(colon + 1);
  if (clean.startsWith("go.ps_")) clean = clean.slice(6);
  for (const part of clean.split(".")) {
    if (part === "http" || part === "rpc" || part === "cmd" || part === "cache") return part;
  }
  return "other";
}

function isProcessAbnormal(item) {
  if (!item || !item.state) return true;
  if (["BACKOFF", "FATAL", "EXITED", "UNKNOWN"].includes(item.state)) return true;
  if (item.state === "STOPPED" && item.expected !== "stopped") return true;
  return false;
}

function processBadge(state, expected) {
  if (state === "STOPPED" && expected === "stopped") return badge("STOPPED · 预期停止");
  const tone = state === "RUNNING" ? "ok" :
    ["BACKOFF", "FATAL", "EXITED"].includes(state) ? "bad" :
    ["STARTING", "STOPPING", "STOPPED", "UNKNOWN"].includes(state) ? "warn" : "neutral";
  return badge(state || "状态未知", tone);
}

function formatDate(value) {
  return value && !String(value).startsWith("0001-") ? new Date(value).toLocaleString("zh-CN") : "—";
}

function formatShortTime(value) {
  if (!value) return "—";
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? "—" : d.toLocaleTimeString("zh-CN", {hour: "2-digit", minute: "2-digit", second: "2-digit"});
}

function formatBytes(bytes) {
  if (bytes == null || !Number.isFinite(bytes)) return "—";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let val = bytes / 1024;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val.toFixed(val >= 100 ? 0 : 1)} ${units[idx]}`;
}

function formatRate(bps) {
  return bps == null || !Number.isFinite(bps) ? "—" : `${formatBytes(bps)}/s`;
}

function formatPct(value) {
  return value == null || !Number.isFinite(value) ? "—" : `${value.toFixed(1)}%`;
}

function version(value) {
  return value == null ? "—" : value === 0 ? "启动基线" : String(value);
}

function percent(success, count) {
  return count ? (100 * success / count).toFixed(1) + "%" : "—";
}

async function api(path, body) {
  const key = body === undefined ? String(path) : "";
  if (key && inflightReads.has(key)) {
    return inflightReads.get(key);
  }
  const options = body === undefined ? {} : {
    method: "POST",
    headers: {"Content-Type": "application/json", "X-Devtools-CSRF": session?.csrf_token ?? ""},
    body: JSON.stringify(body)
  };
  const task = (async () => {
    const response = await fetch(path, {...options, credentials: "same-origin", redirect: "error"});
    const payload = await response.json();
    if (!response.ok) {
      const failure = new Error(errors[payload.error] || `请求失败（${response.status}）`);
      failure.code = payload.error;
      failure.status = response.status;
      failure.payload = payload;
      throw failure;
    }
    return payload;
  })();
  if (key) {
    const clear = () => inflightReads.delete(key);
    inflightReads.set(key, task);
    task.then(clear, clear);
  }
  return task;
}

function updateTopbarSync(state, detail) {
  const pill = get("sync-pill");
  const stamp = get("last-refresh");
  if (pill) {
    pill.textContent = detail;
    pill.className = "pill" + (state ? " pill-" + state : "");
  }
  if (stamp && state !== "bad") {
    stamp.textContent = "最后刷新 " + formatShortTime(new Date().toISOString());
  }
}

function metrics(id, values) {
  const target = get(id);
  if (!target) return;
  target.replaceChildren(...values.map(([label, value]) => {
    const item = document.createElement("div");
    const isElement = value && typeof value === "object" && "tagName" in value;
    const detail = isElement ? document.createElement("dd") : text("dd", value);
    if (isElement) detail.append(value);
    item.append(text("dt", label), detail);
    return item;
  }));
}

function table(id, captions, data, empty = "暂无记录") {
  const container = get(id);
  if (!container) return;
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
      if (value && typeof value === "object" && "tagName" in value) cell.append(value);
      else cell.textContent = value ?? "—";
    }
  }
  container.replaceChildren(result);
}

/* ---------------- SVG Telemetry Renderers (Zero Inline Styles) ---------------- */

function renderSeriesSVG(containerId, summaryId, series, showLatency = false) {
  const container = get(containerId);
  const summary = get(summaryId);
  if (!container) return;
  const buckets = series?.buckets ?? [];
  if (!buckets.length) {
    container.replaceChildren(text("p", "当前窗口暂无分时数据", "chart-empty"));
    if (summary) summary.textContent = "暂无分时桶记录";
    return;
  }
  const totalCalls = series.total?.total ?? 0;
  const errCalls = (series.total?.tool_error ?? 0) + (series.total?.protocol_error ?? 0);
  const disabledCalls = series.total?.disabled ?? 0;
  const p95Text = series.total?.p95_ms != null ? `${series.total.p95_ms} ms` :
    series.percentile_state === "sample_limit_exceeded" ? "超 10,000 上限省略" : "—";
  if (summary) {
    summary.textContent = `总调用 ${totalCalls} · 成功 ${series.total?.success ?? 0} · 错误 ${errCalls} · 停用拦截 ${disabledCalls} · P95 ${p95Text}（步长 ${series.step_sec}s）`;
  }

  const W = 640;
  const H = showLatency ? 196 : 228;
  const padL = 42;
  const padR = showLatency ? 44 : 16;
  const padT = 14;
  const padB = 26;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;

  const rawMax = Math.max(1, ...buckets.map((b) => b.total ?? 0));
  const stepUnit = Math.max(1, Math.ceil(rawMax / 15) * 5);
  const maxCount = Math.max(3, Math.ceil(rawMax / (stepUnit * 3)) * stepUnit * 3);
  const p95Values = buckets.map((b) => b.p95_ms).filter((v) => v != null);
  const maxP95 = Math.max(1, ...p95Values, 10);

  const svg = svgEl("svg", {viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: "xMidYMid meet"});
  for (let tick = 0; tick <= 3; tick++) {
    const ratio = tick / 3;
    const y = (padT + plotH - ratio * plotH).toFixed(1);
    svg.append(svgEl("line", {x1: padL, y1: y, x2: W - padR, y2: y, class: "svg-grid-line"}));
    const label = svgEl("text", {x: padL - 6, y: Number(y) + 3.5, "text-anchor": "end", class: "svg-axis-label"});
    label.textContent = String(Math.round(maxCount * ratio));
    svg.append(label);
  }

  const xAt = (i) => padL + (buckets.length === 1 ? plotW / 2 : (i / (buckets.length - 1)) * plotW);
  const yCount = (v) => padT + plotH - (Math.min(v, maxCount) / maxCount) * plotH;
  const yLat = (v) => padT + plotH - (Math.min(v, maxP95) / maxP95) * plotH;

  const coords = buckets.map((b, i) => [xAt(i), yCount(b.total ?? 0)]);
  const lineD = coords.map(([x, y], i) => `${i === 0 ? "M" : "L"}${x.toFixed(1)},${y.toFixed(1)}`).join(" ");
  const areaD = `${lineD} L${coords.at(-1)[0].toFixed(1)},${(padT + plotH).toFixed(1)} L${coords[0][0].toFixed(1)},${(padT + plotH).toFixed(1)} Z`;
  svg.append(svgEl("path", {d: areaD, class: "svg-area-cyan"}));

  const barW = Math.max(2.5, Math.min(10, plotW / Math.max(buckets.length * 1.4, 8)));
  buckets.forEach((b, i) => {
    const bad = (b.tool_error ?? 0) + (b.protocol_error ?? 0);
    const dis = b.disabled ?? 0;
    const x = xAt(i) - barW / 2;
    if (bad > 0) {
      const top = yCount(bad);
      svg.append(svgEl("rect", {x: x.toFixed(1), y: top.toFixed(1), width: barW.toFixed(1), height: Math.max(2, padT + plotH - top).toFixed(1), rx: 1.5, class: "svg-bar-bad"}));
    } else if (dis > 0) {
      const top = yCount(dis);
      svg.append(svgEl("rect", {x: x.toFixed(1), y: top.toFixed(1), width: barW.toFixed(1), height: Math.max(2, padT + plotH - top).toFixed(1), rx: 1.5, class: "svg-bar-warn"}));
    }
    if (b.partial) {
      svg.append(svgEl("line", {x1: xAt(i).toFixed(1), y1: padT, x2: xAt(i).toFixed(1), y2: padT + plotH, class: "svg-partial-marker"}));
    }
  });

  svg.append(svgEl("path", {d: lineD, class: "svg-line-cyan"}));

  if (showLatency && p95Values.length > 0) {
    const latPts = [];
    buckets.forEach((b, i) => {
      if (b.p95_ms != null) latPts.push(`${latPts.length === 0 ? "M" : "L"}${xAt(i).toFixed(1)},${yLat(b.p95_ms).toFixed(1)}`);
    });
    if (latPts.length > 0) svg.append(svgEl("path", {d: latPts.join(" "), class: "svg-line-violet"}));
    const latAxis = svgEl("text", {x: W - 4, y: padT + 8, "text-anchor": "end", class: "svg-axis-label"});
    latAxis.textContent = `${maxP95}ms`;
    svg.append(latAxis);
  }

  for (const idx of [0, Math.floor((buckets.length - 1) / 2), buckets.length - 1]) {
    if (!buckets[idx]) continue;
    const tLabel = svgEl("text", {
      x: xAt(idx).toFixed(1),
      y: H - 6,
      "text-anchor": idx === 0 ? "start" : idx === buckets.length - 1 ? "end" : "middle",
      class: "svg-axis-label"
    });
    tLabel.textContent = formatShortTime(buckets[idx].at);
    svg.append(tLabel);
  }
  container.replaceChildren(svg);
}

function renderRadialGauge(title, pctValue, subLabel) {
  const box = text("div", "", "gauge-item");
  const r = 36;
  const circ = 2 * Math.PI * r;
  const valid = pctValue != null && Number.isFinite(pctValue);
  const clamped = valid ? Math.max(0, Math.min(100, pctValue)) : 0;
  const offset = circ * (1 - clamped / 100);
  const tone = !valid ? "tone-muted" : clamped >= 90 ? "tone-bad" : clamped >= 75 ? "tone-warn" : "tone-ok";

  const svg = svgEl("svg", {viewBox: "0 0 96 96", "aria-hidden": "true"});
  svg.append(
    svgEl("circle", {cx: 48, cy: 48, r, class: "gauge-track"}),
    svgEl("circle", {
      cx: 48, cy: 48, r,
      "stroke-dasharray": circ.toFixed(1),
      "stroke-dashoffset": offset.toFixed(1),
      class: `gauge-arc ${tone}`
    })
  );
  const label = svgEl("text", {x: 48, y: 48, class: "gauge-num"});
  label.textContent = valid ? `${clamped.toFixed(0)}%` : "—";
  svg.append(label);
  box.append(svg, text("span", title, "gauge-caption"), text("span", subLabel, "gauge-sub"));
  return box;
}

function renderHistorySVG(containerId, summaryId, history, unitHint) {
  const container = get(containerId);
  const summary = get(summaryId);
  if (!container) return;
  const points = (history?.points ?? []).filter((p) => p && p.value != null);
  if (!points.length) {
    container.replaceChildren(text("p", "暂无历史采样点（需采集器运行至少 1 个周期）", "chart-empty"));
    if (summary && !summary.textContent) summary.textContent = "等待历史样本…";
    return;
  }
  const fmt = (val) => unitHint === "bytes" || history.unit === "bytes" ? formatBytes(val) :
    unitHint === "percent" || history.unit === "percent" ? formatPct(val) :
    Number.isInteger(val) ? String(val) : val.toFixed(2);
  const latest = points.at(-1).value;
  const peak = Math.max(...points.map((p) => p.max ?? p.value));
  if (summary) {
    const trunc = history.truncated ? " · 已按内存预算淘汰更早样本" : "";
    summary.textContent = `最新 ${fmt(latest)} · 峰值 ${fmt(peak)} · 步长 ${history.step_sec}s${trunc}`;
  }

  const W = 520;
  const H = 114;
  const padL = 46;
  const padR = 12;
  const padT = 12;
  const padB = 20;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;
  const maxVal = Math.max(peak, 1);
  const xAt = (i) => padL + (points.length === 1 ? plotW / 2 : (i / (points.length - 1)) * plotW);
  const yAt = (v) => padT + plotH - (Math.max(0, Math.min(v, maxVal)) / maxVal) * plotH;

  const svg = svgEl("svg", {viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: "xMidYMid meet"});
  for (const ratio of [0, 0.5, 1]) {
    const gy = (padT + plotH - ratio * plotH).toFixed(1);
    svg.append(svgEl("line", {x1: padL, y1: gy, x2: W - padR, y2: gy, class: "svg-grid-line"}));
  }
  const topLabel = svgEl("text", {x: padL - 6, y: padT + 4, "text-anchor": "end", class: "svg-axis-label"});
  topLabel.textContent = fmt(maxVal);
  const zeroLabel = svgEl("text", {x: padL - 6, y: padT + plotH + 3, "text-anchor": "end", class: "svg-axis-label"});
  zeroLabel.textContent = "0";
  svg.append(topLabel, zeroLabel);
  if (points.length > 1) {
    const upper = points.map((p, i) => `${i === 0 ? "M" : "L"}${xAt(i).toFixed(1)},${yAt(p.max ?? p.value).toFixed(1)}`).join(" ");
    const lower = [...points].reverse().map((p, revIdx) => {
      const i = points.length - 1 - revIdx;
      return `L${xAt(i).toFixed(1)},${yAt(p.min ?? p.value).toFixed(1)}`;
    }).join(" ");
    svg.append(svgEl("path", {d: `${upper} ${lower} Z`, class: "svg-band-cyan"}));
    const line = points.map((p, i) => `${i === 0 ? "M" : "L"}${xAt(i).toFixed(1)},${yAt(p.value).toFixed(1)}`).join(" ");
    svg.append(svgEl("path", {d: line, class: "svg-line-cyan"}));
  }
  const lastX = xAt(points.length - 1);
  const lastY = yAt(latest);
  svg.append(svgEl("circle", {cx: lastX.toFixed(1), cy: lastY.toFixed(1), r: 3.5, class: "svg-dot-cyan"}));
  const startText = svgEl("text", {x: padL, y: H - 5, "text-anchor": "start", class: "svg-axis-label"});
  startText.textContent = formatShortTime(points[0].at);
  const endText = svgEl("text", {x: W - padR, y: H - 5, "text-anchor": "end", class: "svg-axis-label"});
  endText.textContent = formatShortTime(points.at(-1).at);
  svg.append(startText, endText);
  container.replaceChildren(svg);
}

/* ---------------- Strict TestBot Ranges Lexer/Parser (T05) ---------------- */

function parseStrictRangesJSON(rawText) {
  const src = String(rawText ?? "").trim();
  if (!src) {
    throw new Error("TestBot 号段不能为空，请填写 null、[] 或预留号段 JSON 数组。");
  }
  let pos = 0;
  const skipWS = () => {
    while (pos < src.length && (src[pos] === " " || src[pos] === "\t" || src[pos] === "\n" || src[pos] === "\r")) pos++;
  };
  const parseString = () => {
    if (src[pos] !== '"') throw new Error("TestBot 号段 JSON 字符串缺少双引号。");
    pos++;
    let out = "";
    while (pos < src.length) {
      const ch = src[pos++];
      if (ch === '"') return out;
      if (ch === "\\") {
        const esc = src[pos++];
        if (esc === '"' || esc === "\\" || esc === "/") out += esc;
        else throw new Error("TestBot 号段字段不支持转义字符。");
      } else if (ch.charCodeAt(0) < 0x20) {
        throw new Error("TestBot 号段包含非法控制字符。");
      } else {
        out += ch;
      }
    }
    throw new Error("TestBot 号段 JSON 字符串未闭合。");
  };
  const parseInteger = () => {
    const start = pos;
    if (src[pos] === "-") pos++;
    if (pos >= src.length || src[pos] < "0" || src[pos] > "9") {
      throw new Error("TestBot 号段数值无效。");
    }
    if (src[pos] === "0" && pos + 1 < src.length && src[pos + 1] >= "0" && src[pos + 1] <= "9") {
      throw new Error("TestBot 号段数字不能包含前导 0。");
    }
    while (pos < src.length && src[pos] >= "0" && src[pos] <= "9") pos++;
    if (pos < src.length && (src[pos] === "." || src[pos] === "e" || src[pos] === "E")) {
      throw new Error("TestBot 号段 from/to 必须为整数。");
    }
    return Number(src.slice(start, pos));
  };

  skipWS();
  if (src.slice(pos, pos + 4) === "null") {
    pos += 4;
    skipWS();
    if (pos !== src.length) throw new Error("TestBot 号段 null 后存在多余内容。");
    return null;
  }
  if (src[pos] !== "[") {
    throw new Error("TestBot 号段必须是有效的 JSON 数组或 null。");
  }
  pos++;
  skipWS();
  if (src[pos] === "]") {
    pos++;
    skipWS();
    if (pos !== src.length) throw new Error("TestBot 号段数组后存在多余内容。");
    return [];
  }

  const ranges = [];
  while (pos < src.length) {
    skipWS();
    if (src[pos] !== "{") {
      throw new Error(`TestBot 号段第 ${ranges.length + 1} 项必须是对象。`);
    }
    pos++;
    const seen = new Set();
    const item = {};
    skipWS();
    if (src[pos] === "}") {
      throw new Error(`TestBot 号段第 ${ranges.length + 1} 项缺少 prefix、from、to。`);
    }
    while (pos < src.length) {
      skipWS();
      const key = parseString();
      if (key !== "prefix" && key !== "from" && key !== "to") {
        throw new Error(`TestBot 号段第 ${ranges.length + 1} 项存在未知字段 ${key}。`);
      }
      if (seen.has(key)) {
        throw new Error(`TestBot 号段第 ${ranges.length + 1} 项存在重复字段 ${key}。`);
      }
      seen.add(key);
      skipWS();
      if (src[pos] !== ":") throw new Error(`TestBot 号段第 ${ranges.length + 1} 项缺少冒号。`);
      pos++;
      skipWS();
      if (key === "prefix") {
        if (src[pos] !== '"') throw new Error(`TestBot 号段第 ${ranges.length + 1} 项 prefix 必须是数字字符串。`);
        item.prefix = parseString();
      } else {
        item[key] = parseInteger();
      }
      skipWS();
      if (src[pos] === ",") {
        pos++;
        continue;
      }
      if (src[pos] === "}") {
        pos++;
        break;
      }
      throw new Error(`TestBot 号段第 ${ranges.length + 1} 项对象语法错误。`);
    }
    if (seen.size !== 3) {
      throw new Error(`TestBot 号段第 ${ranges.length + 1} 项必须同时提供 prefix、from 和 to。`);
    }
    ranges.push(item);
    skipWS();
    if (src[pos] === ",") {
      pos++;
      continue;
    }
    if (src[pos] === "]") {
      pos++;
      break;
    }
    throw new Error("TestBot 号段 JSON 数组语法错误。");
  }
  skipWS();
  if (pos !== src.length) {
    throw new Error("TestBot 号段 JSON 末尾存在多余字符。");
  }
  validateRangesList(ranges);
  return ranges;
}

function validateRangesList(ranges) {
  if (!Array.isArray(ranges) || ranges.length === 0 || ranges.length > 100) {
    throw new Error("TestBot 号段数组需包含 1 至 100 条规则。");
  }
  let total = 0;
  for (let i = 0; i < ranges.length; i++) {
    const r = ranges[i];
    if (typeof r.prefix !== "string" || !/^[1-9][0-9]{3,12}$/.test(r.prefix)) {
      throw new Error(`TestBot 号段第 ${i + 1} 项 prefix 必须为 4–13 位非 0 开头纯数字。`);
    }
    if (!Number.isInteger(r.from) || !Number.isInteger(r.to) || r.from < 0 || r.from > r.to || r.to > 99) {
      throw new Error(`TestBot 号段第 ${i + 1} 项须满足整数 0 <= from <= to <= 99。`);
    }
    for (let j = 0; j < i; j++) {
      const prev = ranges[j];
      if (prev.prefix === r.prefix && prev.from <= r.to && r.from <= prev.to) {
        throw new Error(`TestBot 号段第 ${j + 1} 项与第 ${i + 1} 项区间重叠。`);
      }
    }
    total += r.to - r.from + 1;
    if (total > 100) {
      throw new Error(`TestBot 号段合计覆盖 ${total} 个号码，超过上限 100。`);
    }
  }
  return total;
}

function getLastValidRangesState() {
  return {
    mode: lastValidRangesState.mode,
    rows: lastValidRangesState.rows.map((r) => ({...r}))
  };
}

function formatRangeValue(ranges) {
  if (ranges == null) return "沿用启动配置 (null)";
  if (Array.isArray(ranges) && ranges.length === 0) return "全部停用 ([])";
  const count = ranges.reduce((acc, r) => acc + (Number(r.to) - Number(r.from) + 1), 0);
  return `${ranges.length} 段 / ${count} 号 (${ranges.map((r) => `${r.prefix}[${String(r.from).padStart(2, "0")}..${String(r.to).padStart(2, "0")}]`).join(", ")})`;
}

function setRangesState(rangesValue) {
  if (rangesValue === null || rangesValue === undefined) {
    lastValidRangesState = {mode: "inherit", rows: lastValidRangesState.rows.length ? lastValidRangesState.rows : [{prefix: "55501000", from: 0, to: 4}]};
  } else if (Array.isArray(rangesValue) && rangesValue.length === 0) {
    lastValidRangesState = {mode: "disable", rows: lastValidRangesState.rows.length ? lastValidRangesState.rows : [{prefix: "55501000", from: 0, to: 4}]};
  } else if (Array.isArray(rangesValue)) {
    lastValidRangesState = {
      mode: "custom",
      rows: rangesValue.map((r) => ({prefix: String(r.prefix ?? ""), from: Number(r.from ?? 0), to: Number(r.to ?? 0)}))
    };
  }
  jsonDirtyInvalid = false;
  const errEl = get("ranges-error");
  if (errEl) errEl.textContent = "";
  syncRangesUIToState(true);
}

function syncRangesUIToState(writeTextarea) {
  const mode = lastValidRangesState.mode;
  const rInherit = get("ranges-mode-inherit");
  const rDisable = get("ranges-mode-disable");
  const rCustom = get("ranges-mode-custom");
  if (rInherit) rInherit.checked = mode === "inherit";
  if (rDisable) rDisable.checked = mode === "disable";
  if (rCustom) rCustom.checked = mode === "custom";

  const visualPanel = get("ranges-visual-panel");
  const jsonPanel = get("ranges-json-panel");
  if (visualPanel) visualPanel.hidden = jsonModeActive || mode !== "custom";
  if (jsonPanel) jsonPanel.hidden = !jsonModeActive;

  renderVisualRangeRows();
  updateRangesCoverageBadge();

  if (writeTextarea) {
    const form = get("publish");
    if (form?.elements?.testbotRanges) {
      const value = mode === "inherit" ? null : mode === "disable" ? [] : lastValidRangesState.rows;
      form.elements.testbotRanges.value = JSON.stringify(value, null, 2);
    }
  }
}

function updateRangesCoverageBadge() {
  const cov = get("ranges-coverage");
  if (!cov) return;
  if (lastValidRangesState.mode === "inherit") {
    cov.textContent = "沿用启动配置 (null)";
    cov.className = "badge";
    return;
  }
  if (lastValidRangesState.mode === "disable") {
    cov.textContent = "预留号段全部停用 ([])";
    cov.className = "badge badge-warn";
    return;
  }
  try {
    const total = validateRangesList(lastValidRangesState.rows);
    cov.textContent = `合计覆盖 ${total} / 100 个预留号码`;
    cov.className = "badge badge-ok";
    if (!jsonDirtyInvalid && get("ranges-error")) get("ranges-error").textContent = "";
  } catch (err) {
    cov.textContent = "号段待修正";
    cov.className = "badge badge-bad";
    if (get("ranges-error")) get("ranges-error").textContent = err.message;
  }
}

function renderVisualRangeRows() {
  const container = get("ranges-rows");
  if (!container) return;
  container.replaceChildren(...lastValidRangesState.rows.map((row, index) => {
    const wrap = text("div", "", "range-row");
    const pInput = document.createElement("input");
    pInput.type = "text";
    pInput.value = row.prefix;
    pInput.placeholder = "如 55501000";
    pInput.maxLength = 13;
    const pLabel = text("label", "号码前缀 (4–13位)");
    pLabel.append(pInput);

    const fInput = document.createElement("input");
    fInput.type = "number";
    fInput.min = "0";
    fInput.max = "99";
    fInput.value = String(row.from);
    const fLabel = text("label", "起始后缀 (0–99)");
    fLabel.append(fInput);

    const tInput = document.createElement("input");
    tInput.type = "number";
    tInput.min = "0";
    tInput.max = "99";
    tInput.value = String(row.to);
    const tLabel = text("label", "截止后缀 (0–99)");
    tLabel.append(tInput);

    const preview = text("div", "", "range-preview");
    const refreshRowPreview = () => {
      const count = Number.isInteger(row.from) && Number.isInteger(row.to) && row.to >= row.from ? row.to - row.from + 1 : 0;
      preview.textContent = row.prefix && count > 0
        ? `${row.prefix}${String(row.from).padStart(2, "0")} ~ ${row.prefix}${String(row.to).padStart(2, "0")} (${count} 号)`
        : "区间待完善";
    };
    refreshRowPreview();

    const onRowEdit = () => {
      row.prefix = pInput.value.trim();
      row.from = Number.parseInt(fInput.value, 10);
      row.to = Number.parseInt(tInput.value, 10);
      refreshRowPreview();
      const form = get("publish");
      if (form?.elements?.testbotRanges) {
        form.elements.testbotRanges.value = JSON.stringify(lastValidRangesState.rows, null, 2);
      }
      updateRangesCoverageBadge();
      markDraftEdited();
    };
    pInput.oninput = onRowEdit;
    fInput.oninput = onRowEdit;
    tInput.oninput = onRowEdit;

    const delBtn = text("button", "删除", "ghost-btn");
    delBtn.type = "button";
    delBtn.disabled = lastValidRangesState.rows.length <= 1;
    delBtn.onclick = () => {
      lastValidRangesState.rows.splice(index, 1);
      syncRangesUIToState(true);
      markDraftEdited();
    };

    wrap.append(pLabel, fLabel, tLabel, preview, delBtn);
    return wrap;
  }));
}

function syncRangesFromJSONInput() {
  const form = get("publish");
  const raw = form?.elements?.testbotRanges?.value ?? "";
  try {
    const parsed = parseStrictRangesJSON(raw);
    setRangesState(parsed);
    markDraftEdited();
    return true;
  } catch (err) {
    jsonDirtyInvalid = true;
    if (get("ranges-error")) get("ranges-error").textContent = err.message;
    markDraftEdited();
    return false;
  }
}

/* ---------------- Config 3-Way Compare & Draft/Rollback Diff (T05) ---------------- */

const labConfigFields = [
  ["concurrency", "Test Lab 并发 Run 上限", 4],
  ["default_budget", "Test Lab 默认调用预算", 16],
  ["max_budget", "Test Lab 单 Run 预算上限", 64],
  ["requests_per_minute", "Test Lab 与旧入口每分钟请求上限", 64],
  ["idle_timeout_minutes", "Test Lab 空闲超时（分钟）", 30],
  ["retention_days", "Test Lab 报告保留（天）", 30]
];
const labSwitchLabel = (enabled) => enabled ? "启用" : "停用";

function configMetrics(id, snapshot) {
  if (!snapshot) return;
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
    ["TestBot 预留号段", formatRangeValue(settings?.testbot_ranges)],
    ["Test Lab 发布开关", snapshot.published ? labSwitchLabel((snapshot.published.settings ?? snapshot.settings)?.test_lab?.enabled) : null],
    ["Test Lab 实际状态", labAvailabilityLabel(snapshot.test_lab_status)],
    ["最近同步检查", formatDate(live?.checked_at)]
  ]);
}

function renderConfigTriCompare(snapshot) {
  if (!snapshot) return;
  const baseSet = snapshot.baseline_settings ?? {};
  const pubSet = snapshot.published?.settings ?? snapshot.settings ?? {};
  const effSnap = snapshot.effective?.snapshot ?? {};
  const effSet = effSnap.settings ?? effSnap;
  const rows = [
    ["直连 MySQL 行数上限", snapshot.baseline_rows, snapshot.published?.max_rows, snapshot.supported ? effSnap.max_rows : "不支持"],
    ["Redis 条目上限", baseSet.redis_max_items, pubSet.redis_max_items, effSet.redis_max_items],
    ["只读 API 超时（秒）", baseSet.readonly_api_timeout_sec, pubSet.readonly_api_timeout_sec, effSet.readonly_api_timeout_sec],
    ["只读 API 响应上限（KB）", baseSet.readonly_api_max_kb, pubSet.readonly_api_max_kb, effSet.readonly_api_max_kb],
    ["停用工具", (baseSet.disabled_tools ?? []).join("、") || "无", (pubSet.disabled_tools ?? []).join("、") || "无", (effSet.disabled_tools ?? []).join("、") || "无"],
    ["TestBot 预留号段", formatRangeValue(baseSet.testbot_ranges ?? null), formatRangeValue(pubSet.testbot_ranges ?? null), formatRangeValue(effSet.testbot_ranges ?? null)],
    ["Test Lab 开关", labSwitchLabel(baseSet.test_lab?.enabled), labSwitchLabel(pubSet.test_lab?.enabled), effSet.test_lab ? labSwitchLabel(effSet.test_lab.enabled) : null],
    ...labConfigFields.map(([key, label, baseline]) =>
      [label, baseSet.test_lab?.[key] ?? baseline, pubSet.test_lab?.[key] ?? baseline, effSet.test_lab?.[key]])
  ].map(([name, bVal, pVal, eVal]) => {
    const synced = String(pVal ?? "") === String(eVal ?? "");
    return [name, bVal, pVal, eVal, synced ? badge("已对齐", "ok") : badge("待同步 / 差异", "warn")];
  });
  table("config-tri-compare", ["配置项", "启动基线", "已发布版本", "实际生效快照", "一致性"], rows);
}

function computeSettingsDiff(oldRows, oldSet, newRows, newSet) {
  const diffs = [];
  const pushIf = (label, a, b) => {
    if (String(a) !== String(b)) diffs.push({label, oldVal: String(a), newVal: String(b)});
  };
  pushIf("MySQL 行数上限", oldRows ?? "—", newRows ?? "—");
  pushIf("Redis 条目上限", oldSet?.redis_max_items ?? 500, newSet?.redis_max_items ?? 500);
  pushIf("只读 API 超时（秒）", oldSet?.readonly_api_timeout_sec ?? 12, newSet?.readonly_api_timeout_sec ?? 12);
  pushIf("只读 API 响应上限（KB）", oldSet?.readonly_api_max_kb ?? 2048, newSet?.readonly_api_max_kb ?? 2048);
  const oldTools = [...(oldSet?.disabled_tools ?? [])].sort().join("、") || "无";
  const newTools = [...(newSet?.disabled_tools ?? [])].sort().join("、") || "无";
  pushIf("停用工具", oldTools, newTools);
  pushIf("TestBot 预留号段", formatRangeValue(oldSet?.testbot_ranges ?? null), formatRangeValue(newSet?.testbot_ranges ?? null));
  pushIf("Test Lab 开关", labSwitchLabel(oldSet?.test_lab?.enabled), labSwitchLabel(newSet?.test_lab?.enabled));
  for (const [key, label, baseline] of labConfigFields) {
    pushIf(label, oldSet?.test_lab?.[key] ?? baseline, newSet?.test_lab?.[key] ?? baseline);
  }
  return diffs;
}

function markDraftEdited() {
  draftValidated = false;
  const vBadge = get("config-validation-badge");
  if (vBadge) vBadge.textContent = "草稿已修改 · 提交前建议重新校验";
  renderDraftDiff();
}

function renderDraftDiff() {
  const box = get("config-draft-diff");
  const form = get("publish");
  if (!box || !form || !config?.published) return;
  let draft;
  try {
    draft = readConfig(form);
  } catch (err) {
    box.replaceChildren(text("p", "草稿存在格式错误，修正后展示 Diff：" + err.message, "inline-error"));
    return;
  }
  const diffs = computeSettingsDiff(config.published.max_rows, config.published.settings ?? config.settings, draft.query_max_rows, draft.settings);
  if (!diffs.length) {
    box.replaceChildren(text("p", "当前草稿与已发布版本无字段差异。", "notice"));
    return;
  }
  box.replaceChildren(...diffs.map((d) => {
    const row = text("div", "", "diff-row");
    row.append(text("strong", d.label), text("span", d.oldVal, "diff-old"), text("span", "→"), text("span", d.newVal, "diff-new"));
    return row;
  }));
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
    badge("尽力记录", "ok")], ...counts]);
}

/* ---------------- Overview Cockpit & Telemetry (T02 + T03 + T04) ---------------- */

function renderServiceHealthKPI() {
  const card = get("kpi-services");
  const badgeEl = get("kpi-services-badge");
  const valEl = get("kpi-services-value");
  const subEl = get("kpi-services-sub");
  const jumpBtn = get("kpi-jump-abnormal");
  if (!card || !valEl || !subEl || !badgeEl) return;

  let running = 0;
  let abnormal = 0;
  let expectedStop = 0;
  let unknown = 0;
  let failedServices = 0;
  let partialServices = 0;

  for (const svc of serviceStatuses) {
    if (svc.status_error === "status_failed" || svc.status_error === "status_unavailable") failedServices++;
    else if (svc.status_error === "status_partial") partialServices++;
    for (const proc of svc.processes ?? []) {
      if (proc.state === "RUNNING") running++;
      else if (proc.state === "STOPPED" && proc.expected === "stopped") expectedStop++;
      else if (proc.state === "UNKNOWN") unknown++;
      else abnormal++;
    }
  }

  valEl.textContent = `${running} 运行 / ${abnormal} 异常 / ${unknown} 未知`;
  const hasGap = failedServices > 0 || partialServices > 0 || unknown > 0;
  let tone = "neutral";
  let label = "无进程数据";
  if (failedServices > 0 || abnormal > 0) {
    tone = "bad";
    label = failedServices > 0 ? `${failedServices} 服务查询失败` : "存在异常进程";
  } else if (hasGap || serviceStatuses.length === 0) {
    tone = "warn";
    label = partialServices > 0 || unknown > 0 ? "状态不完整" : "目录为空";
  } else if (running > 0 || expectedStop > 0) {
    tone = "ok";
    label = "全部受控正常";
  }
  card.dataset.tone = tone;
  badgeEl.className = "badge" + (tone !== "neutral" ? " badge-" + tone : "");
  badgeEl.textContent = label;
  subEl.textContent = `${serviceStatuses.length} 个服务 · 预期停止 ${expectedStop}`;
  if (jumpBtn) jumpBtn.hidden = !(abnormal > 0 || unknown > 0 || failedServices > 0);
}

function renderCallsKPIs(series) {
  const callsVal = get("kpi-calls-value");
  const callsSub = get("kpi-calls-sub");
  const auditBadge = get("kpi-audit-badge");
  const succCard = get("kpi-success");
  const succVal = get("kpi-success-value");
  const succSub = get("kpi-success-sub");
  const disBadge = get("kpi-disabled-badge");
  const latVal = get("kpi-latency-value");
  const latSub = get("kpi-latency-sub");
  const pctBadge = get("kpi-pct-badge");
  if (!callsVal) return;

  if (!series) {
    callsVal.textContent = "—";
    succVal.textContent = "—";
    latVal.textContent = "—";
    return;
  }
  const total = series.total ?? {};
  const count = total.total ?? 0;
  callsVal.textContent = String(count);
  callsSub.textContent = `工具错误 ${total.tool_error ?? 0} · 协议错误 ${total.protocol_error ?? 0}`;
  const aq = series.audit_quality;
  auditBadge.textContent = aq === "degraded" ? "审计降级" : aq === "ok" ? "审计正常" : "审计未启用";
  auditBadge.className = "badge " + (aq === "degraded" ? "badge-warn" : aq === "ok" ? "badge-ok" : "");

  succVal.textContent = percent(total.success ?? 0, count);
  disBadge.textContent = `停用 ${total.disabled ?? 0}`;
  succSub.textContent = count > 0 ? `成功 ${total.success ?? 0} / 总计 ${count}` : "窗口内暂无调用记录";
  if (succCard) {
    succCard.dataset.tone = count === 0 ? "neutral" : (total.success / count) >= 0.98 ? "ok" : (total.success / count) >= 0.9 ? "warn" : "bad";
  }

  if (series.percentile_state === "sample_limit_exceeded") {
    latVal.textContent = "超限省略";
    latSub.textContent = "样本超过 10,000 条，不截取最快子集";
    pctBadge.textContent = ">10,000 条";
    pctBadge.className = "badge badge-warn";
  } else if (total.p95_ms != null) {
    latVal.textContent = `${total.p95_ms} ms`;
    latSub.textContent = `P50 ${total.p50_ms ?? "—"} ms · P99 ${total.p99_ms ?? "—"} ms`;
    pctBadge.textContent = "精确分位";
    pctBadge.className = "badge badge-violet";
  } else {
    latVal.textContent = "—";
    latSub.textContent = "P50 — · P99 —";
    pctBadge.textContent = "无样本";
    pctBadge.className = "badge";
  }
}

function renderMonitorOverview(snapshot, history, monitorErr) {
  const gauges = get("overview-monitor-gauges");
  const selfMetrics = get("overview-self-metrics");
  const summary = get("overview-monitor-summary");
  const chart = get("overview-monitor-chart");
  if (!gauges || !selfMetrics || !summary) return;

  if (!snapshot) {
    gauges.replaceChildren(
      renderRadialGauge("主机 CPU", null, "未启用"),
      renderRadialGauge("主机内存", null, "未启用"),
      renderRadialGauge("磁盘空间", null, "未启用")
    );
    summary.textContent = monitorErr || "资源采集未启用（设置 PS_DEVTOOLS_MONITOR=1 开启）";
    if (chart) chart.replaceChildren(text("p", summary.textContent, "chart-empty"));
    selfMetrics.replaceChildren();
    return;
  }

  const host = snapshot.host ?? {};
  const self = snapshot.self ?? {};
  const memPct = host.memory_used_bytes != null && host.memory_total_bytes > 0
    ? (100 * host.memory_used_bytes) / host.memory_total_bytes : null;
  const diskPct = host.disk_used_bytes != null && host.disk_total_bytes > 0
    ? (100 * host.disk_used_bytes) / host.disk_total_bytes : null;

  gauges.replaceChildren(
    renderRadialGauge("主机 CPU", host.cpu_pct, host.cores ? `${host.cores} 核 · Load ${host.load1?.toFixed(2) ?? "—"}` : (host.quality || "—")),
    renderRadialGauge("主机内存", memPct, host.memory_total_bytes ? `${formatBytes(host.memory_used_bytes)} / ${formatBytes(host.memory_total_bytes)}` : (host.quality || "—")),
    renderRadialGauge("磁盘空间", diskPct, host.disk_total_bytes ? `${formatBytes(host.disk_used_bytes)} / ${formatBytes(host.disk_total_bytes)}` : (host.quality || "—"))
  );

  const staleTag = snapshot.quality === "stale" ? "（陈旧快照）" : snapshot.quality === "partial" ? "（部分探针受限）" : "";
  summary.textContent = `采样时间 ${formatShortTime(snapshot.sampled_at)} ${staleTag}`;
  renderHistorySVG("overview-monitor-chart", "overview-monitor-summary", history);

  metrics("overview-self-metrics", [
    ["Goroutines", self.goroutines ?? "—"],
    ["Go Heap", formatBytes(self.heap_bytes)],
    ["GC P95", self.gc_pause_p95_ms != null ? `${self.gc_pause_p95_ms.toFixed(2)} ms` : "—"],
    ["DB 连接 (开/闲)", self.db_open != null ? `${self.db_open} / ${self.db_idle ?? 0}` : "—"],
    ["MCP QPS / 在途", self.http_qps != null ? `${self.http_qps.toFixed(2)} / ${self.inflight ?? 0}` : "—"],
    ["网络 RX / TX", host.rx_bps != null || host.tx_bps != null ? `${formatRate(host.rx_bps)} · ${formatRate(host.tx_bps)}` : "未配置网卡白名单"]
  ]);
}

function renderServiceMatrix(containerId) {
  const container = get(containerId);
  if (!container) return;
  const selected = containerId === "services-cards" ? get("service-filter-service").value : "all";
  const entries = serviceStatuses.filter((entry) => !selected || selected === "all" || entry.service === selected);
  if (!entries.length) {
    container.replaceChildren(text("p", "暂无已配置服务目录", "notice"));
    return;
  }
  container.replaceChildren(...entries.map((entry) => {
    const card = text("div", "", "service-card");
    const rows = entry.processes ?? [];
    const badCount = rows.filter(isProcessAbnormal).length;
    const head = text("div", "", "service-card-head");
    const statusTone = entry.status_error === "status_failed" ? "bad" :
      entry.status_error === "status_partial" || badCount > 0 ? "warn" : rows.length ? "ok" : "neutral";
    const statusText = entry.status_error === "status_failed" ? "查询失败" :
      entry.status_error === "status_partial" ? `部分可见 · ${rows.length} 进程` :
      badCount > 0 ? `${badCount} 项需关注` : `${rows.length} 进程正常`;
    head.append(text("span", entry.service, "service-card-title"), badge(statusText, statusTone));

    const groups = new Map();
    for (const r of rows) {
      const g = (r.group || inferProcessGroup(r.process)).toUpperCase();
      groups.set(g, (groups.get(g) ?? 0) + 1);
    }
    const groupBar = text("div", "", "group-pills");
    for (const [g, c] of groups) groupBar.append(badge(`${g} · ${c}`));
    const rev = entry.runtime?.binaries?.[0]?.vcs_revision;
    groupBar.append(badge(rev ? `SHA ${String(rev).slice(0, 8)}` : "版本未核验", rev ? "violet" : "neutral"));

    const chips = text("div", "", "process-chips");
    const expanded = expandedCards.has(entry.service);
    const visibleRows = expanded ? rows : rows.slice(0, 8);
    visibleRows.forEach((proc) => {
      const btn = text("button", "", "process-chip");
      btn.type = "button";
      const dotTone = proc.state === "RUNNING" ? "dot-ok" :
        proc.state === "STOPPED" && proc.expected === "stopped" ? "" :
        ["FATAL", "BACKOFF", "EXITED"].includes(proc.state) ? "dot-bad" : "dot-warn";
      btn.append(text("span", "", `dot ${dotTone}`.trim()), text("span", proc.process));
      btn.onclick = () => openServiceDrawer(entry.service, proc.process, btn);
      chips.append(btn);
    });
    if (rows.length > visibleRows.length) {
      const moreBtn = text("button", `+${rows.length - visibleRows.length} 更多…`, "process-chip");
      moreBtn.type = "button";
      moreBtn.onclick = () => {
        expandedCards.add(entry.service);
        renderServiceMatrix(containerId);
      };
      chips.append(moreBtn);
    } else if (expanded && rows.length > 8) {
      const lessBtn = text("button", "收起", "process-chip");
      lessBtn.type = "button";
      lessBtn.onclick = () => {
        expandedCards.delete(entry.service);
        renderServiceMatrix(containerId);
      };
      chips.append(lessBtn);
    }
    card.append(head, groupBar, chips);
    return card;
  }));
}

function renderEventsStream() {
  const list = get("overview-events");
  const banner = get("events-gap-banner");
  if (!list) return;
  if (banner) {
    banner.textContent = eventGapDetected
      ? "检测到观测断点或实例重启，已自动重新对齐最新事件快照。"
      : "进程内有界环形缓冲（最近 1,000 条脱敏事件）";
  }
  if (!eventFeed.length) {
    list.replaceChildren(text("li", "暂无实时运维事件", "notice"));
    return;
  }
  list.replaceChildren(...eventFeed.slice(0, 40).map((ev) => {
    const li = text("li", "", "event-item");
    const tone = ["tool_error", "protocol_error", "failed", "FATAL", "BACKOFF", "queue_full", "write_failed"].some((k) => String(ev.outcome).includes(k))
      ? "bad" : ["disabled", "STOPPED", "recovered", "restarted", "unknown"].some((k) => String(ev.outcome).includes(k))
      ? "warn" : "ok";
    li.append(
      badge(labels[ev.kind] || ev.kind, tone),
      text("span", `${ev.subject || "—"} · ${labels[ev.outcome] || ev.outcome}`),
      text("span", formatShortTime(ev.at), "event-time")
    );
    return li;
  }));
}

async function pollEvents() {
  const query = new URLSearchParams({limit: "30"});
  if (eventCursor) query.set("after", eventCursor);
  const page = await api("api/events?" + query);
  if (page.gap) {
    eventGapDetected = true;
    eventFeed = [...(page.items ?? [])].reverse();
  } else if (page.items?.length) {
    const incoming = [...page.items].reverse();
    const seen = new Set(eventFeed.map((e) => e.id));
    eventFeed = [...incoming.filter((e) => !seen.has(e.id)), ...eventFeed].slice(0, 80);
  }
  if (page.next) eventCursor = page.next;
  renderEventsStream();
}

async function loadMonitorTelemetry() {
  const metricSel = get("monitor-metric-select")?.value || "host:cpu_pct";
  const [scope, metric] = metricSel.split(":");
  const snapRes = await api("api/monitor/snapshot");
  latestSnapshot = snapRes;
  let histRes = null;
  try {
    histRes = await api(`api/monitor/history?scope=${encodeURIComponent(scope)}&metric=${encodeURIComponent(metric)}&window=15m`);
  } catch {
    histRes = null;
  }
  renderMonitorOverview(snapRes, histRes, "");
}

async function loadOverview() {
  const win = get("overview-window")?.value || "24h";
  const [ovRes, svcRes, serRes, , monRes] = await Promise.allSettled([
    api("api/overview"),
    api("api/services/status"),
    api("api/calls/series?window=" + encodeURIComponent(win)),
    pollEvents(),
    loadMonitorTelemetry(),
    refreshOverviewAlerts()
  ]);

  if (ovRes.status === "fulfilled") {
    const overview = ovRes.value;
    const runtime = overview.runtime || {};
    metrics("runtime", [
      ["MCP 版本", runtime.version], ["构建版本", runtime.revision ? String(runtime.revision).slice(0, 12) : "—"],
      ["传输方式", runtime.transport], ["启动时间", formatDate(runtime.started_at)], ["运行时长（秒）", runtime.uptime_seconds]
    ]);
    configMetrics("overview-config", overview.config);
    auditMetrics("audit-stats", overview.audit_stats);
    const history = overview.flow_history?.deployments || overview.flow_history || [];
    table("flow-history", ["时间", "服务", "触发标识", "状态"], history.map((entry) =>
      [formatDate(entry.started_at), entry.service, entry.deployment_id, labels[entry.status] || entry.status]),
    overview.flow_history_state === "available" ? "暂无触发记录" : labels[overview.flow_history_state]);
  }
  if (svcRes.status === "fulfilled") {
    serviceStatuses = svcRes.value.services ?? [];
  }
  renderServiceHealthKPI();
  renderServiceMatrix("overview-service-matrix");

  if (serRes.status === "fulfilled") {
    latestSeries = serRes.value;
    renderCallsKPIs(latestSeries);
    renderSeriesSVG("overview-series-chart", "overview-series-summary", latestSeries, false);
  }
  if (monRes.status === "rejected") {
    latestSnapshot = null;
    renderMonitorOverview(null, null, monRes.reason?.message || errors.monitor_unavailable);
  }
  updateTopbarSync("ok", "实时同步");
  if (ovRes.status === "rejected") throw ovRes.reason;
}

/* ---------------- Services Center & Slide-Over Detail Drawer (T01 + T02 + T04) ---------------- */

function findMonitoredProcess(serviceName, processName) {
  const svc = (latestSnapshot?.services ?? []).find((s) => s.service === serviceName);
  return (svc?.processes ?? []).find((p) => p.process === processName) ?? null;
}

function syncServiceFilterOptions() {
  const select = get("service-filter-service");
  if (!select) return;
  const previous = select.value || "all";
  const opts = [choice("all", `全部服务 (${serviceStatuses.length})`)];
  for (const entry of serviceStatuses) {
    opts.push(choice(entry.service, `${entry.service} (${entry.processes?.length ?? 0})`));
  }
  select.replaceChildren(...opts);
  if (Array.from(select.children).some((o) => o.value === previous)) {
    select.value = previous;
  } else {
    select.value = "all";
  }
}

function renderFilteredServiceTable() {
  const serviceFilter = get("service-filter-service")?.value || "all";
  const stateFilter = get("service-filter-state")?.value || "all";
  const groupFilter = get("service-filter-group")?.value || "all";
  const keyword = (get("service-filter-query")?.value || "").trim().toLowerCase();

  const rows = serviceStatuses.filter((entry) => serviceFilter === "all" || entry.service === serviceFilter).flatMap((entry) => {
    const procs = entry.processes ?? [];
    const matched = procs.filter((item) => {
      const grp = item.group || inferProcessGroup(item.process);
      if (groupFilter !== "all" && grp !== groupFilter) return false;
      if (keyword && !entry.service.toLowerCase().includes(keyword) && !String(item.process).toLowerCase().includes(keyword)) return false;
      if (stateFilter === "abnormal") return isProcessAbnormal(item);
      if (stateFilter === "running") return item.state === "RUNNING";
      if (stateFilter === "expected_stopped") return item.state === "STOPPED" && item.expected === "stopped";
      if (stateFilter === "unknown") return item.state === "UNKNOWN";
      return true;
    });

    const mapped = matched.map((item) => {
      const grp = (item.group || inferProcessGroup(item.process)).toUpperCase();
      const mon = findMonitoredProcess(entry.service, item.process);
      const cpu = mon?.cpu_pct != null ? formatPct(mon.cpu_pct) : "—";
      const rss = mon?.rss_bytes != null ? formatBytes(mon.rss_bytes) : "—";
      const thFd = mon?.threads != null || mon?.fd_count != null ? `${mon?.threads ?? "—"} / ${mon?.fd_count ?? "—"}` : "—";
      const detailBtn = text("button", "详情", "ghost-btn");
      detailBtn.type = "button";
      detailBtn.onclick = () => openServiceDrawer(entry.service, item.process, detailBtn);
      return [entry.service, grp, item.process, processBadge(item.state, item.expected), cpu, rss, thFd, item.pid, item.detail, detailBtn];
    });

    if (entry.status_error === "status_partial" && (stateFilter === "all" || stateFilter === "abnormal")) {
      mapped.push([entry.service, "—", "—", badge("状态不完整", "warn"), "—", "—", "—", "—", "—", "—"]);
    }
    if (!procs.length && (stateFilter === "all" || (stateFilter === "abnormal" && entry.status_error))) {
      return [[entry.service, "—", "—", entry.status_error ? badge("查询失败", "bad") : badge("暂无进程"), "—", "—", "—", "—", "—", "—"]];
    }
    return mapped;
  });

  table("service-status", ["服务", "分组", "进程", "状态", "CPU", "内存 RSS", "线程 / FD", "PID", "运行信息", "诊断"], rows, "无匹配筛选条件的进程");
}

async function loadServiceStatus() {
  const [statusData, snapRes] = await Promise.allSettled([
    api("api/services/status"),
    api("api/monitor/snapshot")
  ]);
  if (statusData.status === "rejected") throw statusData.reason;
  serviceStatuses = statusData.value.services ?? [];
  if (snapRes.status === "fulfilled") latestSnapshot = snapRes.value;

  syncServiceFilterOptions();
  renderWorkbenchService();
  renderWorkbenchChanges();

  setChoices("restart-service", [choice("", "请选择可重启服务"), ...serviceStatuses.filter((row) =>
    ["psl-be-partystar", "psl-be-room"].includes(row.service) && row.processes?.length)
    .map((row) => choice(row.service))]);
  renderRestartTargets();
}

function renderWorkbenchRuntime(service) {
  table("service-runtime", ["服务", "二进制", "Go 版本", "构建版本", "VCS 修订", "VCS 时间"], serviceStatuses.filter((entry) => service === "all" || entry.service === service).flatMap((entry) => {
    const binaries = entry.runtime?.binaries ?? [];
    return binaries.length ? binaries.map((item) => [entry.service, item.name, item.go_version,
      item.version, item.vcs_revision, formatDate(item.vcs_time)])
      : [[entry.service, "版本未核验", "—", "—", "—", "—"]];
  }));
}

async function openServiceDrawer(serviceName, processName, triggerEl) {
  const drawer = get("service-drawer");
  if (!drawer) return;
  drawerState = {open: true, service: serviceName, process: processName, trigger: triggerEl || document.activeElement};
  drawer.hidden = false;
  if (get("drawer-backdrop")) get("drawer-backdrop").hidden = false;
  get("drawer-service-tag").textContent = serviceName;
  get("drawer-title").textContent = processName || serviceName;

  const svcEntry = serviceStatuses.find((s) => s.service === serviceName);
  const procEntry = (svcEntry?.processes ?? []).find((p) => p.process === processName);
  const monProc = findMonitoredProcess(serviceName, processName);

  metrics("drawer-meta", [
    ["当前状态", processBadge(procEntry?.state || monProc?.state, procEntry?.expected || monProc?.expected)],
    ["所属分组", (procEntry?.group || inferProcessGroup(processName)).toUpperCase()],
    ["CPU 使用率", formatPct(monProc?.cpu_pct)],
    ["常驻内存 RSS", formatBytes(monProc?.rss_bytes)],
    ["线程 / FD 数", monProc ? `${monProc.threads ?? "—"} / ${monProc.fd_count ?? "—"}` : "—"],
    ["启动时间", formatDate(monProc?.started_at)]
  ]);

  const bin = svcEntry?.runtime?.binaries?.[0];
  metrics("drawer-runtime", [
    ["二进制文件", bin?.name ?? "版本未核验"],
    ["Go 版本", bin?.go_version ?? "—"],
    ["VCS 修订", bin?.vcs_revision ? String(bin.vcs_revision).slice(0, 12) : "—"],
    ["提交时间", formatDate(bin?.vcs_time)]
  ]);

  await refreshDrawerHistory();
  get("drawer-close")?.focus();
}

async function refreshDrawerHistory() {
  if (!drawerState.open || !drawerState.service || !drawerState.process) return;
  const win = get("drawer-window")?.value || "15m";
  const summary = get("drawer-chart-summary");
  const chart = get("drawer-chart");
  if (summary) summary.textContent = "正在加载进程历史曲线…";
  try {
    const query = new URLSearchParams({
      scope: "process",
      metric: "cpu_pct",
      window: win,
      service: drawerState.service,
      process: drawerState.process
    });
    const history = await api("api/monitor/history?" + query);
    renderHistorySVG("drawer-chart", "drawer-chart-summary", history, "percent");
  } catch (err) {
    if (summary) summary.textContent = err.message;
    if (chart) chart.replaceChildren(text("p", err.message, "chart-empty"));
  }
}

function closeServiceDrawer() {
  const drawer = get("service-drawer");
  if (drawer) drawer.hidden = true;
  if (get("drawer-backdrop")) get("drawer-backdrop").hidden = true;
  const prevTrigger = drawerState.trigger;
  drawerState = {open: false, service: "", process: "", trigger: null};
  if (prevTrigger && typeof prevTrigger.focus === "function") {
    prevTrigger.focus();
  }
}

/* ---------------- Config, Logs, Flow & Restart ---------------- */

function canWrite() {
  return Boolean(session?.csrf_token && config?.supported && config?.published);
}

async function loadCurrent() {
  config = await api("api/config/current");
  configMetrics("config-state", config);
  renderConfigTriCompare(config);
  const form = get("publish");
  form.hidden = !canWrite();
  form.elements.maxRows.max = config.baseline_rows;
  form.elements.maxRows.value = config.published?.max_rows ?? "";
  form.elements.maxRows.valueAsNumber = Number(config.published?.max_rows ?? 500);
  form.elements.maxRows.readOnly = config.query_rows_supported === false;
  const settings = config.settings ?? config.published?.settings ?? {};
  form.elements.redisMaxItems.value = settings.redis_max_items ?? 500;
  form.elements.redisMaxItems.valueAsNumber = Number(settings.redis_max_items ?? 500);
  form.elements.apiTimeout.value = settings.readonly_api_timeout_sec ?? 12;
  form.elements.apiTimeout.valueAsNumber = Number(settings.readonly_api_timeout_sec ?? 12);
  form.elements.apiMaxKB.value = settings.readonly_api_max_kb ?? 2048;
  form.elements.apiMaxKB.valueAsNumber = Number(settings.readonly_api_max_kb ?? 2048);
  form.elements.labEnabled.checked = settings.test_lab?.enabled === true;
  for (const [key, , baseline] of labConfigFields) {
    form.elements[key].valueAsNumber = settings.test_lab?.[key] ?? baseline;
  }
  setRangesState(settings.testbot_ranges ?? null);

  const selectedTools = settings.disabled_tools ?? [];
  const toolOptions = (config.disableable_tools ?? []).map((tool) => {
    const option = choice(tool);
    option.selected = selectedTools.includes(tool);
    return option;
  });
  form.elements.disabledTools.replaceChildren(...toolOptions);

  draftValidated = false;
  if (get("config-validation-badge")) {
    get("config-validation-badge").textContent = `当前编辑基准：版本 ${version(config.published?.id)} · 修改任一字段后需重新校验`;
  }
  renderDraftDiff();

  const notice = get("config-unavailable");
  notice.textContent = !config.supported ? labels.unsupported : config.published ? "" : "无法读取当前发布版本。";
  notice.hidden = notice.textContent === "";
}

async function loadPage(buttonId, path, cursor, render) {
  const url = new URL(path, location.href);
  if (cursor) url.searchParams.set("cursor", cursor);
  const button = get(buttonId);
  if (button) button.hidden = true;
  let page;
  try {
    page = await api(url);
  } catch (error) {
    render([], error.message);
    return;
  }
  render(page.items || [], "暂无记录");
  if (button) {
    button.hidden = !page.next;
    button.onclick = () => viewAction(() => loadPage(buttonId, path, page.next, render));
  }
}

function loadVersions() {
  return loadPage("versions-next", "api/config/versions", "", (items, empty) => {
    versionCache = items;
    const columns = ["版本", "行数上限", "Redis 条目", "API 超时（秒）", "API 上限（KB）", "停用工具", "TestBot 预留号段", "Test Lab 开关", "回滚来源", "创建时间"];
    if (canWrite()) columns.push("操作");
    table("versions", columns, items.map((item) => {
      const settings = item.settings ?? config?.baseline_settings ?? {};
      const values = [version(item.id), item.max_rows, settings.redis_max_items,
        settings.readonly_api_timeout_sec, settings.readonly_api_max_kb, settings.disabled_tools?.join("、") || "无",
        formatRangeValue(settings.testbot_ranges ?? null), labSwitchLabel(settings.test_lab?.enabled),
        version(item.rollback_from), formatDate(item.created_at)];
      if (canWrite()) {
        const button = text("button", "预览并回滚", "ghost-btn");
        button.type = "button";
        button.onclick = () => previewAndRollback(item);
        values.push(button);
      }
      return values;
    }), empty);
  });
}

function previewAndRollback(targetVersion) {
  if (!config?.published) return;
  const targetSettings = targetVersion.settings ?? config.baseline_settings ?? {};
  const diffs = computeSettingsDiff(config.published.max_rows, config.published.settings ?? config.settings, targetVersion.max_rows, targetSettings);
  const diffLines = diffs.length
    ? diffs.map((d) => `• ${d.label}：${d.oldVal} → ${d.newVal}`).join("\n")
    : "（字段值与当前已发布版本相同，将生成新的回滚版本记录）";
  const ok = window.confirm(`确认回滚到版本 ${targetVersion.id}？\n当前基准版本：${version(config.published.id)}\n\n逐字段变更预览：\n${diffLines}`);
  if (ok) return changeConfig("rollback", {source_version: targetVersion.id});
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
    message.textContent = `版本 ${result.id} 已发布，等待进程约 2 秒内热同步。`;
    await loadConfig();
  } catch (error) {
    message.textContent = error.message;
    if (["version_conflict", "commit_unknown_read_current"].includes(error.code)) {
      try {
        const latest = await api("api/config/current");
        config = latest;
        configMetrics("config-state", config);
        renderConfigTriCompare(config);
        renderDraftDiff();
        message.textContent += ` 最新已发布版本为 ${version(latest.published?.id)}，已在上方对比表中刷新，请人工核对差异后再提交。`;
      } catch {
        config = null;
        get("publish").hidden = true;
        message.textContent += " 当前发布版本暂不可读。";
      }
    }
  } finally {
    updating = false;
  }
}

/* ---------------- Calls Observability, Heatmap & Slow Calls (T03 + T04) ---------------- */

function hoursToSeriesWindow(hours) {
  if (hours <= 0.25) return "15m";
  if (hours <= 1) return "1h";
  if (hours <= 6) return "6h";
  if (hours <= 24) return "24h";
  return "7d";
}

function renderCallsHeatmap(series) {
  const grid = get("calls-heatmap");
  const summary = get("calls-heatmap-summary");
  if (!grid) return;
  const buckets = series?.buckets ?? [];
  if (!buckets.length) {
    grid.replaceChildren(text("p", "暂无热力分布数据", "notice"));
    return;
  }
  const maxTotal = Math.max(1, ...buckets.map((b) => b.total ?? 0));
  if (summary) {
    summary.textContent = `共 ${buckets.length} 个时间桶（每桶 ${series.step_sec}s），峰值 ${maxTotal} 次 · 点击任意色块筛选下方调用明细`;
  }
  grid.replaceChildren(...buckets.map((b) => {
    const count = b.total ?? 0;
    const errs = (b.tool_error ?? 0) + (b.protocol_error ?? 0);
    const level = count === 0 ? 0 : Math.min(4, Math.ceil((count / maxTotal) * 4));
    const cell = text("button", count > 0 ? String(count) : "·", `heat-cell heat-${level}${errs > 0 ? " heat-err" : ""}`);
    cell.type = "button";
    const p95 = b.p95_ms != null ? `，P95 ${b.p95_ms}ms` : "";
    cell.setAttribute("aria-label", `${formatDate(b.at)} 调用 ${count} 次，错误 ${errs} 次${p95}`);
    cell.title = `${formatDate(b.at)} · 调用 ${count} · 错误 ${errs}${p95}`;
    cell.onclick = () => selectHeatmapBucket(b.at, series.step_sec);
    return cell;
  }));
}

function toLocalDatetimeInputValue(iso) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const local = new Date(d.getTime() - d.getTimezoneOffset() * 60000);
  return local.toISOString().slice(0, 16);
}

async function selectHeatmapBucket(bucketAtISO, stepSec) {
  const startMs = Date.parse(bucketAtISO);
  if (Number.isNaN(startMs)) return;
  const fromISO = new Date(startMs).toISOString();
  const toISO = new Date(startMs + Number(stepSec || 60) * 1000).toISOString();
  callsQuery = new URLSearchParams({from: fromISO, to: toISO});
  const toolVal = get("series-tool-filter")?.value?.trim() || "";
  const actorVal = get("series-actor-filter")?.value?.trim() || "";
  if (toolVal) callsQuery.set("tool", toolVal);
  if (actorVal) callsQuery.set("actor", actorVal);

  if (get("calls-from-input")) get("calls-from-input").value = toLocalDatetimeInputValue(fromISO);
  if (get("calls-to-input")) get("calls-to-input").value = toLocalDatetimeInputValue(toISO);
  if (get("calls-tool-input")) get("calls-tool-input").value = toolVal;
  if (get("calls-actor-input")) get("calls-actor-input").value = actorVal;
  if (get("calls-status")) {
    get("calls-status").textContent = `已按热力格筛选时间窗：${formatDate(fromISO)} 至 ${formatDate(toISO)}`;
  }
  await loadCalls();
}

async function loadCallSeries() {
  const reqId = ++seriesRequest;
  const hours = Number(get("stats-filter")?.elements?.window?.value || 24);
  const win = hoursToSeriesWindow(hours);
  const tool = get("series-tool-filter")?.value?.trim() || "";
  const actor = get("series-actor-filter")?.value?.trim() || "";
  const query = new URLSearchParams({window: win});
  if (tool) query.set("tool", tool);
  if (actor) query.set("actor", actor);

  try {
    const series = await api("api/calls/series?" + query);
    if (reqId !== seriesRequest) return;
    latestSeries = series;
    renderSeriesSVG("calls-series-chart", "calls-series-summary", series, true);
    renderCallsHeatmap(series);

    const t = series.total ?? {};
    const stateLabel = series.percentile_state === "exact" ? badge("精确最近秩", "ok") :
      series.percentile_state === "sample_limit_exceeded" ? badge(">10,000 样本省略分位", "warn") : badge("无样本");
    const auditLabel = series.audit_quality === "degraded" ? badge("存在丢弃缺口", "warn") :
      series.audit_quality === "ok" ? badge("正常记录", "ok") : badge("未启用");
    metrics("calls-percentiles", [
      ["P50 延迟（ms）", t.p50_ms ?? "—"],
      ["P95 延迟（ms）", t.p95_ms ?? "—"],
      ["P99 延迟（ms）", t.p99_ms ?? "—"],
      ["分位精度状态", stateLabel],
      ["审计队列质量", auditLabel]
    ]);

    table("calls-slow-list", ["耗时（ms）", "工具", "结果", "调用时间", "请求标识"],
      (series.slow_calls ?? []).map((item) => [
        item.duration_ms,
        item.tool,
        item.outcome === "disabled" ? badge("维护停用", "warn") : badge(labels[item.outcome] || item.outcome, item.outcome === "success" ? "ok" : "bad"),
        formatDate(item.started_at),
        item.request_id
      ]), "当前时间窗口暂无慢调用记录");
  } catch (err) {
    if (reqId !== seriesRequest) return;
    if (get("calls-series-summary")) get("calls-series-summary").textContent = "分时序列加载失败：" + err.message;
  }
}

function loadCalls() {
  const suffix = callsQuery.size ? "?" + callsQuery.toString() : "";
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
  if (!target) return;
  const previous = target.value;
  target.replaceChildren(...choices);
  if (!choices.length && placeholder) target.append(choice("", placeholder));
  if (choices.some((option) => option.value === previous)) target.value = previous;
}

function renderRestartTargets() {
  const service = serviceStatuses.find((row) => row.service === get("restart-service")?.value);
  const targets = (service?.processes ?? []).filter((row) => row.process && !row.process.includes("ps-devtools-mcp"));
  setChoices("restart-targets", targets.map((row) => choice(row.process)), "暂无可重启进程");
}

async function loadLogSources() {
  const data = await api("api/logs/sources");
  const sources = (data.sources ?? []).map((name) => choice("source:" + name, "进程 · " + name));
  const files = (data.files ?? []).map((file) => choice("file:" + file.name, "文件 · " + file.name));
  setChoices("log-target", [choice("", sources.length || files.length ? "请选择日志目标" : "暂无日志目标"), ...sources, ...files]);
  get("logs-status").textContent = data.files_error ? "日志目录读取失败。" : "";
}

async function loadLogTail(form, target = get("log-target").value) {
  const request = ++logTailRequest;
  stopLogFollow();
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
    if (request !== logTailRequest) return;
    const files = data.files ?? [];
    get("logs-output").replaceChildren(...files.flatMap((file) => [
      text("h3", file.file), text("pre", file.error ? "日志读取失败。" : (file.lines ?? []).join("\n"))
    ]));
    status.textContent = files.length ? "" : "暂无日志。";
  } catch (error) {
    if (request === logTailRequest) status.textContent = error.message;
  }
}

const workbenchPanes = ["processes", "logs", "changes", "alerts", "operations"];
let workbenchPane = "processes";
let logContextRequest = 0;
let logTailRequest = 0;
let logSearchRequest = 0;
let workbenchDirectorySignature = "";

function workbenchButton(label, action, className = "ghost-btn") {
  const button = text("button", label, className);
  button.type = "button";
  button.onclick = action;
  return button;
}

function setWorkbenchPane(pane) {
  if (pane === "operations" && !session?.csrf_token) pane = "processes";
  if (workbenchPane === "logs" && pane !== "logs" && followState.timer) {
    stopLogFollow();
    get("logs-status").textContent = "已停止跟随。";
  }
  workbenchPane = pane;
  if (pane === "operations") syncWorkbenchOpsTargets();
  for (const name of workbenchPanes) {
    get(`workbench-${name}`).hidden = name !== pane;
    get(`workbench-tab-${name}`).setAttribute("aria-pressed", String(name === pane));
  }
}

function syncWorkbenchOpsTargets() {
  const service = get("service-filter-service").value;
  if (!service || service === "all") return;
  const flow = get("flow-service");
  if (flow.value !== service) {
    resetFlowPreview();
    get("flow-form").elements.processes.value = "";
    flow.value = Array.from(flow.children).some((option) => option.value === service) ? service : "";
  }
  const restart = get("restart-service");
  const next = Array.from(restart.children).some((option) => option.value === service) ? service : "";
  if (restart.value !== next) {
    restart.value = next;
    renderRestartTargets();
  }
}

function renderWorkbenchChanges() {
  const service = get("service-filter-service").value || "all";
  renderChangeTimeline(workbenchChanges.filter((entry) => service === "all" || entry.service === service),
    workbenchChangeMessage);
}

function renderWorkbenchService() {
  const service = get("service-filter-service").value || "all";
  get("workbench-title").textContent = service === "all" ? "全部服务" : service;
  const entries = serviceStatuses.map((entry) => ({name: entry.service, total: entry.processes?.length ?? 0,
    abnormal: (entry.processes ?? []).filter(isProcessAbnormal).length, incomplete: Boolean(entry.status_error)}));
  const signature = JSON.stringify([service, entries]);
  if (signature !== workbenchDirectorySignature) {
    workbenchDirectorySignature = signature;
    const directory = get("workbench-service-list");
    const focusedService = document.activeElement?.dataset.workbenchService;
    const buttons = [{name: "all", total: entries.length}, ...entries].map((entry) => {
      const all = entry.name === "all";
      const name = all ? "全部服务" : entry.name;
      const button = workbenchButton(name, () => selectWorkbenchService(entry.name), "workbench-service");
      button.dataset.workbenchService = entry.name;
      button.setAttribute("aria-pressed", String(service === entry.name));
      button.append(text("small", all ? `${entry.total} 个服务` : entry.abnormal ? `${entry.abnormal} 项异常 · ${entry.total} 进程` :
        entry.incomplete ? `状态不完整 · ${entry.total} 进程` : `${entry.total} 进程`, entry.abnormal || entry.incomplete ? "workbench-attention" : ""));
      return button;
    });
    directory.replaceChildren(...buttons);
    if (focusedService) buttons.find((button) => button.dataset.workbenchService === focusedService)?.focus();
  }
  if (get("workbench-process-matrix").open) renderServiceMatrix("services-cards");
  renderFilteredServiceTable();
  renderWorkbenchRuntime(service);
}

function selectWorkbenchService(service) {
  const select = get("service-filter-service");
  const next = serviceStatuses.some((entry) => entry.service === service) ? service : "all";
  if (get("workbench-title").textContent !== (next === "all" ? "全部服务" : next)) {
    resetWorkbenchLogContext(true);
    resetFlowPreview();
  }
  select.value = next;
  renderWorkbenchService();
  renderWorkbenchChanges();
  if (workbenchPane === "operations") syncWorkbenchOpsTargets();
}

function resetWorkbenchLogContext(clearTarget = false) {
  logContextRequest++;
  logTailRequest++;
  logSearchRequest++;
  stopLogFollow();
  if (clearTarget) get("log-target").value = "";
  get("workbench-log-context").hidden = true;
  get("logs-status").textContent = "";
  get("logs-output").replaceChildren();
  get("log-search-status").textContent = "";
  get("log-search-output").replaceChildren();
  const form = get("log-search-form");
  for (const name of ["sources", "from", "to", "level", "kind", "value"]) {
    if (form.elements[name]) form.elements[name].value = "";
  }
  get("workbench-log-search").open = false;
}

async function openWorkbenchLogs(service, process, at, readTail = false) {
  const entering = activePage() !== "services";
  if (entering) location.hash = "services";
  selectWorkbenchService(service);
  resetWorkbenchLogContext(true);
  setWorkbenchPane("logs");
  const request = logContextRequest;
  const context = get("workbench-log-context");
  context.hidden = false;
  context.textContent = `正在匹配 ${service || "当前服务"} 的日志源…`;
  if (entering) {
    // Activate synchronously so keyboard focus reaches the destination, without relying on hashchange timing.
    get("overview").hidden = true;
    get("services").hidden = false;
  }
  get("workbench-tab-logs").focus({preventScroll: true});
  get("workbench-logs").scrollIntoView?.({block: "nearest"});
  try {
    await loadLogSources();
    if (request !== logContextRequest || workbenchPane !== "logs" || activePage() !== "services") return;
    const options = Array.from(get("log-target").children);
    const mapped = serviceStatuses.find((entry) => entry.service === service)?.log_sources ?? [];
    const pick = (names) => [...new Set(names.filter(Boolean))].filter((name) => options.some((option) => option.value === `source:${name}`));
    // If an event names multiple processes, use at most the permitted mapped sources; don't guess a single process.
    const entry = serviceStatuses.find((item) => item.service === service);
    const exact = entry?.processes?.some((item) => item.process === process)
      ? pick([process, process.split(":")[0]]) : [];
    const names = exact.length ? exact.slice(0, 1) : pick(mapped).slice(0, 3);
    if (!names.length) {
      context.textContent = `${service || "此记录"} 未配置可关联的日志源。可手动选择已授权的其他目标。`;
      return;
    }
    const form = get("log-search-form");
    get("log-target").value = `source:${names[0]}`;
    const eventTime = Date.parse(at);
    if (Number.isFinite(eventTime) && eventTime <= Date.now() && session?.csrf_token) {
      const minute = 60000;
      form.elements.sources.value = names.join(", ");
      form.elements.level.value = "ERROR";
      form.elements.from.value = new Date(eventTime - 15 * minute).toISOString().slice(0, 19).replace(/:00$/, "");
      form.elements.to.value = new Date(Math.max(Math.floor(eventTime / 1000) * 1000 + 1000,
        Math.ceil(Math.min(Date.now(), eventTime + 15 * minute) / 1000) * 1000)).toISOString().slice(0, 19).replace(/:00$/, "");
      get("workbench-log-search").hidden = false;
      get("workbench-log-search").open = true;
      context.textContent = `${service} · 已带入事件前后最多约 15 分钟（UTC），默认查 ERROR。点击检索查看历史日志。`;
      form.elements.from.focus?.();
    } else {
      context.textContent = at ? `${service} · 已选日志源。${session?.csrf_token ? "事件时间不可用" : "历史时间检索需要管理员权限"}；尾读仅显示当前日志。` :
        `${service} · 已选日志源：${names[0]}。`;
      if (readTail) await loadLogTail(get("logs-filter"), get("log-target").value);
    }
  } catch (error) {
    if (request === logContextRequest) context.textContent = `无法读取日志源：${error.message}`;
  }
}

/* ---------------- T06 log follow & search ---------------- */

let followState = {timer: 0, cursor: "", source: ""};

function stopLogFollow() {
  if (followState.timer) clearInterval(followState.timer);
  followState = {timer: 0, cursor: "", source: ""};
  const toggle = get("logs-follow-toggle");
  if (toggle) toggle.textContent = "跟随";
}

function renderFollowOutput(out) {
  const output = get("logs-output");
  const status = get("logs-status");
  const banners = [];
  if (out.rotated || out.gap) banners.push("日志已轮转或截断，出现观测断点，已重新对齐到当前文件。");
  if (out.truncated) banners.push(`超长行丢弃 ${out.dropped_long_lines} 条（超出行长上限）。`);
  const fragment = document.createDocumentFragment();
  for (const banner of banners) fragment.append(text("p", banner, "notice"));
  if (out.lines?.length) {
    fragment.append(text("pre", out.lines.map((line) => line.text).join("\n")));
  }
  if (!out.lines?.length && !banners.length) {
    status.textContent = `跟随中 · ${followState.source} · 暂无新日志`;
    return;
  }
  output.prepend(fragment);
  while (output.children.length > 60 && output.lastElementChild) output.lastElementChild.remove();
  status.textContent = `跟随中 · ${followState.source}`;
}

async function pollLogFollow() {
  const state = followState;
  if (!state.source || state.busy) return;
  state.busy = true;
  const query = new URLSearchParams({source: state.source});
  if (state.cursor) query.set("cursor", state.cursor);
  try {
    const out = await api("api/logs/follow?" + query);
    if (state !== followState) return;
    state.cursor = out.next;
    renderFollowOutput(out);
  } catch (error) {
    if (state !== followState) return;
    get("logs-status").textContent = `跟随中断：${error.message}`;
    stopLogFollow();
  } finally {
    state.busy = false;
  }
}

function toggleLogFollow() {
  if (followState.timer) {
    stopLogFollow();
    get("logs-status").textContent = "已停止跟随。";
    return;
  }
  const target = get("log-target")?.value || "";
  if (!target.startsWith("source:")) {
    get("logs-status").textContent = "跟随仅支持进程日志源（不支持裸文件）。";
    return;
  }
  logTailRequest++;
  get("logs-output").replaceChildren();
  followState = {timer: 0, cursor: "", source: target.slice(7)};
  get("logs-follow-toggle").textContent = "停止";
  pollLogFollow();
  followState.timer = setInterval(pollLogFollow, 2000);
}

async function submitLogSearch(event) {
  event.preventDefault();
  if (!session?.csrf_token) return;
  const request = ++logSearchRequest;
  const form = event.currentTarget;
  const toLocal = (value) => {
    const time = Date.parse(value + "Z");
    return Number.isFinite(time) ? new Date(time).toISOString() : "";
  };
  const body = {
    sources: form.elements.sources.value.split(",").map((value) => value.trim()).filter(Boolean),
    from: toLocal(form.elements.from.value),
    to: toLocal(form.elements.to.value),
    level: form.elements.level.value,
    kind: form.elements.kind.value,
    value: form.elements.value.value.trim()
  };
  const status = get("log-search-status");
  if (!body.sources.length || body.sources.length > 3 || !body.from || !body.to ||
      body.from >= body.to || Date.parse(body.to) - Date.parse(body.from) > 3600000 || (!body.level && !body.value)) {
    status.textContent = "请选择 1–3 个日志源、有效的 UTC 时间窗（最长 1 小时），并指定级别或匹配值。";
    return;
  }
  status.textContent = "正在检索…";
  try {
    const out = await api("api/logs/search", body);
    if (request !== logSearchRequest) return;
    const rows = (out.items ?? []).map((item) => [
      item.source, item.at ? formatShortTime(item.at) : "—", item.level || "—", item.text]);
    table("log-search-output", ["源", "时间", "级别", "内容"], rows, "无匹配结果。");
    const levelSummary = Object.entries(out.level_counts ?? {}).map(([level, count]) => `${level}×${count}`).join(" · ") || "无";
    const errorSummary = (out.error_groups ?? []).slice(0, 5).map((group) => `${group.signature} ×${group.count}`).join("；");
    status.textContent = `扫描 ${(out.scanned_bytes / 1024).toFixed(0)} KiB · ${levelSummary}` +
      (out.truncated ? " · 结果已截断" : "") + (errorSummary ? ` · 高频错误：${errorSummary}` : "");
  } catch (error) {
    if (request === logSearchRequest) status.textContent = error.message;
  }
}

/* ---------------- T09 alerts panel ---------------- */

let alertsCache = [];
let alertProbesChecked = false;
let lastAlertProbeAt = -Infinity;
let overviewAlertRefresh = null;

function refreshOverviewAlerts() {
  if (overviewAlertRefresh) return overviewAlertRefresh;
  if (Date.now() - lastAlertProbeAt < 30000) return;
  lastAlertProbeAt = Date.now();
  overviewAlertRefresh = (async () => {
    try {
      const data = await api("api/health/modules");
      alertProbesChecked = Array.isArray(data.modules) && data.modules.every((item) =>
        item.enabled === false || (item.enabled === true && typeof item.ok === "boolean"));
    } catch {
      alertProbesChecked = false;
    }
    await loadAlerts();
  })().finally(() => { overviewAlertRefresh = null; });
  return overviewAlertRefresh;
}

async function loadAlerts() {
  const status = get("alerts-status");
  try {
    const data = await api("api/alerts");
    alertsCache = data.alerts ?? [];
  } catch (error) {
    status.textContent = `告警读取失败：${error.message}`;
    get("overview-alerts").textContent = status.textContent;
    return;
  }
  const active = alertsCache.filter((alert) => alert.state !== "resolved");
  const emptyStatus = alertProbesChecked ? "当前无活跃告警。" : "探针检查未完成，暂无法确认告警状态。";
  status.textContent = active.length
    ? `${active.filter((a) => a.state === "firing").length} 条触发中 / ${active.filter((a) => a.state === "pending").length} 条待确认观察`
    : emptyStatus;
  const ordered = active.slice().sort((a, b) => Number(b.state === "firing") - Number(a.state === "firing"));
  const radar = get("overview-alerts");
  radar.replaceChildren(...ordered.slice(0, 3).map((alert) => {
    const button = workbenchButton(`${alert.state === "firing" ? "触发中" : "观察中"} · ${alert.target}`, () => openWorkbenchAlert(alert), "workbench-signal");
    button.dataset.tone = alert.state === "firing" ? "bad" : "warn";
    return button;
  }));
  if (!ordered.length) radar.textContent = emptyStatus;
  const form = get("alert-ack-form");
  if (!session?.csrf_token || !active.some((alert) => alert.key === form.elements.key.value && alert.target === form.elements.target.value)) form.hidden = true;
  table("alerts-table", ["规则", "目标", "状态", "首次触发", "最近观测", "详情", "确认", "静默至", "操作"],
    alertsCache.map((alert) => [
      alert.key, alert.target,
      alert.state === "firing" ? badge("触发中", "bad") :
        alert.state === "pending" ? badge("观察中", "warn") :
          alert.state === "resolved" ? badge("已恢复", "ok") : badge(alert.state),
      alert.first_seen_at ? formatShortTime(alert.first_seen_at) : "—",
      alert.last_seen_at ? formatShortTime(alert.last_seen_at) : "—",
      alert.detail || "—",
      alert.acked_by ? `${alert.acked_by} · ${formatShortTime(alert.acked_at)}` : "—",
      alert.silenced_to ? formatShortTime(alert.silenced_to) : "—",
      session?.csrf_token && alert.state !== "resolved" ? workbenchButton("确认 / 静默", () => selectAlertAck(alert)) : "—"
    ]), "暂无告警记录。");
}

function selectAlertAck(alert) {
  if (!session?.csrf_token) return;
  const form = get("alert-ack-form");
  form.elements.key.value = alert.key;
  form.elements.target.value = alert.target;
  form.elements.silence_for_sec.value = "0";
  get("alert-ack-selection").textContent = `${alert.target} · ${alert.key}`;
  get("alert-ack-status").textContent = "";
  form.hidden = false;
  form.elements.silence_for_sec.focus?.();
}

function openWorkbenchAlert(alert) {
  if (alert && serviceStatuses.some((entry) => entry.service === alert.target && entry.log_sources?.length)) {
    return openWorkbenchLogs(alert.target, "", undefined, true);
  }
  location.hash = "services";
  setWorkbenchPane("alerts");
  get("services").hidden = false;
  get("overview").hidden = true;
  get("workbench-tab-alerts").focus();
  const detail = get("workbench-alert-detail");
  detail.hidden = !alert;
  if (alert) {
    detail.textContent = `${alert.target} · ${alert.detail || "这是模块告警，未关联服务日志。"}`;
    selectAlertAck(alert);
  }
}

async function submitAlertAck(event) {
  event.preventDefault();
  if (!session?.csrf_token) return;
  const form = event.currentTarget;
  const status = get("alert-ack-status");
  try {
    const result = await api("api/alerts/acknowledge", {
      key: form.elements.key.value.trim(),
      target: form.elements.target.value.trim(),
      silence_for_sec: Number(form.elements.silence_for_sec.value) || 0
    });
    status.textContent = result.acknowledged
      ? (result.silenced ? "已确认并静默。" : "已确认。")
      : "未找到匹配的活跃告警（规则键 + 目标需完全一致）。";
    if (result.acknowledged) form.hidden = true;
    await loadAlerts();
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
  setChoices("flow-service", [choice("", "请选择可发布服务"), ...(data.services ?? []).map((service) => choice(service))]);
}

async function previewFlow(form) {
  resetFlowPreview();
  const generation = flowGeneration;
  const service = form.elements.service.value;
  if (!service) {
    get("flow-status").textContent = "请选择已配置发布权限的服务。";
    return;
  }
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

let workbenchChanges = [];
let workbenchChangeMessage = "暂无重启或发布记录。";

function loadOpsAudit() {
  return loadPage("ops-audit-next", "api/ops/audit", "", (items, empty) => {
    table("ops-audit", ["时间", "操作人", "操作", "服务", "目标", "结果", "详情"], items.map((item) =>
      [formatDate(item.created_at), item.actor, labels[item.action] || item.action, item.service,
        item.targets?.join("、"), labels[item.outcome] || item.outcome, item.detail]), empty);
    workbenchChanges = items;
    workbenchChangeMessage = empty === "暂无记录" ? "暂无重启或发布记录。" : empty;
    renderWorkbenchChanges();
  });
}

/* ---------------- T07 change timeline ---------------- */

// Merges ops-audit rows into a per-service chronological timeline: restart /
// flow actions are grouped by target so operators see "what changed on this
// service, when, by whom, and with what result" in one view.
function renderChangeTimeline(items, empty = "暂无重启或发布记录。") {
  const container = get("change-timeline");
  if (!container) return;
  const relevant = items.filter((item) =>
    item.action === "process_restart" || item.action === "flow_start");
  if (!relevant.length) {
    container.replaceChildren(text("p", empty, "notice"));
    return;
  }
  const byService = new Map();
  for (const item of relevant) {
    const key = item.service || "—";
    if (!byService.has(key)) byService.set(key, []);
    byService.get(key).push(item);
  }
  const outcomeTone = {success: "ok", triggered: "warn", failed: "bad", unknown: "warn", canceled: "warn"};
  container.replaceChildren(...[...byService.entries()].map(([service, entries]) => {
    const card = text("div", "", "service-card");
    const accepted = entries.filter((e) => e.outcome === "triggered").length;
    const badCount = entries.filter((e) => outcomeTone[e.outcome] === "bad").length;
    const head = text("div", "", "service-card-head");
    head.append(text("span", service, "service-card-title"), badge(`${entries.length} 条变更`));
    if (badCount) head.append(badge(`${badCount} 项失败`, "bad"));
    if (accepted) head.append(badge(`${accepted} 项 Flow 已受理`, "warn"));
    const list = text("div", "", "change-timeline-list");
    for (const entry of entries) {
      const row = text("div", "", "change-timeline-row");
      const logButton = workbenchButton("关联日志 →", () => openWorkbenchLogs(entry.service,
        entry.targets?.length === 1 ? entry.targets[0] : "", entry.created_at));
      const tone = outcomeTone[entry.outcome] === "ok" ? "dot-ok" :
        outcomeTone[entry.outcome] === "bad" ? "dot-bad" : "dot-warn";
      row.append(
        text("span", "", `dot ${tone}`),
        text("span", formatDate(entry.created_at), "event-time"),
        text("span", labels[entry.action] || entry.action),
        text("span", (entry.targets ?? []).join("、") || "—"),
        text("span", labels[entry.outcome] || entry.outcome),
        text("span", entry.actor, "event-time"), logButton);
      if (entry.detail) row.append(text("p", entry.detail, "workbench-change-detail"));
      list.append(row);
    }
    card.append(head, list);
    return card;
  }));
}

async function loadServices() {
  get("flow-start").hidden = !session?.csrf_token;
  get("restart-panel").hidden = !session?.csrf_token;
  get("workbench-tab-operations").hidden = !session?.csrf_token;
  if (!session?.csrf_token && workbenchPane === "operations") setWorkbenchPane("processes");
  get("workbench-log-search").hidden = !session?.csrf_token;
  const results = await Promise.allSettled([loadServiceStatus(), loadLogSources(), loadFlowServices(), loadOpsAudit(), loadAlerts()]);
  if (workbenchPane === "operations") syncWorkbenchOpsTargets();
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

async function loadCallStats() {
  const request = ++statsRequest;
  const status = get("calls-stats-status");
  const ranking = get("calls-ranking");
  status.textContent = "正在加载统计…";
  for (const id of ["calls-totals", "calls-ranking", "calls-by-tool", "calls-by-actor"]) {
    get(id)?.replaceChildren();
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
  await Promise.all([loadCalls(), loadCallStats(), loadCallSeries()]);
}

async function loadHealth() {
  const [modRes, monRes] = await Promise.allSettled([api("api/health/modules"), api("api/monitor/snapshot")]);
  if (modRes.status === "rejected") throw modRes.reason;
  const modules = modRes.value.modules ?? [];
  const enabledCount = modules.filter((m) => m.enabled).length;
  const okCount = modules.filter((m) => m.enabled && m.ok === true).length;
  const monState = monRes.status === "fulfilled"
    ? badge(`启用 · ${monRes.value.quality}`, monRes.value.quality === "ok" ? "ok" : "warn")
    : badge("未启用 / 离线");
  metrics("health-summary", [
    ["登记探针总数", modules.length],
    ["已启用探针", enabledCount],
    ["健康通过", `${okCount} / ${enabledCount}`],
    ["单实例资源采集", monState]
  ]);
  table("health-modules", ["模块", "状态", "模式", "检测耗时（ms）"], modules.map((item) =>
    [item.module, !item.enabled ? badge("未启用") : item.ok === true ? badge("正常", "ok") :
      item.ok === false ? badge("异常", "bad") : badge("状态未知"), item.mode, item.duration_ms]));
}

function readConfig(form) {
  const fields = form.elements;
  const ranges = parseStrictRangesJSON(fields.testbotRanges.value);
  const selectedOpts = fields.disabledTools.selectedOptions
    ? Array.from(fields.disabledTools.selectedOptions, (option) => option.value)
    : Array.from(fields.disabledTools.options ?? []).filter((o) => o.selected).map((o) => o.value);
  const num = (el) => Number.isFinite(el.valueAsNumber) ? el.valueAsNumber : Number(el.value);
  return {
    query_max_rows: num(fields.maxRows),
    settings: {
      redis_max_items: num(fields.redisMaxItems),
      readonly_api_timeout_sec: num(fields.apiTimeout),
      readonly_api_max_kb: num(fields.apiMaxKB),
      disabled_tools: selectedOpts,
      testbot_ranges: ranges,
      test_lab: {
        enabled: fields.labEnabled.checked,
        ...Object.fromEntries(labConfigFields.map(([key]) => [key, num(fields[key])]))
      }
    }
  };
}

/* ---------------- Theme, Layout Order, Wallboard & Command Palette ---------------- */

function applyTheme(theme) {
  const resolved = theme === "light" ? "light" : "dark";
  document.documentElement.dataset.theme = resolved;
  const btn = get("theme-toggle");
  if (btn) btn.textContent = resolved === "light" ? "切换暗色" : "切换亮色";
  try {
    localStorage.setItem(THEME_STORAGE_KEY, resolved);
  } catch {
    // Ignore storage quota / privacy mode restrictions.
  }
}

function loadSavedLayout() {
  const grid = get("cockpit-grid");
  if (!grid) return;
  let order = DEFAULT_CARD_ORDER;
  try {
    const raw = JSON.parse(localStorage.getItem(LAYOUT_STORAGE_KEY) || "null");
    if (raw?.version === 1 && Array.isArray(raw.order)) order = raw.order;
  } catch {
    order = DEFAULT_CARD_ORDER;
  }
  applyCardOrder(order, false);
}

function applyCardOrder(order, persist = true) {
  const grid = get("cockpit-grid");
  if (!grid || !grid.children?.length) return;
  const byId = new Map();
  for (const child of grid.children) {
    const id = child.getAttribute?.("data-card-id") || child.dataset?.cardId;
    if (id) byId.set(id, child);
  }
  if (!byId.size) return;
  const normalized = [...order.filter((id) => byId.has(id)), ...DEFAULT_CARD_ORDER.filter((id) => byId.has(id) && !order.includes(id))];
  grid.replaceChildren(...normalized.map((id) => byId.get(id)));
  if (persist) {
    try {
      localStorage.setItem(LAYOUT_STORAGE_KEY, JSON.stringify({version: 1, order: normalized}));
    } catch {
      // Ignore private mode restrictions.
    }
  }
}

function moveCockpitCard(cardId, delta) {
  const grid = get("cockpit-grid");
  if (!grid) return;
  const current = Array.from(grid.children).map((c) => c.getAttribute?.("data-card-id") || c.dataset?.cardId).filter(Boolean);
  const idx = current.indexOf(cardId);
  const nextIdx = idx + delta;
  if (idx < 0 || nextIdx < 0 || nextIdx >= current.length) return;
  [current[idx], current[nextIdx]] = [current[nextIdx], current[idx]];
  applyCardOrder(current, true);
}

function toggleWallboard() {
  const next = document.documentElement.dataset.wallboard !== "true";
  document.documentElement.dataset.wallboard = next ? "true" : "false";
  const btn = get("wallboard-toggle");
  if (btn) btn.textContent = next ? "退出大屏" : "监控大屏";
  if (next && document.documentElement.requestFullscreen) {
    document.documentElement.requestFullscreen().catch(() => {});
  } else if (!next && document.fullscreenElement && document.exitFullscreen) {
    document.exitFullscreen().catch(() => {});
  }
}

function openCmdk() {
  const modal = get("cmdk-modal");
  const input = get("cmdk-input");
  if (!modal || !input) return;
  modal.hidden = false;
  input.value = "";
  renderCmdkList("");
  input.focus();
}

function closeCmdk() {
  const modal = get("cmdk-modal");
  if (modal) modal.hidden = true;
}

function buildCmdkEntries() {
  const entries = [
    {label: "页面 · 全局驾驶舱", tag: "#overview", run: () => { location.hash = "overview"; }},
    {label: "页面 · 服务与运维中心", tag: "#services", run: () => { location.hash = "services"; }},
    {label: "页面 · 配置中心", tag: "#config", run: () => { location.hash = "config"; }},
    {label: "页面 · 调用观测中心", tag: "#calls", run: () => { location.hash = "calls"; }},
    {label: "页面 · 系统自检", tag: "#health", run: () => { location.hash = "health"; }}
  ];
  for (const svc of serviceStatuses) {
    for (const proc of svc.processes ?? []) {
      entries.push({
        label: `进程 · ${svc.service} / ${proc.process}`,
        tag: proc.state || "UNKNOWN",
        run: () => {
          location.hash = "services";
          openServiceDrawer(svc.service, proc.process, get("cmdk-trigger"));
        }
      });
    }
  }
  for (const tool of config?.disableable_tools ?? []) {
    entries.push({
      label: `MCP 工具 · ${tool}`,
      tag: "跳转调用明细",
      run: () => {
        callsQuery = new URLSearchParams({tool});
        if (get("calls-tool-input")) get("calls-tool-input").value = tool;
        location.hash = "calls";
        showView();
      }
    });
  }
  return entries;
}

function renderCmdkList(keyword) {
  const list = get("cmdk-list");
  if (!list) return;
  const q = keyword.trim().toLowerCase();
  cmdkCandidates = buildCmdkEntries().filter((e) => !q || e.label.toLowerCase().includes(q) || e.tag.toLowerCase().includes(q)).slice(0, 20);
  cmdkIndex = 0;
  if (!cmdkCandidates.length) {
    list.replaceChildren(text("li", "无匹配结果", "notice"));
    return;
  }
  list.replaceChildren(...cmdkCandidates.map((entry, idx) => {
    const li = document.createElement("li");
    const btn = text("button", "", "cmdk-item");
    btn.type = "button";
    btn.setAttribute("aria-selected", idx === cmdkIndex ? "true" : "false");
    btn.append(text("span", entry.label), badge(entry.tag));
    btn.onclick = () => {
      closeCmdk();
      entry.run();
    };
    li.append(btn);
    return li;
  }));
}

/* ---------------- Navigation, Polling & Event Wiring ---------------- */

async function viewAction(action) {
  const errorNode = get("page-error");
  errorNode.textContent = "";
  try {
    await action();
  } catch (error) {
    errorNode.textContent = error.message;
  }
}

function activePage() {
  const selection = location.hash.slice(1);
  return viewNames.includes(selection) ? selection : "overview";
}

function showView() {
  const page = activePage();
  if (page !== "lab") leaveLab();
  for (const name of viewNames) {
    get(name).hidden = name !== page;
    const link = document.querySelector(`nav a[href="#${name}"]`);
    if (name === page) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }
  if (page !== "services" && followState.timer) {
    stopLogFollow();
    get("logs-status").textContent = "已停止跟随。";
  }
  return viewAction({overview: loadOverview, services: loadServices, config: loadConfig,
    calls: loadObservability, health: loadHealth, lab: enterLab}[page]);
}

async function backgroundTick() {
  if (document.hidden || !session || Date.now() < nextPollAt) return;
  const page = activePage();
  try {
    if (page === "overview") {
      await Promise.allSettled([pollEvents(), loadMonitorTelemetry(), refreshOverviewAlerts()]);
      if (Date.now() - lastSeriesPollAt >= 30000) {
        lastSeriesPollAt = Date.now();
        const win = get("overview-window")?.value || "24h";
        const series = await api("api/calls/series?window=" + encodeURIComponent(win));
        latestSeries = series;
        renderCallsKPIs(series);
        renderSeriesSVG("overview-series-chart", "overview-series-summary", series, false);
      }
      if (drawerState.open) await refreshDrawerHistory();
    } else if (page === "services") {
      await loadServiceStatus();
      if (drawerState.open) await refreshDrawerHistory();
    } else if (page === "calls" && Date.now() - lastSeriesPollAt >= 30000) {
      lastSeriesPollAt = Date.now();
      await loadCallSeries();
    }
    pollFailures = 0;
    nextPollAt = Date.now() + 5000;
    updateTopbarSync("ok", "实时同步 · 5s");
  } catch {
    pollFailures = Math.min(pollFailures + 1, 4);
    const delay = 5000 * Math.pow(2, pollFailures);
    nextPollAt = Date.now() + delay;
    updateTopbarSync("warn", `退避重试 · ${Math.round(delay / 1000)}s`);
  }
}

wireLab();
get("overview-refresh").onclick = () => viewAction(loadOverview);
get("overview-window").onchange = () => viewAction(loadOverview);
get("monitor-metric-select").onchange = () => viewAction(loadMonitorTelemetry);
get("kpi-jump-abnormal").onclick = () => {
  get("service-filter-state").value = "abnormal";
  get("service-filter-group").value = "all";
  get("service-filter-query").value = "";
  selectWorkbenchService("all");
  setWorkbenchPane("processes");
  location.hash = "services";
  return showView();
};

get("theme-toggle").onclick = () => {
  const next = document.documentElement.dataset.theme === "light" ? "dark" : "light";
  applyTheme(next);
};
get("wallboard-toggle").onclick = toggleWallboard;
get("layout-reset").onclick = () => applyCardOrder(DEFAULT_CARD_ORDER, true);

for (const btn of document.querySelectorAll?.(".card-up, .card-down") ?? []) {
  btn.onclick = (event) => {
    const card = event.currentTarget.closest?.("[data-card-id]");
    if (card) moveCockpitCard(card.dataset.cardId, Number(event.currentTarget.dataset.move || 0));
  };
}

get("cmdk-trigger").onclick = openCmdk;
get("cmdk-close").onclick = closeCmdk;
get("cmdk-input").oninput = (event) => renderCmdkList(event.currentTarget.value);

if (get("service-filter-service")) get("service-filter-service").onchange = () => selectWorkbenchService(get("service-filter-service").value);
get("service-filter-state").onchange = renderFilteredServiceTable;
get("service-filter-group").onchange = renderFilteredServiceTable;
get("service-filter-query").oninput = renderFilteredServiceTable;
get("drawer-close").onclick = closeServiceDrawer;
if (get("drawer-backdrop")) get("drawer-backdrop").onclick = closeServiceDrawer;
get("drawer-window").onchange = () => refreshDrawerHistory();
get("drawer-jump-logs").onclick = () => {
  const {service, process} = drawerState;
  closeServiceDrawer();
  return openWorkbenchLogs(service, process, undefined, true);
};

get("config-refresh").onclick = () => viewAction(loadConfig);
get("publish").oninput = (event) => {
  if (event?.target?.name === "testbotRanges") {
    syncRangesFromJSONInput();
  } else {
    markDraftEdited();
  }
};
for (const radioId of ["ranges-mode-inherit", "ranges-mode-disable", "ranges-mode-custom"]) {
  const el = get(radioId);
  if (el) {
    el.onchange = () => {
      if (!el.checked) return;
      lastValidRangesState.mode = el.value;
      jsonDirtyInvalid = false;
      syncRangesUIToState(true);
      markDraftEdited();
    };
  }
}
get("ranges-add-row").onclick = () => {
  if (lastValidRangesState.rows.length >= 100) return;
  lastValidRangesState.rows.push({prefix: "55501000", from: 0, to: 0});
  syncRangesUIToState(true);
  markDraftEdited();
};
get("ranges-toggle-json").onclick = () => {
  if (jsonModeActive && jsonDirtyInvalid) {
    if (!window.confirm("当前高级 JSON 存在未通过校验的修改，切回可视化表单将恢复上次合法号段，是否继续？")) return;
    jsonDirtyInvalid = false;
    if (get("ranges-error")) get("ranges-error").textContent = "";
  }
  jsonModeActive = !jsonModeActive;
  get("ranges-toggle-json").textContent = jsonModeActive ? "切换可视化表单" : "切换高级 JSON";
  syncRangesUIToState(true);
};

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
    draftValidated = true;
    message.textContent = "校验通过。";
    if (get("config-validation-badge")) get("config-validation-badge").textContent = "草稿已校验通过 · 可直接发布";
  } catch (error) {
    draftValidated = false;
    message.textContent = error.message;
  }
};

for (const pane of workbenchPanes) {
  get(`workbench-tab-${pane}`).onclick = () => setWorkbenchPane(pane);
}
get("overview-open-alerts").onclick = () => openWorkbenchAlert();
get("log-target").onchange = () => resetWorkbenchLogContext();
get("workbench-process-matrix").ontoggle = () => {
  if (get("workbench-process-matrix").open) renderServiceMatrix("services-cards");
};
get("services-refresh").onclick = () => viewAction(loadServices);
get("health-refresh").onclick = () => viewAction(loadHealth);
get("logs-follow-toggle").onclick = toggleLogFollow;
get("log-search-form").onsubmit = submitLogSearch;
get("alert-ack-form").onsubmit = submitAlertAck;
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
  return viewAction(() => Promise.all([loadCallStats(), loadCallSeries()]));
};
get("calls-filter").onsubmit = (event) => {
  event.preventDefault();
  callsQuery = new URLSearchParams();
  for (const [name, value] of new FormData(event.currentTarget)) {
    if (value) callsQuery.set(name, name === "from" || name === "to" ? new Date(value).toISOString() : value);
  }
  viewAction(loadCalls);
};

document.addEventListener?.("keydown", (event) => {
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
    event.preventDefault();
    if (get("cmdk-modal")?.hidden) openCmdk(); else closeCmdk();
    return;
  }
  if (event.key === "Escape") {
    if (!get("cmdk-modal")?.hidden) {
      closeCmdk();
      return;
    }
    if (drawerState.open) {
      closeServiceDrawer();
    }
  }
  if (!get("cmdk-modal")?.hidden && cmdkCandidates.length) {
    if (event.key === "ArrowDown") {
      event.preventDefault();
      cmdkIndex = (cmdkIndex + 1) % cmdkCandidates.length;
      const buttons = get("cmdk-list")?.querySelectorAll?.(".cmdk-item") ?? [];
      buttons.forEach((b, i) => b.setAttribute("aria-selected", i === cmdkIndex ? "true" : "false"));
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      cmdkIndex = (cmdkIndex - 1 + cmdkCandidates.length) % cmdkCandidates.length;
      const buttons = get("cmdk-list")?.querySelectorAll?.(".cmdk-item") ?? [];
      buttons.forEach((b, i) => b.setAttribute("aria-selected", i === cmdkIndex ? "true" : "false"));
    } else if (event.key === "Enter") {
      event.preventDefault();
      const picked = cmdkCandidates[cmdkIndex];
      if (picked) {
        closeCmdk();
        picked.run();
      }
    }
  }
});

document.addEventListener?.("visibilitychange", () => {
  if (document.hidden) {
    updateTopbarSync("", "后台已暂停轮询");
  } else if (session) {
    nextPollAt = 0;
    backgroundTick();
  }
});

try {
  const savedTheme = localStorage.getItem(THEME_STORAGE_KEY);
  if (savedTheme === "light" || savedTheme === "dark") applyTheme(savedTheme);
} catch {
  // Ignore storage restrictions.
}
loadSavedLayout();

viewAction(async () => {
  session = await api("api/session");
  get("session").textContent = `${session.actor} · ${session.role === "admin" ? "管理员" : "查看者"}`;
  window.addEventListener("hashchange", showView);
  await showView();
  setInterval(backgroundTick, 5000);
});
