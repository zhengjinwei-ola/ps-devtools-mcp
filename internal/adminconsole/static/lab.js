"use strict";

const lab = {
  pane: "bots", selected: new Set(), cursor: "", next: "", runID: "",
  report: null, editing: null, pendingCreate: null, pendingStop: null,
  controller: null, timer: null, busy: false, accepting: false, defaultBudget: null, maxBudget: 0
};
const labStatuses = {
  running: "执行中", stopping: "停止中", blocked: "待核查", passed: "通过",
  failed: "失败", expired: "已过期", stopped: "已停止", pending: "在途",
  unknown: "待核查", skipped: "已跳过", success: "已记录", received: "已收到响应"
};
const labMessages = {
  lab_unavailable: "Test Lab 未启用或服务尚未接线。",
  access_denied: "当前账号没有访问权限。",
  lab_audit_unavailable: "审计暂不可用，操作未执行。",
  lab_audit_outcome_unknown: "操作结果待核对，请先刷新任务或角色资料。",
  commit_unknown: "提交结果待核对，请先刷新任务或角色资料。",
  store_unavailable: "Test Lab 数据暂不可用。",
  bot_busy: "角色已被占用",
  stale_revision: "角色资料已更新，请刷新并核对最新版本。",
  stale_sequence: "任务已更新，请刷新并核对最新状态。",
  key_conflict: "记录与当前操作参数冲突，请刷新后核对。",
  run_blocked: "任务有待核查的步骤。",
  invalid_input: "输入无效，请核对 Lab 表单。"
};
const labAdmin = () => session?.role === "admin" && Boolean(session.csrf_token);
const labStatus = (text) => { get("lab-status").textContent = text; };
const labText = (tag, text) => Object.assign(document.createElement(tag), {textContent: text});
const labLabel = (status) => labStatuses[status] ?? status;

function labAvailabilityLabel(status) {
  if (labAccepting(status)) return "可接收新任务";
  return ({disabled: "已停用", enabled: "不可用", unavailable: "不可用"})[status?.state] ?? "状态未知";
}

const labAccepting = (status) => status?.available === true && status.state === "enabled";

function renderLabAvailability(status) {
  lab.accepting = labAccepting(status);
  get("lab-availability").textContent = "Test Lab " + labAvailabilityLabel(status);
  get("lab-create").hidden = !labAdmin() || !lab.accepting;
  const budget = get("lab-budget");
  const defaultBudget = status.settings?.default_budget;
  lab.maxBudget = status.settings?.max_budget ?? 0;
  if (Number.isInteger(defaultBudget) && (lab.defaultBudget === null || Number(budget.value) === lab.defaultBudget)) {
    budget.value = String(defaultBudget);
  }
  lab.defaultBudget = defaultBudget;
  budget.max = String(lab.maxBudget);
}

function labError(error) {
  const conflicts = error.payload?.conflict_uids ?? [];
  labStatus((labMessages[error.code] ?? error.message) +
    (conflicts.length ? " · UID " + conflicts.join("、") : ""));
}

async function labRead(endpoint, params, signal) {
  const query = new URLSearchParams(params);
  const response = await fetch("api/lab/" + endpoint + (query.size ? "?" + query : ""), {
    credentials: "same-origin", redirect: "error", signal
  });
  const data = await response.json();
  if (!response.ok) throw Object.assign(new Error(`请求失败（${response.status}）`), {code: data.error});
  return data;
}

function leaveLab() {
  clearTimeout(lab.timer);
  lab.controller?.abort();
  lab.controller = null;
  lab.editing = null;
  get("lab-edit").hidden = true;
  get("lab-note").value = "";
}

function enterLab() {
  for (const id of ["lab-query-label", "lab-sample"]) get(id).hidden = !labAdmin();
  get("lab-create").hidden = true;
  return loadLab();
}

function selectLabPane(pane) {
  lab.pane = pane;
  lab.cursor = "";
  lab.next = "";
  for (const key of ["bots", "runs"]) {
    get("lab-" + key).hidden = key !== pane;
    get("lab-" + key + "-tab").setAttribute("aria-pressed", String(key === pane));
  }
  return loadLab();
}

