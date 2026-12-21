// Run with: node --test scripts/test-admin-paths.cjs
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');
const test = require('node:test');
const {createContext, runInContext} = require('node:vm');

const dir = join(__dirname, '../internal/adminconsole/static');
const html = readFileSync(join(dir, 'index.html'), 'utf8');
const script = readFileSync(join(dir, 'app.js'), 'utf8');

for (const prefix of ['/ps-devtools/admin/', '/']) {
  const page = new URL(`${prefix}#overview`, 'https://dev.example.invalid');
  test(`console assets stay under ${prefix}`, () => {
    const paths = [...html.matchAll(/(?:href|src)="([^"]+)"/g)].map(([, path]) => new URL(path, page).pathname);
    for (const asset of ['app.js', 'style.css']) {
      assert.ok(paths.includes(prefix + asset), `missing ${prefix + asset}`);
    }
  });

  test(`console API stays under ${prefix}`, async () => {
    const elements = new Map();
    const requests = [];
    const confirmations = [];
    let confirm = false;
    const node = () => ({
      append() {}, replaceChildren() {}, setAttribute() {}, removeAttribute() {},
      reportValidity: () => true,
      elements: {
        maxRows: {valueAsNumber: 10},
        redisMaxItems: {valueAsNumber: 25},
        apiTimeout: {valueAsNumber: 4},
        apiMaxKB: {valueAsNumber: 64},
        disabledTools: {replaceChildren() {}, selectedOptions: [{value: 'query_test_db'}]},
        testbotRanges: {},
        window: {value: '24'}
      }
    });
    const context = createContext({
      URL, URLSearchParams, location: page,
      document: {
        getElementById(id) {
          if (!elements.has(id)) elements.set(id, {...node(), id});
          return elements.get(id);
        },
        querySelector: node,
        createElement: node
      },
      window: {
        addEventListener() {},
        confirm(summary) {
          confirmations.push(summary);
          return confirm;
        }
      },
      async fetch(path, options) {
        const url = new URL(path, page);
        requests.push({url, options});
        const endpoint = url.pathname.split('/api/').at(-1);
        const data = {
          session: {actor: 'fixture', role: 'admin', csrf_token: 'fixture-csrf'},
          overview: {config: {}},
          'config/current': {supported: true, published: {id: 4, max_rows: 20}},
          'config/versions': {next: 'next+page'},
          'config/publish': {id: 5},
          'config/rollback': {id: 6},
          'ops/flow/plan': {output: 'DEPLOY_SERVER=frontend'},
          'ops/flow/start': {outcome: 'triggered', audit_recorded: true},
          'ops/processes/restart': {outcome: 'failed', audit_recorded: false},
          'ops/audit': {next: 'older+ops'}
        };
        return {ok: endpoint !== 'ops/processes/restart', status: 502, json: async () => data[endpoint] ?? {}};
      }
    });
    await runInContext(script, context);
    await runInContext(`(async () => {
      await loadConfig();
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
        await loadLogTail({elements: {target: {value: target}, lines: {value: '10'}}});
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
    confirm = true;
    await runInContext(`(async () => {
      await get('flow-start').onclick({currentTarget: get('flow-start')});
      await submitRestart();
    })()`, context);
    const writes = ['config/validate', 'config/publish', 'config/rollback', 'ops/flow/start', 'ops/processes/restart'];
    const reads = ['session', 'overview', 'config/current', 'config/versions', 'config/audit', 'calls',
      'calls/stats', 'services/status', 'logs/sources', 'logs/tail', 'ops/flow/services', 'ops/flow/plan',
      'ops/audit', 'health/modules'];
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
    assert.ok(requests.some(({url}) => url.pathname.endsWith('/versions') && url.searchParams.get('cursor') === 'next+page'));
    assert.ok(requests.some(({url}) => url.pathname.endsWith('/calls') && url.searchParams.get('tool') === 'query_test_db'));
    assert.ok(requests.some(({url}) => url.pathname.endsWith('/ops/audit') && url.searchParams.get('cursor') === 'older+ops'));
    assert.ok(requests.some(({url}) => url.pathname.endsWith('/flow/plan') && url.searchParams.get('processes') === 'frontend,worker'));
    assert.deepEqual(requests.filter(({url}) => url.pathname.endsWith('/logs/tail')).map(({url}) =>
      Object.fromEntries(url.searchParams)), [{source: 'frontend', lines: '10'}, {file: 'example.log', lines: '10'}]);
    assert.deepEqual(JSON.parse(requests.find(({url}) => url.pathname.endsWith('/flow/start')).options.body),
      {service: 'psl-be-room', processes: ['frontend', 'worker']});
    assert.deepEqual(JSON.parse(requests.find(({url}) => url.pathname.endsWith('/config/publish')).options.body).settings,
      {redis_max_items: 25, readonly_api_timeout_sec: 4, readonly_api_max_kb: 64, disabled_tools: ['query_test_db'], testbot_ranges: null});
    assert.equal(confirmations.length, 4);
    assert.match(confirmations[0], /psl-be-room.*DEPLOY_SERVER=frontend/s);
    assert.match(confirmations[3], /psl-be-room.*frontend/s);
    assert.equal(elements.get('restart-status').textContent, '执行失败。 运维审计未记录。');
    assert.equal(elements.get('page-error').textContent, '');
  });
}
