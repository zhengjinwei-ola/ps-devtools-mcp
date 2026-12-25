// Run with: node --test scripts/test-admin-paths.cjs
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');
const test = require('node:test');
const {createContext, runInContext} = require('node:vm');

const dir = join(__dirname, '../internal/adminconsole/static');
const html = readFileSync(join(dir, 'index.html'), 'utf8');
const script = readFileSync(join(dir, 'lab.js'), 'utf8') + '\n' + readFileSync(join(dir, 'app.js'), 'utf8');

for (const prefix of ['/', '/ps-devtools/admin/']) {
  test(`Test Lab configuration and runtime status resolve under ${prefix}`, async () => {
    const lab = {enabled: true, concurrency: 2, default_budget: 8, max_budget: 24, requests_per_minute: 32, idle_timeout_minutes: 15, retention_days: 10};
    const env = buildSandbox(prefix, {
      'config/current': {
        supported: true, baseline_rows: 500, published: {id: 4, max_rows: 20, settings: {test_lab: lab}},
        test_lab_status: {available: false, state: 'unavailable'}
      },
      'lab/status': {available: false, state: 'unavailable', settings: lab},
      'lab/bots': {items: []}, 'lab/profiles': []
    });
    await runInContext(script, env.context);
    await runInContext('loadConfig()', env.context);
    const configState = JSON.stringify(env.elements.get('config-state').children);
    assert.match(configState, /Test Lab 实际状态/);
    assert.match(configState, /不可用/);
    assert.match(JSON.stringify(env.elements.get('config-tri-compare').children), /Test Lab 开关/);
    const draft = runInContext("readConfig(get('publish')).settings.test_lab", env.context);
    assert.deepEqual(JSON.parse(JSON.stringify(draft)), lab);
    await runInContext('location.hash = "#lab"; showView()', env.context);
    assert.ok(env.requests.some(({url}) => url.pathname === prefix + 'api/lab/status'));
    assert.match(env.elements.get('lab-availability').textContent, /不可用/);
    assert.equal(env.elements.get('lab-create').hidden, true);
  });
}

test('disabled Test Lab preserves run history but cannot create a run', async () => {
  const env = buildSandbox('/', {
    'lab/status': {available: true, state: 'disabled', settings: {default_budget: 16, max_budget: 64}},
    'lab/bots': {items: []}, 'lab/profiles': [], 'lab/runs': {items: []}
  });
  await runInContext(script, env.context);
  await runInContext('location.hash = "#lab"; showView()', env.context);
  assert.match(env.elements.get('lab-availability').textContent, /已停用/);
  assert.equal(env.elements.get('lab-create').hidden, true);
  await runInContext("selectLabPane('runs')", env.context);
  assert.ok(env.requests.some(({url}) => url.pathname === '/api/lab/runs'));
});

test('sidebar keeps all six hash links with decorative icons', () => {
  const nav = html.match(/<nav\b[^>]*>([\s\S]*?)<\/nav>/)[1];
  const links = [...nav.matchAll(/<a href="#([^"]+)"[^>]*>([\s\S]*?)<\/a>/g)];
  assert.deepEqual(links.map(([, hash]) => hash), ['overview', 'services', 'config', 'calls', 'health', 'lab']);
  for (const [, , content] of links) assert.match(content, /<svg[^>]+aria-hidden="true"/);
});

test('scrolling tables have keyboard focus and accessible names', () => {
  const regions = [...html.matchAll(/<div\b[^>]*\bclass="[^"]*\btable-frame\b[^"]*"[^>]*>/g)].map(([tag]) => tag);
  assert.ok(regions.length >= 11, `expected >= 11 table-frame regions, got ${regions.length}`);
  const labels = new Set();
  for (const region of regions) {
    assert.match(region, /\btabindex="0"/, region);
    assert.match(region, /\brole="region"/, region);
    const name = region.match(/\baria-label="([^"\s][^"]*)"/)?.[1];
    assert.ok(name && !labels.has(name), region);
    labels.add(name);
  }
});