function renderLabSelection() {
  get("lab-selection").textContent = lab.selected.size ?
    `已选 ${lab.selected.size} 名角色 · UID ${[...lab.selected].join("、")}` : "未选择角色";
}

function renderLabBots(items, next) {
  const list = get("lab-bot-list");
  renderLabSelection();
  list.replaceChildren(...items.map((bot) => {
    const row = document.createElement("div");
    row.className = "lab-row";
    const text = `${bot.alias || bot.nickname || "角色"} · UID ${bot.uid} · ${bot.lease_run ? "占用中" : "空闲"}`;
    if (labAdmin()) {
      const label = document.createElement("label");
      const check = document.createElement("input");
      check.type = "checkbox";
      check.checked = lab.selected.has(bot.uid);
      check.disabled = Boolean(bot.lease_run) && !check.checked;
      check.onchange = () => {
        if (!check.checked) lab.selected.delete(bot.uid);
        else if (lab.selected.size < 16 && !bot.lease_run) lab.selected.add(bot.uid);
        else {
          check.checked = false;
          labStatus("最多选择 16 名空闲角色。");
        }
        check.disabled = Boolean(bot.lease_run) && !check.checked;
        renderLabSelection();
      };
      label.append(check, " " + text);
      row.append(label, workbenchButton("编辑资料", () => openLabEdit(bot)));
      row.append(labText("p", `大区 ${bot.bigarea_id ?? "未知"} · 余额 ${bot.balance ?? "未知"} · CP ${bot.cp_status ?? "未知"} · 采样 ${bot.sampled_at ?? "未知"}`));
    } else row.append(labText("span", text));
    return row;
  }));
  if (!items.length) list.append(labText("p", "暂无符合条件的角色。"));
  get("lab-bot-next").hidden = !next;
}

function openLabEdit(bot) {
  lab.editing = bot;
  get("lab-edit").hidden = false;
  get("lab-edit-target").textContent = `UID ${bot.uid} · 修订 ${bot.revision}`;
  get("lab-alias").value = bot.alias ?? "";
  get("lab-tags").value = (bot.tags ?? []).join(", ");
  get("lab-note").value = bot.note ?? "";
  get("lab-alias").focus();
}

function renderLabRuns(items, next) {
  const list = get("lab-run-list");
  list.replaceChildren(...items.map((run) => {
    const button = workbenchButton(`${run.title || run.run_id} · ${labLabel(run.status)}`, () => {
      lab.runID = run.run_id;
      lab.report = null;
      get("lab-report").hidden = true;
      return loadLab({focusReport: true});
    });
    button.setAttribute("aria-pressed", String(run.run_id === lab.runID));
    return button;
  }));
  if (!items.length) list.append(labText("p", "暂无测试任务。"));
  get("lab-run-next").hidden = !next;
}

function labEvidence(step) {
  const details = document.createElement("details");
  details.className = "lab-row";
  details.append(labText("summary", `#${step.seq} · ${step.kind === "assert" ? "断言" : step.kind} · ${labLabel(step.outcome)}`));
  const fields = {
    uid: "UID", started_at: "UTC", elapsed_ms: "耗时（ms）", stage: "阶段",
    request_id: "请求 ID", trace_id: "Trace ID", http_status: "HTTP",
    business_code: "业务码", reason_code: "原因", client_version: "版本",
    platform: "平台", language: "语言", target_seq: "目标步骤", evidence_ref: "证据引用", identity: "操作身份"
  };
  const values = {...step, ...step.evidence};
  const list = document.createElement("dl");
  for (const [key, label] of Object.entries(fields)) {
    if (values[key] !== undefined) list.append(labText("dt", label), labText("dd", values[key]));
  }
  details.append(list);
  if (["unknown", "blocked"].includes(step.outcome)) details.append(labText("p", "请先核对业务结果，避免重复发送。"));
  if (labAdmin() && session.log_search && /^[A-Za-z0-9_-]{1,64}$/.test(step.evidence?.trace_id ?? "")) {
    details.append(workbenchButton("预填日志检索", async () => {
      location.hash = "services";
      await showView();
      setWorkbenchPane("logs");
      const form = get("log-search-form");
      form.closest("details").open = true;
      form.elements.kind.value = "trace";
      form.elements.value.value = step.evidence.trace_id;
      form.elements.level.value = "";
      form.elements.value.focus();
    }));
  }
  return details;
}

