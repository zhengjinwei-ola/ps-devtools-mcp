// Run with: node --test scripts/test-admin-paths.cjs
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');
const test = require('node:test');
const {createContext, runInContext} = require('node:vm');

const dir = join(__dirname, '../internal/adminconsole/static');
const html = readFileSync(join(dir, 'index.html'), 'utf8');
const script = readFileSync(join(dir, 'app.js'), 'utf8');

test('sidebar keeps all five hash links with decorative icons', () => {
  const nav = html.match(/<nav\b[^>]*>([\s\S]*?)<\/nav>/)[1];
  const links = [...nav.matchAll(/<a href="#([^"]+)">([\s\S]*?)<\/a>/g)];
  assert.deepEqual(links.map(([, hash]) => hash), ['overview', 'services', 'config', 'calls', 'health']);
  for (const [, , content] of links) assert.match(content, /<svg[^>]+aria-hidden="true"/);
});

test('scrolling tables have keyboard focus and accessible names', () => {
  const regions = [...html.matchAll(/<div\b[^>]*\bclass="table-frame"[^>]*>/g)].map(([tag]) => tag);
  assert.ok(regions.length > 0);
  const labels = new Set();
  for (const region of regions) {
    assert.match(region, /\btabindex="0"/, region);
    assert.match(region, /\brole="region"/, region);
    const name = region.match(/\baria-label="([^"\s][^"]*)"/)?.[1];
    assert.ok(name && !labels.has(name), region);
    labels.add(name);
  }
});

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
    let stats = {};
    let statsOK = true;
    const location = new URL(page);
    const node = () => ({
      children: [], attributes: {},
      append(...children) { this.children.push(...children); },
      replaceChildren(...children) { this.children = children; this.textContent = ''; },
      setAttribute(name, value) { this.attributes[name] = value; },
      removeAttribute(name) { delete this.attributes[name]; },
      createTHead: () => node(), createTBody: () => node(), insertRow: () => node(), insertCell: () => node(),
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
      URL, URLSearchParams, location, HTMLElement: class {},
      document: {
        getElementById(id) {
          if (!elements.has(id)) elements.set(id, {...node(), id});
          return elements.get(id);
        },
        querySelector(selector) {
          if (!elements.has(selector)) elements.set(selector, node());
          return elements.get(selector);
        },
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
          'calls/stats': stats,
          'ops/flow/plan': {output: 'DEPLOY_SERVER=frontend'},
          'ops/flow/start': {outcome: 'triggered', audit_recorded: true},
          'ops/processes/restart': {outcome: 'failed', audit_recorded: false},
          'ops/audit': {next: 'older+ops'}
        };
        return {ok: endpoint === 'calls/stats' ? statsOK : endpoint !== 'ops/processes/restart',
          status: 502, json: async () => data[endpoint] ?? {}};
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

    location.hash = 'calls';
    stats = {total: {count: 10, success: 9}, by_tool: [
      {name: 'small', count: 1}, {name: '<large>', count: 9}
    ]};
    await runInContext('showView()', context);
    assert.equal(elements.get('nav a[href="#calls"]').attributes['aria-current'], 'page');
    assert.equal(elements.get('nav a[href="#overview"]').attributes['aria-current'], undefined);
    assert.equal(elements.get('overview').hidden, true);
    const ranking = elements.get('calls-ranking');
    const contents = (item) => [item.textContent, ...item.children.flatMap(contents)];
    assert.deepEqual(contents(ranking).filter((value) => ['<large>', 'small'].includes(value)), ['<large>', 'small']);
    assert.equal(ranking.children[0].children[0].children.at(-1).value, 9);
    const totals = elements.get('calls-totals');
    stats = {total: {count: 0, success: 0}, by_tool: null, by_actor: null};
    elements.get('stats-filter').elements.window.value = '1';
    await runInContext('loadCallStats()', context);
    const {url} = requests.at(-1);
    assert.equal(Date.parse(url.searchParams.get('to')) - Date.parse(url.searchParams.get('from')), 3600000);
    assert.ok(contents(totals).includes(0));
    assert.match(elements.get('calls-stats-status').textContent, /暂无/);
    statsOK = false;
    await runInContext('loadCallStats()', context);
    assert.match(elements.get('calls-stats-status').textContent, /加载失败/);
    assert.equal(totals.children.length, 0);
    assert.equal(ranking.children.length, 0);
  });
}