test('static HTML and JS never use inline style attributes to preserve strict style-src self CSP', () => {
  assert.doesNotMatch(html, /\sstyle\s*=/i);
  assert.doesNotMatch(script, /\.style\b|setAttribute\(\s*['"]style['"]/);
});

function buildSandbox(prefix, overrides = {}) {
  const page = new URL(`${prefix}#overview`, 'https://dev.example.invalid');
  const elements = new Map();
  const requests = [];
  const confirmations = [];
  const storage = new Map();
  let confirm = false;
  let stats = {
    total: {count: 12, success: 11, outcomes: {tool_error: 1}, p95_ms: 48},
    by_tool: [{name: 'query_test_db', count: 9, success: 9, avg_ms: 14.2, p95_ms: 30, max_ms: 40}],
    by_actor: [{name: 'hermes', count: 12, success: 11, avg_ms: 16.0, p95_ms: 48, max_ms: 85}]
  };
  let statsOK = true;
  let seriesData = {
    from: '2026-12-22T11:00:00Z',
    to: '2026-12-22T12:00:00Z',
    step_sec: 900,
    total: {total: 12, success: 11, tool_error: 1, protocol_error: 0, disabled: 0, other: 0, p50_ms: 18, p95_ms: 48, p99_ms: 85},
    percentile_state: 'exact',
    audit_quality: 'ok',
    buckets: [
      {at: '2026-12-22T11:00:00Z', total: 5, success: 5, tool_error: 0, protocol_error: 0, disabled: 0, other: 0, p50_ms: 15, p95_ms: 30, p99_ms: 30},
      {at: '2026-12-22T11:15:00Z', total: 7, success: 6, tool_error: 1, protocol_error: 0, disabled: 0, other: 0, p50_ms: 20, p95_ms: 48, p99_ms: 85, partial: true}
    ],
    slow_calls: [
      {request_id: 'req-slow-01', tool: 'query_test_db', duration_ms: 85, started_at: '2026-12-22T11:20:00Z', outcome: 'tool_error'}
    ]
  };
  let servicesPayload = {
    services: [
      {
        service: 'psl-be-partystar',
        status_error: 'status_partial',
        log_sources: ['partystar_http'],
        processes: [
          {process: 'go.ps_http', group: 'http', state: 'RUNNING', pid: 101, detail: 'pid 101, uptime 1:02:03'},
          {process: 'go.ps_cmd.activity_only', group: 'cmd', state: 'STOPPED', expected: 'stopped'},
          {process: 'go.ps_cmd.bill_sync', group: 'cmd', state: 'UNKNOWN'}
        ]
      }
    ]
  };
  let monitorSnapshotPayload = {
    sampled_at: '2026-12-22T12:00:00Z',
    quality: 'ok',
    host: {
      sampled_at: '2026-12-22T12:00:00Z', quality: 'ok', scope: 'host',
      cpu_pct: 36.4, cores: 8, load1: 1.12, load5: 0.94, load15: 0.81, uptime_sec: 86400,
      memory_used_bytes: 6442450944, memory_total_bytes: 17179869184,
      disk_used_bytes: 53687091200, disk_total_bytes: 107374182400,
      read_bps: 20480, write_bps: 40960, rx_bps: 131072, tx_bps: 65536, tcp_established: 42
    },
    self: {
      sampled_at: '2026-12-22T12:00:00Z', quality: 'ok',
      goroutines: 28, heap_bytes: 25165824, gc_count: 14, gc_pause_p95_ms: 0.42,
      db_open: 3, db_idle: 2, db_wait_count: 0, http_qps: 2.4, inflight: 1
    },
    services: [
      {
        service: 'psl-be-partystar', sampled_at: '2026-12-22T12:00:00Z', quality: 'partial',
        processes: [
          {process: 'go.ps_http', group: 'http', state: 'RUNNING', quality: 'ok', cpu_pct: 4.5, rss_bytes: 67108864, threads: 12, fd_count: 38}
        ]
      }
    ]
  };
  let activeElement = null;
  const location = new URL(page);
  const makeNode = (tagName = 'div') => {
    const item = {
      tagName: String(tagName).toUpperCase(),
      children: [],
      attributes: {},
      dataset: {},
      classList: {
        _set: new Set(),
        add(...names) { names.forEach((n) => this._set.add(n)); item.className = [...this._set].join(' '); },
        remove(...names) { names.forEach((n) => this._set.delete(n)); item.className = [...this._set].join(' '); },
        toggle(name, force) {
          const on = force === undefined ? !this._set.has(name) : Boolean(force);
          if (on) this._set.add(name); else this._set.delete(name);
          item.className = [...this._set].join(' ');
          return on;
        },
        contains(name) { return this._set.has(name); }
      },
      className: '',
      textContent: '',
      value: '',
      hidden: false,
      disabled: false,
      checked: false,
      append(...children) {
        for (const child of children) {
          this.children.push(typeof child === 'string' ? {textContent: child, children: []} : child);
        }
      },
      replaceChildren(...children) {
        this.children = [];
        this.textContent = '';
        this.append(...children);
      },
      prepend(...children) {
        this.children.unshift(...children);
      },
      setAttribute(name, value) {
        if (String(name).toLowerCase() === 'style') {
          throw new Error('inline style attribute forbidden by CSP');
        }
        this.attributes[name] = String(value);
      },
      getAttribute(name) { return this.attributes[name] ?? null; },
      removeAttribute(name) { delete this.attributes[name]; },
      focus() { activeElement = this; },
      addEventListener() {},
      createTHead() { const h = makeNode('thead'); this.children.push(h); return h; },
      createTBody() { const b = makeNode('tbody'); this.children.push(b); return b; },
      insertRow() { const r = makeNode('tr'); this.children.push(r); return r; },
      insertCell() { const c = makeNode('td'); this.children.push(c); return c; },
      reportValidity: () => true,
      querySelectorAll: () => [],
      elements: {
        maxRows: {value: '10', valueAsNumber: 10},
        redisMaxItems: {value: '25', valueAsNumber: 25},
        apiTimeout: {value: '4', valueAsNumber: 4},
        apiMaxKB: {value: '64', valueAsNumber: 64},
        disabledTools: {replaceChildren() {}, options: [], selectedOptions: [{value: 'query_test_db'}]},
        testbotRanges: {value: 'null'},
        labEnabled: {checked: false},
        concurrency: {value: '4', valueAsNumber: 4},
        default_budget: {value: '16', valueAsNumber: 16},
        max_budget: {value: '64', valueAsNumber: 64},
        requests_per_minute: {value: '64', valueAsNumber: 64},
        idle_timeout_minutes: {value: '30', valueAsNumber: 30},
        retention_days: {value: '30', valueAsNumber: 30},
        window: {value: '24'},
        target: {value: 'source:partystar_http'},
        lines: {value: '10'},
        sources: {value: 'partystar_http'},
        from: {value: '2026-12-22T10:00'},
        to: {value: '2026-12-22T11:00'},
        level: {value: ''},
        kind: {value: ''},
        value: {value: ''},
        key: {value: ''},
        silence_for_sec: {value: '0'}
      }
    };
    return item;
  };
  const docEl = makeNode('html');
  const context = createContext({
    URL, URLSearchParams, AbortController, crypto: require('node:crypto').webcrypto, FormData: class {
      constructor(form) { this._entries = form?._entries ?? []; }
      *[Symbol.iterator]() { yield* this._entries; }
    },
    HTMLElement: Object,
    SVGElement: Object,
    localStorage: {
      getItem(k) { return storage.has(k) ? storage.get(k) : null; },
      setItem(k, v) { storage.set(k, String(v)); },
      removeItem(k) { storage.delete(k); }
    },
    location,
    document: {
      documentElement: docEl,
      hidden: false,
      fullscreenElement: null,
      get activeElement() { return activeElement; },
      getElementById(id) {
        if (!elements.has(id)) elements.set(id, Object.assign(makeNode('div'), {id}));
        return elements.get(id);
      },
      querySelector(selector) {
        if (!elements.has(selector)) elements.set(selector, makeNode('a'));
        return elements.get(selector);
      },
      querySelectorAll() { return []; },
      createElement(tag) { return makeNode(tag); },
      createElementNS(_ns, tag) { return makeNode(tag); },
      createDocumentFragment() {
        const fragment = makeNode('#fragment');
        fragment.append = function(...children) {
          for (const child of children) {
            this.children.push(typeof child === 'string' ? {textContent: child, children: []} : child);
          }
        };
        return fragment;
      },
      addEventListener() {},
      exitFullscreen: async () => {}
    },
    window: {
      addEventListener() {},
      matchMedia: () => ({matches: false, addEventListener() {}}),
      confirm(summary) {
        confirmations.push(summary);
        return confirm;
      }
    },
    setInterval: () => 1,
    clearInterval: () => {},
    setTimeout: () => 1,
    clearTimeout: () => {},
    async fetch(path, options = {}) {
      const url = new URL(path, page);
      requests.push({url, options});
      const endpoint = url.pathname.split('/api/').at(-1);
      const data = {
        session: {actor: 'fixture', role: 'admin', csrf_token: 'fixture-csrf'},
        overview: {
          runtime: {version: 'v0.5.0', revision: '034dd7d', transport: 'http', started_at: '2026-12-22T10:00:00Z', uptime_seconds: 7200},
          config: {supported: true, published: {id: 4, max_rows: 20, settings: {redis_max_items: 500, readonly_api_timeout_sec: 12, readonly_api_max_kb: 2048, disabled_tools: [], testbot_ranges: null}}},
          audit_stats: {written: 12, dropped: 0, degraded: false},
          flow_history_state: 'available',
          flow_history: []
        },
        'config/current': {
          supported: true,
          baseline_rows: 500,
          baseline_settings: {redis_max_items: 500, readonly_api_timeout_sec: 12, readonly_api_max_kb: 2048, disabled_tools: [], testbot_ranges: null},
          published: {id: 4, max_rows: 20, settings: {redis_max_items: 500, readonly_api_timeout_sec: 12, readonly_api_max_kb: 2048, disabled_tools: [], testbot_ranges: null}},
          effective: {sync: 'loaded', checked_at: '2026-12-22T12:00:00Z', snapshot: {version: 4, max_rows: 20, redis_max_items: 500, readonly_api_timeout_sec: 12, readonly_api_max_kb: 2048, disabled_tools: [], testbot_ranges: null}},
          settings: {redis_max_items: 500, readonly_api_timeout_sec: 12, readonly_api_max_kb: 2048, disabled_tools: [], testbot_ranges: null},
          disableable_tools: ['query_test_db', 'query_test_redis']
        },
        'config/versions': {
          items: [{id: 3, max_rows: 50, settings: {redis_max_items: 200, readonly_api_timeout_sec: 8, readonly_api_max_kb: 1024, disabled_tools: [], testbot_ranges: null}, created_at: '2026-12-22T09:00:00Z'}],
          next: 'next+page'
        },
        'config/audit': {items: []},
        'config/validate': {query_max_rows: 10, settings: {redis_max_items: 25, readonly_api_timeout_sec: 4, readonly_api_max_kb: 64, disabled_tools: ['query_test_db'], testbot_ranges: null}},
        'config/publish': {id: 5},
        'config/rollback': {id: 6},
        'lab/status': {available: true, state: 'enabled', settings: {default_budget: 16, max_budget: 64}},
        calls: {items: [{request_id: 'r1', tool: 'query_test_db', actor: 'hermes', started_at: '2026-12-22T11:16:00Z', duration_ms: 15, outcome: 'success', config_version: 4}]},
        'calls/stats': stats,
        'calls/series': seriesData,
        events: {items: [{id: 'boot1:1', at: '2026-12-22T11:59:00Z', kind: 'config', subject: 'v4', outcome: 'publish'}], next: 'boot1:1', gap: false},
        'services/status': servicesPayload,
        'monitor/snapshot': monitorSnapshotPayload,
        'monitor/history': {
          unit: 'percent', step_sec: 5, coverage_from: '2026-12-22T11:45:00Z', truncated: false,
          points: [{at: '2026-12-22T11:55:00Z', value: 28.5, min: 25, max: 31, samples: 1}, {at: '2026-12-22T12:00:00Z', value: 36.4, min: 34, max: 39, samples: 1}]
        },
        'logs/sources': {sources: ['partystar_http'], files: [{name: 'example.log'}]},
        'logs/search': {items: [], level_counts: {}, scanned_bytes: 20},
        'logs/tail': {files: [{file: 'partystar_http.log', lines: ['line 1']}]},
        'logs/follow': {lines: [{at: '2026-12-22T12:00:00Z', level: 'INFO', text: 'followed line'}], next: 'AAAA:1', rotated: false, truncated: false, gap: false, dropped_long_lines: 0},
        alerts: {alerts: [{key: 'probe:mysql', target: 'mysql', severity: 'warn', state: 'firing', first_seen_at: '2026-12-22T11:00:00Z', last_seen_at: '2026-12-22T12:00:00Z', detail: 'probe unhealthy: probe_error', acked_by: '', silenced_to: null}]},
        'alerts/acknowledge': {acknowledged: true, silenced: true},
        'ops/flow/services': {services: ['psl-be-room']},
        'ops/flow/plan': {output: 'DEPLOY_SERVER=frontend'},
        'ops/flow/start': {outcome: 'triggered', audit_recorded: true},
        'ops/processes/restart': {outcome: 'failed', audit_recorded: false},
        'ops/audit': {items: [], next: 'older+ops'},
        'health/modules': {modules: [{module: 'mysql', enabled: true, ok: true, mode: 'direct', duration_ms: 2}]},
        ...overrides
      };
      const status = endpoint === 'lab/runs/create' && data[endpoint]?.error ? 409 :
        (endpoint === 'calls/stats' ? statsOK : endpoint !== 'ops/processes/restart') ? 200 : 502;
      return {ok: status === 200, status, json: async () => data[endpoint] ?? {}};
    }
  });
  return {
    page, elements, requests, confirmations, storage, location, context,
    setConfirm(v) { confirm = v; },
    setStats(v, ok = true) { stats = v; statsOK = ok; },
    setServices(v) { servicesPayload = v; },
    getActive() { return activeElement; }
  };
}

for (const prefix of ['/ps-devtools/admin/', '/']) {
  test(`Test Lab preserves selection on conflict and cancels reads on departure under ${prefix}`, async () => {
    const env = buildSandbox(prefix, {
      'lab/bots': {items: [{uid: '101', alias: '角色 A'}]},
      'lab/runs/create': {error: 'bot_busy', conflict_uids: ['101']},
      'lab/profiles': [{platform: 'ios', language: 'zh_cn'}]
    });
    await runInContext(script, env.context);
    env.setConfirm(true);
    await runInContext(`(async () => {
      location.hash = "#lab";
      await showView();
      const checkbox = get('lab-bot-list').children[0].children[0].children[0];
      checkbox.checked = true;
      checkbox.onchange();
      get('lab-title').value = '版本对照';
      get('lab-budget').value = '16';
      await get('lab-create').onsubmit({preventDefault() {}});
    })()`, env.context);
    assert.match(env.elements.get('lab-status').textContent, /占用.*101/);
    assert.match(env.elements.get('lab-selection').textContent, /101/);
    const write = env.requests.find(({options}) => options.method === 'POST');
    assert.equal(write.url.pathname, prefix + 'api/lab/runs/create');
    assert.equal(write.options.headers['X-Devtools-CSRF'], 'fixture-csrf');
    assert.deepEqual(JSON.parse(write.options.body).uids, ['101']);
    await runInContext(`(async () => {
      await loadLab();
      const checkbox = get('lab-bot-list').children[0].children[0].children[0];
      if (!checkbox.checked) throw new Error('lost selection');
      location.hash = "#overview";
      await showView();
    })()`, env.context);
    assert.ok(env.requests.filter(({url}) => url.pathname.includes('/api/lab/bots')).at(-1).options.signal.aborted);
  });

  const page = new URL(`${prefix}#overview`, 'https://dev.example.invalid');
  test(`console assets stay under ${prefix}`, () => {
    const paths = [...html.matchAll(/(?:href|src)="([^"]+)"/g)].map(([, path]) => new URL(path, page).pathname);
    for (const asset of ['app.js', 'lab.js', 'style.css']) {
      assert.ok(paths.includes(prefix + asset), `missing ${prefix + asset}`);
    }
  });

  test(`console API and new T03-T05 telemetry routes stay under ${prefix}`, async () => {
    const env = buildSandbox(prefix);
    const {elements, requests, confirmations, location, context} = env;
    await runInContext(script, context);
    await runInContext(`(async () => {
      await loadOverview();
      await loadConfig();
      get('publish').elements.maxRows.valueAsNumber = 10;
      get('publish').elements.redisMaxItems.valueAsNumber = 25;
      get('publish').elements.apiTimeout.valueAsNumber = 4;
      get('publish').elements.apiMaxKB.valueAsNumber = 64;
      get('publish').elements.disabledTools.selectedOptions = [{value: 'query_test_db'}];
      get('publish').elements.testbotRanges.value = 'null';
      await get('versions-next').onclick();
      callsQuery.set('tool', 'query_test_db');
      await loadObservability();
      await get('validate').onclick();
      await get('publish').onsubmit({preventDefault() {}, currentTarget: get('publish')});
      await changeConfig('rollback', {source_version: 3});
      await loadServices();
      await loadHealth();
      await get('ops-audit-next').onclick();
      for (const target of ['source:frontend', 'file:example.log']) {
        await loadLogTail({elements: {lines: {value: '10'}}}, target);
      }
      await previewFlow({elements: {service: {value: 'psl-be-room'}, processes: {value: 'frontend, worker'}}});
      await get('flow-start').onclick({currentTarget: get('flow-start')});
      globalThis.submitRestart = () => get('restart-form').onsubmit({
        preventDefault() {},
        currentTarget: {elements: {service: {value: 'psl-be-room'}, processes: {selectedOptions: [{value: 'frontend'}]}}}
      });
      await submitRestart();
    })()`, context);

    assert.equal(requests.some(({url}) => url.pathname.endsWith('/flow/start')), false);
    assert.equal(requests.some(({url}) => url.pathname.endsWith('/processes/restart')), false);
    env.setConfirm(true);
    await runInContext(`(async () => {
      await get('flow-start').onclick({currentTarget: get('flow-start')});
      await submitRestart();
    })()`, context);

    const writes = ['config/validate', 'config/publish', 'config/rollback', 'ops/flow/start', 'ops/processes/restart'];
    const reads = [
      'session', 'overview', 'config/current', 'config/versions', 'config/audit',
      'calls', 'calls/stats', 'calls/series', 'events',
      'services/status', 'monitor/snapshot', 'monitor/history',
      'logs/sources', 'logs/tail', 'ops/flow/services', 'ops/flow/plan',
      'ops/audit', 'health/modules'
    ];
    // B-batch endpoints are exercised in their dedicated test below.
    for (const endpoint of [...reads, ...writes]) {
      assert.ok(requests.some(({url}) => url.pathname === prefix + 'api/' + endpoint), `missing ${endpoint}`);
    }
    for (const {url, options} of requests) {
      assert.equal(url.origin, page.origin);
      assert.ok(url.pathname.startsWith(prefix + 'api/'), url.pathname);
      assert.equal(options.credentials, 'same-origin');
      assert.equal(options.redirect, 'error');
      const endpoint = url.pathname.slice((prefix + 'api/').length);
      if (writes.includes(endpoint)) {
        assert.equal(options.method, 'POST');
        assert.equal(options.headers['X-Devtools-CSRF'], 'fixture-csrf');
      } else {
        assert.equal(options.method, undefined);
        assert.equal(options.headers, undefined);
      }
    }

    // Overview KPI must not display all-green when a service has partial/unknown status.
    const contents = (item) => !item ? [] : [item.textContent, ...(item.children ?? []).flatMap(contents)];
    const kpiServicesText = [
      elements.get('kpi-services-value')?.textContent,
      elements.get('kpi-services-badge')?.textContent,
      elements.get('kpi-services-sub')?.textContent
    ].join(' ');
    assert.match(kpiServicesText, /未知|不完整|异常/);
    assert.equal(elements.get('kpi-services').dataset.tone, 'warn');

    // Heatmap bucket click jumps to matching call detail window.
    await runInContext(`selectHeatmapBucket('2026-12-22T11:15:00Z', 900)`, context);
    const jumpReq = requests.at(-1);
    assert.ok(jumpReq.url.pathname.endsWith('/api/calls'));
    assert.equal(jumpReq.url.searchParams.get('from'), '2026-12-22T11:15:00.000Z');
    assert.equal(jumpReq.url.searchParams.get('to'), '2026-12-22T11:30:00.000Z');

    // Service drawer open + close restores focus to trigger and preserves active filter.
    await runInContext(`(async () => {
      const trigger = get('services-refresh');
      trigger.focus();
      get('service-filter-state').value = 'abnormal';
      await openServiceDrawer('psl-be-partystar', 'go.ps_http', trigger);
      closeServiceDrawer();
    })()`, context);
    assert.equal(elements.get('service-drawer').hidden, true);
    assert.equal(env.getActive()?.id, 'services-refresh');
    assert.equal(elements.get('service-filter-state').value, 'abnormal');

    // Existing call stats & ranking assertions preserved.
    location.hash = 'calls';
    env.setStats({total: {count: 10, success: 9}, by_tool: [{name: 'small', count: 1}, {name: '<large>', count: 9}]});
    await runInContext('showView()', context);
    assert.equal(elements.get('nav a[href="#calls"]').attributes['aria-current'], 'page');
    assert.equal(elements.get('overview').hidden, true);
    const ranking = elements.get('calls-ranking');
    assert.deepEqual(contents(ranking).filter((value) => ['<large>', 'small'].includes(value)), ['<large>', 'small']);
    env.setStats({total: {count: 0, success: 0}, by_tool: null, by_actor: null});
    elements.get('stats-filter').elements.window.value = '1';
    await runInContext('loadCallStats()', context);
    assert.match(elements.get('calls-stats-status').textContent, /暂无/);
    env.setStats({}, false);
    await runInContext('loadCallStats()', context);
    assert.match(elements.get('calls-stats-status').textContent, /加载失败/);
  });
}

test('Test Lab viewer summary and admin export require complete, consistent pages', async () => {
  const env = buildSandbox('/', {
    session: {actor: 'fixture-viewer', role: 'viewer'},
    'lab/bots': {items: [{uid: '101', alias: '角色 A'}]},
    'lab/profiles': []
  });
  await runInContext(script, env.context);
  await runInContext(`location.hash = "#lab"; showView()`, env.context);
  assert.equal(env.elements.get('lab-create').hidden, true);
  assert.equal(env.elements.get('lab-bot-list').children[0].children[0].tagName, 'SPAN');
  await runInContext(`get('lab-create').onsubmit({preventDefault() {}})`, env.context);
  assert.ok(!env.requests.some(({options}) => options.method === 'POST'));
  const result = await runInContext(`(async () => {
    const run = {run_id: 'fixture', last_seq: 2, status: 'blocked', title: 'fixture-secret'};
    const item = (seq) => ({seq, kind: 'app', outcome: 'unknown', evidence: {http_status: 200, trace_id: 'fixture-secret', raw: 'fixture-secret'}});
    return collectLabExport('fixture', async (after) => after === 0 ?
      {run, steps: [item(1)], next_seq: 1} : {run, steps: [item(2)]});
  })()`, env.context);
  assert.doesNotMatch(JSON.stringify(result), /fixture-secret/);
  assert.equal(result.steps[1].evidence.http_status, 200);
  await assert.rejects(runInContext(`collectLabExport('fixture', async () => ({
    run: {run_id: 'fixture', last_seq: 2}, steps: [{seq: 1}]
  }))`, env.context), /分页不完整/);
  const css = readFileSync(join(dir, 'style.css'), 'utf8');
  assert.match(css, /@media \(max-width: 760px\)\s*\{\s*\.lab-split\s*\{\s*grid-template-columns: minmax\(0, 1fr\)/);
  assert.match(html, /id="lab-report-title" tabindex="-1"/);
});

test('Test Lab focuses task details and confirms stop with the current sequence and in-flight count', async () => {
  const id = 'a12436ce-533c-4f5c-9fda-6b84f002b505';
  const run = {run_id: id, title: '版本对照', status: 'running', last_seq: 1, in_flight: 1};
  const env = buildSandbox('/', {
    'lab/runs': {items: [run]},
    'lab/report': {run, steps: [{seq: 1, kind: 'app', outcome: 'pending'}]},
    'lab/runs/stop': {...run, status: 'stopping'}
  });
  await runInContext(script, env.context);
  await runInContext(`(async () => {
    location.hash = "#lab";
    await get('lab-runs-tab').onclick();
    await get('lab-run-list').children[0].onclick();
    await get('lab-stop').onclick();
  })()`, env.context);
  assert.equal(env.getActive().id, 'lab-report-title');
  assert.match(env.confirmations.at(-1), /在途请求 1 个.*不会回滚/);
  assert.ok(!env.requests.some(({options}) => options.method === 'POST'));
  env.setConfirm(true);
  await runInContext(`get('lab-stop').onclick()`, env.context);
  const request = env.requests.find(({url}) => url.pathname.endsWith('/lab/runs/stop'));
  const body = JSON.parse(request.options.body);
  assert.equal(body.run_id, id);
  assert.equal(body.expected_seq, 1);
  assert.equal(body.confirm_side_effect, true);
  assert.match(body.op_id, /^[0-9a-f-]{36}$/);
});

test('T05 strict TestBot range JSON parser rejects duplicate keys, unknown fields, overlaps, and >100 numbers while preserving last valid visual state', async () => {
  const env = buildSandbox('/');
  await runInContext(script, env.context);

  const okNull = runInContext(`parseStrictRangesJSON('null')`, env.context);
  assert.equal(okNull, null);

  const okEmpty = runInContext(`parseStrictRangesJSON('[]')`, env.context);
  assert.equal(Array.isArray(okEmpty) && okEmpty.length === 0, true);

  const ok100 = runInContext(`parseStrictRangesJSON('[{"prefix":"55501000","from":0,"to":99}]')`, env.context);
  assert.equal(ok100.length, 1);
  assert.equal(ok100[0].from, 0);
  assert.equal(ok100[0].to, 99);

  for (const invalid of [
    // Duplicate key that standard JSON.parse would silently deduplicate!
    '[{"prefix":"55501000","prefix":"55502000","from":1,"to":2}]',
    // Unknown field
    '[{"prefix":"55501000","from":1,"to":2,"extra":true}]',
    // Leading zero prefix
    '[{"prefix":"05501000","from":1,"to":2}]',
    // Overlap
    '[{"prefix":"55501000","from":1,"to":5},{"prefix":"55501000","from":5,"to":8}]',
    // 101 numbers (>100 cap)
    '[{"prefix":"55501000","from":0,"to":99},{"prefix":"55502000","from":0,"to":0}]',
    // Float bound
    '[{"prefix":"55501000","from":1.5,"to":2}]',
    // Inverted range
    '[{"prefix":"55501000","from":9,"to":2}]'
  ]) {
    assert.throws(() => runInContext(`parseStrictRangesJSON(${JSON.stringify(invalid)})`, env.context), /号段/, invalid);
  }

  // Visual state preservation when invalid JSON is typed, and validation invalidation on draft edit.
  await runInContext(`(async () => {
    await loadConfig();
    setRangesState([{prefix: '55501000', from: 2, to: 4}]);
    get('publish').elements.testbotRanges.value = '{broken';
    syncRangesFromJSONInput();
  })()`, env.context);
  const preserved = runInContext(`getLastValidRangesState()`, env.context);
  assert.equal(preserved.mode, 'custom');
  assert.equal(preserved.rows.length, 1);
  assert.equal(preserved.rows[0].prefix, '55501000');
});

test('multi-service filter dropdown and process-specific log jump work for auto-discovered services', async () => {
  const env = buildSandbox('/', {
    'logs/sources': {sources: ['xs.aaa_first', 'xs.admin', 'ps.cache.profile'], files: []},
    'services/status': {
      services: [
        {
          service: 'psl-be-partystar',
          log_sources: ['go.ps_http'],
          processes: [{process: 'go.ps_http', group: 'http', state: 'RUNNING', expected: 'running', pid: 101}]
        },
        {
          service: 'oversea-server',
          log_sources: ['xs.aaa_first', 'xs.admin'],
          processes: [{process: 'xs.admin:xs.admin_00', group: 'other', state: 'RUNNING', expected: 'running', pid: 301}]
        },
        {
          service: 'ps-service',
          log_sources: ['ps.cache.profile'],
          processes: [{process: 'ps.cache.profile', group: 'cache', state: 'RUNNING', expected: 'running', pid: 401}]
        }
      ]
    }
  });
  await runInContext(script, env.context);
  await runInContext(`loadServices()`, env.context);

  const serviceSelect = env.elements.get('service-filter-service');
  assert.ok(serviceSelect, 'missing #service-filter-service select');
  assert.ok(serviceSelect.children.some((opt) => opt.value === 'oversea-server'));
  assert.ok(serviceSelect.children.some((opt) => opt.value === 'ps-service'));

  // Filter by service = ps-service and group = cache
  serviceSelect.value = 'ps-service';
  serviceSelect.onchange();
  const tableText = JSON.stringify(env.elements.get('service-status').children);
  assert.ok(tableText.includes('ps.cache.profile'));
  assert.ok(!tableText.includes('go.ps_http'));

  // Open drawer on xs.admin:xs.admin_00 and verify log jump targets source:xs.admin (not xs.aaa_first!)
  await runInContext(`openServiceDrawer('oversea-server', 'xs.admin:xs.admin_00', get('services-refresh'))`, env.context);
  await env.elements.get('drawer-jump-logs').onclick();
  assert.equal(env.elements.get('log-target').value, 'source:xs.admin');
});

test('workbench opens a change in the authorized log source and UTC range', async () => {
  const env = buildSandbox('/ps-devtools/admin/');
  await runInContext(script, env.context);
  await runInContext(`openWorkbenchLogs('psl-be-partystar', 'go.ps_http', '2026-12-22T12:00:00Z')`, env.context);
  assert.equal(env.context.location.hash, '#services');
  assert.equal(env.elements.get('workbench-logs').hidden, false);
  assert.equal(env.elements.get('workbench-processes').hidden, true);
  const form = env.elements.get('log-search-form');
  assert.equal(form.elements.sources.value, 'partystar_http');
  assert.equal(form.elements.from.value, '2026-12-22T11:45');
  assert.equal(form.elements.to.value, '2026-12-22T12:15');
  await runInContext(`submitLogSearch({preventDefault() {}, currentTarget: get('log-search-form')})`, env.context);
  const search = env.requests.find((r) => r.url.pathname.endsWith('/api/logs/search'));
  assert.deepEqual(JSON.parse(search.options.body), {sources: ['partystar_http'], from: '2026-12-22T11:45:00.000Z', to: '2026-12-22T12:15:00.000Z', level: 'ERROR', kind: '', value: ''});
  await runInContext(`openWorkbenchLogs('unmapped-service', 'unlisted-process')`, env.context);
  assert.match(env.elements.get('workbench-log-context').textContent, /未配置/);
  assert.equal(env.elements.get('log-target').value, '');
  assert.ok(!env.requests.some((r) => r.url.pathname.endsWith('/api/logs/tail')));
});

test('recent change is inside the submitted exclusive UTC window', async () => {
  const env = buildSandbox('/');
  await runInContext(script, env.context);
  await runInContext(`Date.now = () => Date.parse('2026-12-22T12:00:42.123Z');
    openWorkbenchLogs('psl-be-partystar', 'go.ps_http', '2026-12-22T12:00:42.120Z')`, env.context);
  await runInContext(`submitLogSearch({preventDefault() {}, currentTarget: get('log-search-form')})`, env.context);
  const search = env.requests.find((r) => r.url.pathname.endsWith('/api/logs/search'));
  assert.equal(JSON.parse(search.options.body).to, '2026-12-22T12:00:43.000Z');
});

test('overview abnormal shortcut clears the scope and shows processes', async () => {
  const env = buildSandbox('/');
  await runInContext(script, env.context);
  await runInContext(`openWorkbenchLogs('psl-be-partystar', 'go.ps_http')`, env.context);
  await runInContext(`get('kpi-jump-abnormal').onclick()`, env.context);
  assert.equal(env.elements.get('workbench-processes').hidden, false);
  assert.equal(env.elements.get('service-filter-service').value, 'all');
  assert.equal(env.elements.get('service-filter-state').value, 'abnormal');
});

test('overview samples probes before reading alerts and refreshes at a bounded cadence', async () => {
  const env = buildSandbox('/', {alerts: {alerts: []}, 'health/modules': {modules: [{enabled: true}]}});
  await runInContext(script, env.context);
  await runInContext(`loadOverview()`, env.context);
  const reads = () => env.requests.map((r) => r.url.pathname).filter((p) => ['/api/health/modules', '/api/alerts'].includes(p));
  assert.deepEqual(reads(), ['/api/health/modules', '/api/alerts']);
  assert.match(env.elements.get('overview-alerts').textContent, /未完成/);
  await runInContext(`nextPollAt = 0; backgroundTick()`, env.context);
  assert.equal(reads().length, 2);
  await runInContext(`const realNow = Date.now; Date.now = () => realNow() + 31000; backgroundTick()`, env.context);
  assert.deepEqual(reads(), ['/api/health/modules', '/api/alerts', '/api/health/modules', '/api/alerts']);
});

test('log follow polling, search submission, and alert acknowledge hit the new endpoints', async () => {
  const env = buildSandbox('/', {
    'logs/sources': {sources: ['partystar_http'], files: []},
    'logs/follow': {lines: [{at: '2026-12-22T12:00:00Z', level: 'INFO', text: 'line one'}], next: 'CUR1', rotated: false, truncated: false, gap: false, dropped_long_lines: 0},
    alerts: {alerts: [{key: 'probe:mysql', target: 'mysql', severity: 'warn', state: 'firing', first_seen_at: '2026-12-22T11:00:00Z', last_seen_at: '2026-12-22T12:00:00Z', detail: 'down', acked_by: '', silenced_to: null}]}
  });
  const {elements, requests} = env;
  await runInContext(script, env.context);

  // Follow: requires a source: target, polls with cursor chaining.
  const logTarget = env.context.document.getElementById('log-target');
  logTarget.value = 'source:partystar_http';
  logTarget.children = [{value: 'source:partystar_http'}];
  await runInContext(`toggleLogFollow()`, env.context);
  // toggleLogFollow already fired the first poll (no cursor). After the
  // microtask queue settles the inflight cache is cleared, so the next poll
  // really hits the endpoint and must chain next=CUR1 into the query.
  await new Promise((resolve) => setTimeout(resolve, 0));
  await runInContext(`pollLogFollow()`, env.context);
  const followCalls = requests.filter((r) => r.url.pathname.endsWith('/api/logs/follow'));
  assert.ok(followCalls.length >= 2, `expected >=2 follow calls, got ${followCalls.length}`);
  assert.equal(followCalls[0].url.searchParams.get('source'), 'partystar_http');
  assert.equal(followCalls[0].url.searchParams.get('cursor'), null);
  assert.equal(followCalls.at(-1).url.searchParams.get('cursor'), 'CUR1');
  assert.ok(JSON.stringify(elements.get('logs-output').children).includes('line one'));
  // Stop must clear the interval without more calls.
  const followCount = requests.length;
  await runInContext(`stopLogFollow()`, env.context);
  assert.equal(requests.length, followCount);

  // T07 timeline: restart/flow audit rows group per service with outcome dots.
  await runInContext(`renderChangeTimeline([
    {created_at: '2026-12-22T11:00:00Z', actor: 'alice', action: 'process_restart', service: 'psl-be-room', targets: ['room.http'], outcome: 'success'},
    {created_at: '2026-12-22T12:00:00Z', actor: 'bob', action: 'flow_start', service: 'psl-be-room', targets: ['room.http'], outcome: 'triggered'},
    {created_at: '2026-12-22T12:30:00Z', actor: 'alice', action: 'process_restart', service: 'psl-be-room', targets: ['room.rpc'], outcome: 'failed'}
  ])`, env.context);
  const timelineText = JSON.stringify(elements.get('change-timeline').children);
  assert.ok(timelineText.includes('psl-be-room') && timelineText.includes('1 项失败'), 'timeline grouping failed: ' + timelineText.slice(0, 200));
  assert.ok(timelineText.includes('room.rpc') && timelineText.includes('bob'), 'timeline rows missing actor/target');

  // Alert panel renders firing state and acknowledge posts admin body.
  await runInContext(`loadAlerts()`, env.context);
  assert.ok(JSON.stringify(elements.get('alerts-table').children).includes('触发中'));
  await elements.get('overview-alerts').children[0].onclick();
  assert.equal(elements.get('workbench-alerts').hidden, false);
  assert.match(elements.get('workbench-alert-detail').textContent, /mysql/);
  assert.equal(elements.get('alert-ack-form').elements.target.value, 'mysql');
  elements.get('alert-ack-form').elements.silence_for_sec.value = '600';
  await runInContext(`submitAlertAck({preventDefault() {}, currentTarget: get('alert-ack-form')})`, env.context);
  const ackCall = requests.filter((r) => r.url.pathname.endsWith('/api/alerts/acknowledge')).at(-1);
  assert.ok(ackCall, 'acknowledge endpoint not called');
  assert.equal(ackCall.options.method, 'POST');
  assert.deepEqual(JSON.parse(ackCall.options.body), {key: 'probe:mysql', target: 'mysql', silence_for_sec: 600});
  assert.match(elements.get('alert-ack-status').textContent, /已确认/);
});