function renderLabReport(report, append = false) {
  const run = report.run;
  get("lab-report").hidden = false;
  get("lab-report-title").textContent = run.title || run.run_id;
  get("lab-run-meta").textContent = `${labLabel(run.status)} · 已用 ${run.used} / ${run.budget} 次 · ${run.run_id} · UID ${(run.actors ?? []).map(({uid}) => uid).join("、")}`;
  get("lab-stop").hidden = !labAdmin() || !["running", "blocked"].includes(run.status);
  get("lab-export").hidden = !labAdmin();
  const steps = get("lab-steps");
  if (!append) steps.replaceChildren();
  steps.append(...(report.steps ?? []).map(labEvidence));
  if (!append && labAdmin() && !report.steps?.length) steps.append(labText("p", "暂无证据步骤。"));
  get("lab-step-next").hidden = !labAdmin() || !report.next_seq;
}

async function loadLab({sample = false, append = false, focusReport = false, polling = false} = {}) {
  if (activePage() !== "lab") return;
  clearTimeout(lab.timer);
  lab.controller?.abort();
  const controller = new AbortController();
  lab.controller = controller;
  const {signal} = controller;
  const read = (endpoint, params) => labRead(endpoint, params, signal);
  if (!polling) labStatus("正在读取…");
  try {
    const status = await read("status");
    if (signal.aborted) return;
    renderLabAvailability(status);
    if (lab.pane === "bots") {
      const params = {cursor: lab.cursor, free: get("lab-free").checked === true};
      if (labAdmin()) Object.assign(params, {q: get("lab-query").value, refresh: sample});
      const [page, profiles] = await Promise.all([read("bots", params), read("profiles")]);
      if (signal.aborted) return;
      lab.next = page.next_cursor;
      renderLabBots(page.items ?? [], lab.next);
      const supported = profiles ?? [];
      get("lab-profiles").replaceChildren(...(supported.length ? supported.map(
        (item) => labText("li", [item.platform, item.language, item.client_version].filter(Boolean).join(" · "))
      ) : [labText("li", "暂无已确认支持的配置。")]));
    } else {
      const id = lab.runID;
      const after = append ? lab.report?.next_seq : 0;
      const priorCount = get("lab-steps").children.length;
      const [page, report] = await Promise.all([
        read("runs", {cursor: lab.cursor}),
        id && !(polling && lab.report) ? read("report", {run_id: id, after_seq: after ?? 0}) : null
      ]);
      if (signal.aborted) return;
      lab.next = page.next_cursor;
      renderLabRuns(page.items ?? [], lab.next);
      if (report) {
        if (append && lab.report?.run.last_seq === report.run.last_seq && lab.report.run.touched_at === report.run.touched_at) {
          report.run.in_flight ??= lab.report.run.in_flight;
        }
        lab.report = report;
        renderLabReport(report, append);
        if (focusReport) get("lab-report-title").focus();
        if (append) get("lab-steps").children[priorCount]?.firstElementChild?.focus();
      } else if (!id) get("lab-report").hidden = true;
    }
    if (!polling || lab.readFailed) labStatus("");
    lab.readFailed = false;
  } catch (error) {
    if (!signal.aborted) {
      lab.readFailed = true;
      labError(error);
    }
  } finally {
    if (!signal.aborted) {
      // Avoid replacing focused controls and open evidence during background reads.
      lab.timer = setTimeout(scheduleLabPoll, 15000);
    }
  }
}

function scheduleLabPoll() {
  if (activePage() !== "lab") return;
  if (document.hidden || lab.busy || get("lab").contains(document.activeElement)) {
    lab.timer = setTimeout(scheduleLabPoll, 15000);
  } else loadLab({polling: true});
}

