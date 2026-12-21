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
    const node = () => ({
      append() {}, replaceChildren() {}, setAttribute() {}, removeAttribute() {},
      elements: {maxRows: {reportValidity: () => true, valueAsNumber: 10}}
    });
    const context = createContext({
      URL, URLSearchParams, location: page,
      document: {
        getElementById(id) {
          if (!elements.has(id)) elements.set(id, node());
          return elements.get(id);
        },
        querySelector: node,
        createElement: node
      },
      window: {addEventListener() {}},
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
          'config/rollback': {id: 6}
        };
        return {ok: true, json: async () => data[endpoint] ?? {}};
      }
    });
    await runInContext(script, context);
    await runInContext(`(async () => {
      await loadConfig();
      await get('versions-next').onclick();
      callsQuery.set('tool', 'query_test_db');
      await loadCalls();
      await get('validate').onclick();
      await changeConfig('publish', {query_max_rows: 10});
      await changeConfig('rollback', {source_version: 3});
    })()`, context);
    for (const endpoint of ['session', 'overview', 'config/current', 'config/versions', 'config/audit', 'calls', 'config/validate', 'config/publish', 'config/rollback']) {
      assert.ok(requests.some(({url}) => url.pathname === prefix + 'api/' + endpoint), `missing ${endpoint}`);
    }
    for (const {url, options} of requests) {
      assert.equal(url.origin, page.origin);
      assert.ok(url.pathname.startsWith(prefix + 'api/'), url.pathname);
      assert.equal(options.credentials, 'same-origin');
      assert.equal(options.redirect, 'error');
      if (/\/config\/(validate|publish|rollback)$/.test(url.pathname)) {
        assert.equal(options.method, 'POST');
        assert.equal(options.headers['X-Devtools-CSRF'], 'fixture-csrf');
      }
    }
    assert.ok(requests.some(({url}) => url.pathname.endsWith('/versions') && url.searchParams.get('cursor') === 'next+page'));
    assert.ok(requests.some(({url}) => url.pathname.endsWith('/calls') && url.searchParams.get('tool') === 'query_test_db'));
    assert.equal(elements.get('page-error').textContent, '');
  });
}