async function mutateLab(endpoint, body, success) {
  if (!labAdmin() || lab.busy) return;
  clearTimeout(lab.timer);
  lab.controller?.abort();
  lab.busy = true;
  try {
    const result = await api("api/lab/" + endpoint, {...body, confirm_side_effect: true});
    await success(result);
  } catch (error) {
    if (activePage() === "lab") labError(error);
  } finally {
    lab.busy = false;
    if (activePage() === "lab") {
      clearTimeout(lab.timer);
      lab.timer = setTimeout(scheduleLabPoll, 15000);
    }
  }
}

function labOperationKey(previous, intent) {
  const signature = JSON.stringify(intent);
  return previous?.signature === signature ? previous : {signature, key: crypto.randomUUID()};
}

// Build the file from a consistent, contiguous prefix. User text, opaque
// identifiers and evidence references stay out of the downloadable projection.
async function collectLabExport(runID, read) {
  let cursor = 0;
  let snapshot;
  const steps = [];
  const uid = (value) => typeof value === "string" && /^[1-9][0-9]{0,19}$/.test(value);
  const timestamp = (value) => typeof value === "string" && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value) ? value : undefined;
  const integer = (value) => Number.isSafeInteger(value) ? value : undefined;
  const allowed = (value, values) => values.includes(value) ? value : undefined;
  for (;;) {
    const {run, steps: page = [], next_seq: next} = await read(cursor);
    if (run.run_id !== runID || !Number.isSafeInteger(run.last_seq) || run.last_seq < 0 ||
        (snapshot && (run.last_seq !== snapshot.last_seq || run.touched_at !== snapshot.touched_at || run.status !== snapshot.status))) {
      throw new Error("任务在读取期间发生变化，未导出。");
    }
    snapshot ??= run;
    for (const step of page) {
      if (step.seq !== steps.length + 1 || step.seq > snapshot.last_seq) throw new Error("步骤分页不完整，未导出。");
      const evidence = step.evidence ?? {};
      steps.push({
        seq: step.seq, uid: uid(step.uid) ? step.uid : undefined,
        kind: allowed(step.kind, ["app", "login", "assert", "resolve", "resume", "stop", "finish", "create"]),
        outcome: allowed(step.outcome, Object.keys(labStatuses)),
        started_at: timestamp(step.started_at), elapsed_ms: integer(step.elapsed_ms),
        evidence: {
          http_status: integer(evidence.http_status),
          business_code: /^-?\d{1,10}$/.test(evidence.business_code) ? evidence.business_code : undefined,
          target_seq: integer(evidence.target_seq),
          client_version: /^\d{1,4}(?:\.\d{1,4}){3}$/.test(evidence.client_version) ? evidence.client_version : undefined,
          platform: allowed(evidence.platform, ["ios", "android"]),
          language: allowed(evidence.language, ["zh_cn", "en", "ar"])
        }
      });
    }
    if (!next) {
      if (steps.length !== snapshot.last_seq) throw new Error("步骤分页不完整，未导出。");
      break;
    }
    if (next !== steps.length || next <= cursor || next >= snapshot.last_seq) throw new Error("步骤分页不完整，未导出。");
    cursor = next;
  }
  return {
    run: {
      run_id: runID, status: allowed(snapshot.status, Object.keys(labStatuses)),
      actors: (snapshot.actors ?? []).map(({uid: id}) => id).filter(uid),
      budget: integer(snapshot.budget), used: integer(snapshot.used),
      created_at: timestamp(snapshot.created_at), touched_at: timestamp(snapshot.touched_at), last_seq: snapshot.last_seq
    }, steps
  };
}

async function exportLabReport() {
  if (!labAdmin() || lab.busy || !lab.report) return;
  const id = lab.runID;
  if (!/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(id)) return;
  clearTimeout(lab.timer);
  lab.controller?.abort();
  const controller = new AbortController();
  lab.controller = controller;
  lab.busy = true;
  labStatus("正在读取完整报告…");
  try {
    const output = await collectLabExport(id, (after) => labRead("report", {run_id: id, after_seq: after}, controller.signal));
    if (controller.signal.aborted || id !== lab.runID || !labAdmin()) return;
    const url = URL.createObjectURL(new Blob([JSON.stringify(output, null, 2)], {type: "application/json"}));
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = "test-lab-" + id + ".json";
    anchor.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    labStatus("脱敏报告已生成。");
  } catch (error) {
    if (!controller.signal.aborted) labError(error);
  } finally {
    lab.busy = false;
    if (!controller.signal.aborted) lab.timer = setTimeout(scheduleLabPoll, 15000);
  }
}

function wireLab() {
  get("lab-bots-tab").onclick = () => selectLabPane("bots");
  get("lab-runs-tab").onclick = () => selectLabPane("runs");
  get("lab-refresh").onclick = () => loadLab();
  get("lab-sample").onclick = () => loadLab({sample: true});
  get("lab-bot-filter").onsubmit = (event) => {
    event.preventDefault();
    lab.cursor = "";
    return loadLab();
  };
  get("lab-bot-next").onclick = get("lab-run-next").onclick = () => {
    lab.cursor = lab.next;
    return loadLab();
  };
  get("lab-step-next").onclick = () => loadLab({append: true});
  get("lab-clear").onclick = () => {
    lab.selected.clear();
    return loadLab();
  };
  get("lab-edit-close").onclick = () => {
    lab.editing = null;
    get("lab-edit").hidden = true;
    get("lab-note").value = "";
    get("lab-refresh").focus();
  };
  get("lab-edit").onsubmit = (event) => {
    event.preventDefault();
    if (!lab.editing) return;
    const {uid, revision} = lab.editing;
    return mutateLab("bots/edit", {
      uid, revision, alias: get("lab-alias").value.trim(), note: get("lab-note").value.trim(),
      tags: get("lab-tags").value.split(",").map((tag) => tag.trim()).filter(Boolean)
    }, async () => {
      if (activePage() !== "lab") return;
      get("lab-edit-close").onclick();
      await loadLab();
    });
  };
  get("lab-create").onsubmit = (event) => {
    event.preventDefault();
    if (!labAdmin() || !lab.accepting || lab.busy) return;
    const intent = {title: get("lab-title").value.trim(), uids: [...lab.selected].sort(), budget: Number(get("lab-budget").value)};
    if (!intent.uids.length || !intent.title || !Number.isInteger(intent.budget) || intent.budget < 1 || intent.budget > lab.maxBudget) {
      labStatus("请选择角色并填写标题与调用预算。");
      return;
    }
    if (!window.confirm(`创建「${intent.title}」？\nUID ${intent.uids.join("、")}\n预算 ${intent.budget} 次调用`)) return;
    lab.pendingCreate = labOperationKey(lab.pendingCreate, intent);
    return mutateLab("runs/create", {...intent, create_key: lab.pendingCreate.key}, async (run) => {
      lab.pendingCreate = null;
      lab.selected.clear();
      lab.runID = run.run_id;
      lab.report = null;
      if (activePage() === "lab") {
        await selectLabPane("runs");
        if (activePage() === "lab") get("lab-report-title").focus();
      }
    });
  };
  get("lab-stop").onclick = () => {
    if (!labAdmin() || lab.busy || !lab.report) return;
    const run = lab.report.run;
    if (!Number.isInteger(run.in_flight) || run.in_flight < 0) {
      labStatus("在途数量未知，请刷新后再停止。");
      return;
    }
    if (!window.confirm(`在途请求 ${run.in_flight} 个。停止将禁止新步骤，已受理的操作不会回滚。确认停止？`)) return;
    const intent = {run_id: run.run_id, expected_seq: run.last_seq};
    lab.pendingStop = labOperationKey(lab.pendingStop, intent);
    return mutateLab("runs/stop", {...intent, op_id: lab.pendingStop.key}, async () => {
      lab.pendingStop = null;
      await loadLab();
    });
  };
  get("lab-export").onclick = exportLabReport;
}
