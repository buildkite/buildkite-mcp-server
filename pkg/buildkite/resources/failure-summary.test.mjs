// Tests for failure-summary.html. Run them with `make test-widget`.
// The page runs against a minimal fake DOM, so these tests cover its text
// handling and host messages, not its layout.
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {test} from 'node:test';

const html = readFileSync(new URL('./failure-summary.html', import.meta.url), 'utf8');
const script = html.slice(html.indexOf('<script>') + '<script>'.length, html.indexOf('</script>'));
const decoded = {'&lt;':'<', '&gt;':'>', '&amp;':'&', '&quot;':'"', '&#39;':"'"};

class FakeNode {
  children = [];
  parent = null;
  text = '';
  dataset = {};
  attributes = {};
  style = {setProperty() {}, removeProperty() {}};
  constructor(tag) { this.tag = tag; }
  get tagName() { return this.tag.toUpperCase(); }
  get lastElementChild() { return this.children.at(-1) ?? null; }
  get textContent() {
    const separator = this.tag === 'tr' ? '\t' : ['p','li','h3','summary','td','th'].includes(this.tag) ? '' : '\n';
    return this.text + this.children.map(child => child.textContent).join(separator);
  }
  set textContent(value) { this.children.forEach(child => { child.parent = null; }); this.text = String(value); this.children = []; }
  // The page uses innerHTML only to decode one entity in a textarea.
  set innerHTML(entity) { this.value = decoded[entity] ?? entity; }
  append(...nodes) {
    for (const node of nodes) {
      node.remove();
      node.parent = this;
      this.children.push(node);
    }
  }
  prepend(node) {
    node.remove();
    node.parent = this;
    this.children = [node, ...this.children];
  }
  remove() {
    if (!this.parent) return;
    this.parent.children = this.parent.children.filter(child => child !== this);
    this.parent = null;
  }
  replaceChildren() { this.textContent = ''; }
  setAttribute(name, value) { this.attributes[name] = value; }
  find(tag, text) {
    for (const child of this.children) {
      if (child.tag === tag && child.textContent === text) return child;
      const match = child.find(tag, text);
      if (match) return match;
    }
  }
}

const settle = () => new Promise(resolve => setImmediate(resolve));

function load() {
  const main = new FakeNode('main'), root = new FakeNode('html'), sent = [];
  const parent = {postMessage: message => sent.push(message)};
  let listener;
  const page = new Function('document', 'parent', 'window', 'matchMedia', 'ResizeObserver',
    `${script}\nreturn {clean, annotationSource, annotationBody};`)(
    {querySelector: () => main, createElement: tag => new FakeNode(tag), documentElement: root, body: new FakeNode('body')},
    parent,
    {addEventListener: (_, handler) => { listener = handler; }},
    () => ({matches: false}),
    class { observe() {} },
  );
  const receive = async message => {
    listener({source: parent, data: {jsonrpc: '2.0', ...message}});
    await settle();
  };
  const toolCalls = () => sent.filter(message => message.method === 'tools/call');
  return {...page, main, root, sent, receive, toolCalls};
}

const toolResult = (summary, capabilities = {}) => ({
  content: [{type: 'text', text: JSON.stringify(summary)}], _meta: {ui_capabilities: capabilities},
});
const summary = (jobs = [], extra = {}) => ({build: {number: 7, state: 'failed'}, jobs, ...extra});
const notice = {content: [{type: 'text', text: 'Result too large. Saved to a file.'}]};

async function open(result, {host = {serverTools: {}}, input = {}, context = {}} = {}) {
  const page = load();
  await page.receive({id: page.sent[0].id, result: {hostCapabilities: host, hostContext: context}});
  const args = {org_slug: 'org', pipeline_slug: 'pipeline', build_number: '7', ...input};
  await page.receive({method: 'ui/notifications/tool-input', params: {arguments: args}});
  await page.receive({method: 'ui/notifications/tool-result', params: result});
  return page;
}

const {clean, annotationSource, annotationBody} = load();

function annotationText(body, body_truncated = false) {
  const article = new FakeNode('article');
  annotationBody(article, {body, body_truncated});
  return article.textContent;
}

test('plain text', async t => {
  const cases = {
    'keeps text in angle brackets': ['assert <app.User object at 0x10> == None', 'assert <app.User object at 0x10> == None'],
    'removes terminal colors': ['\x1b[31mred\x1b[0m', 'red'],
    'keeps text after an unfinished control string': ['\x1b]0;title\nexpected: foo', '0;title\nexpected: foo'],
    'drops only the stray characters of a mis-encoded quote': ['Expected â\u0080\u009dfoo\nrest', 'Expected âfoo\nrest'],
    'shows carriage returns as line breaks': ['10%\r100%\r\nerror', '10%\n100%\nerror'],
  };
  for (const [name, [input, want]] of Object.entries(cases)) {
    await t.test(name, () => assert.equal(clean(input), want));
  }
});

test('annotation text', async t => {
  const cases = {
    'decodes entities in HTML': ['<pre><code>got &lt;nil&gt; &amp;&amp; &quot;x&quot;</code></pre>', 'got <nil> && "x"'],
    'removes a tag that spans lines': ['<a\n  href="https://example.com">Report</a>', 'Report'],
    'keeps autolinks': ['See <https://example.com/report> or <me@example.com>', 'See https://example.com/report or me@example.com'],
    'keeps text that is not an HTML tag': ['got: <nil>, want Vec<String> #<User id: 1>', 'got: <nil>, want Vec<String> #<User id: 1>'],
    'keeps code spans': ['`&lt;b> <b>` and <b>bold</b>', '&lt;b> <b> and bold'],
    'keeps code spans that cross lines': ['`a\n<b> c`', 'a\n<b> c'],
    'keeps fenced code': ['```\n<b>&lt;\n```', '<b>&lt;'],
    'keeps fenced code in a list': ['- ```\n  <b>\n  ```\nafter <b>x</b>', '  <b>\nafter x'],
    'ends a quoted fence with the quote': ['> ```\n> <b>\nout <b>x</b>', '> <b>\nout x'],
    'treats backticks in an HTML block as text': ["<pre>undefined method `foo'\n<b>undefined method `bar'</b></pre>", "undefined method `foo'\nundefined method `bar'"],
    'separates table cells and rows': ['<tr><td>a_spec.rb</td><td>failed</td></tr><tr><td>b_spec.rb</td></tr>', 'a_spec.rb\tfailed\nb_spec.rb'],
    'keeps the cells of a row on one line': ['<table>\n  <tr>\n    <th>Test</th>\n    <th>\n      Result\n    </th>\n  </tr>\n  <tr>\n    <td><p>a_spec.rb</p></td>\n    <td>failed &amp; slow</td>\n  </tr>\n</table>\nEnd', 'Test\tResult\na_spec.rb\tfailed & slow\nEnd'],
    'drops heading and list markers inside table cells': ['<table><tr><td><h3>Suite</h3></td><td><ul><li>Failure</li></ul></td></tr></table>', 'Suite\tFailure'],
    'drops heading and list markers inside pre blocks': ['<pre>first<li>second</li><h3>third</h3></pre>', 'first\nsecond\nthird\n'],
    'keeps the place of an empty cell': ['<tr><td>a</td><td></td><td>c</td></tr>', 'a\t\tc'],
    'separates list items and lines': ['one<br>two<li>x</li><li>y</li>', 'one\ntwo\nx\ny'],
    'removes a closed comment': ['a <!-- x\n<b> --> b', 'a  b'],
    'keeps text after an unclosed comment': ['bad <!-- token\n\n> Failed: a_spec.rb', 'bad <!-- token\n\n> Failed: a_spec.rb'],
    'keeps Markdown structure': ['# Title\n\ntext\n\n- a\n- b', 'Title\ntext\n\na\nb'],
  };
  for (const [name, [input, want]] of Object.entries(cases)) {
    await t.test(name, () => assert.equal(annotationText(input), want));
  }
});

test('repeated malformed text stays fast', {timeout: 20_000}, () => {
  for (const text of ['<a', '<a b="', '<', '</', '<!--', '<!-- a --', '`', '`` ` ', '``` ', '<a@', '<td>', '<td>\n ', '<tr><td>a', '&', '\r', ' ', '> ', '\x1b]', '\x1bP', '\x9d']) {
    annotationSource(text.repeat(50_000));
    annotationSource(text.repeat(50_000) + '…', true);
  }
});

test('annotations format the summary and keep the report inside the disclosure', async () => {
  const {main} = await open(toolResult(summary([], {annotations: [
    {style:'warning', context:'scan', body:`<h2>Scan</h2><div>High</div><div>6</div><div>+ 8 ignored</div><div>Low</div><div>3</div>
      <details open><summary>Findings</summary><table><tr><th>Package</th><th>Score</th></tr>
      <tr><td>example</td><td>8.2</td></tr></table></details>End`},
    {style:'error', context:'lint', body:'### :prettier: Formatting\n\n- `src/main.ts`\n- `:warning:`\n\nRun `yarn format`.'},
  ]})));
  assert.ok(main.find('span', '⚠ Warning'));
  assert.ok(main.find('h3', 'Scan'));
  assert.ok(main.find('strong', '6'));
  assert.ok(main.find('small', '+ 8 ignored'));
  const report = main.find('details', 'Findings\nPackage\tScore\nexample\t8.2');
  assert.ok(report.find('summary', 'Findings'));
  assert.ok(report.find('th', 'Score'));
  assert.ok(report.find('td', '8.2'));
  assert.ok(main.find('p', 'End'));
  assert.ok(main.find('span', '⊗ Error'));
  assert.ok(main.find('h3', '🎨 Formatting'));
  assert.ok(main.find('ul', 'src/main.ts\n:warning:'));
  assert.ok(main.find('code', 'yarn format'));
});

test('closing a nested disclosure restores the enclosing report', async () => {
  const report = '<details><summary>Report</summary><details><summary>Trace</summary>Failure</details>Next steps</details>';
  for (const body of [report + 'Outside', `<table><tr><td>${report}Outside</td></tr></table>`]) {
    const {main} = await open(toolResult(summary([], {annotations:[{style:'error', body}]})));
    const outer = main.find('details', 'Report\nTrace\nFailure\nNext steps');
    assert.ok(outer?.find('details', 'Trace\nFailure'));
    assert.ok(outer.find('p', 'Next steps'));
    assert.ok(main.textContent.endsWith('Outside'));
  }
});

test('definition lists keep counts and nested table disclosures separate', async () => {
  const body = `<dl><dt>High</dt><dd><h1>7</h1><em>+ 2 ignored</em></dd>
    <dt>Low</dt><dd><h1>12</h1></dd></dl>
    <details><summary>Report</summary><table><tr>
    <td><details><summary><a href="https://example.org">A</a></summary><div>First finding</div></details></td>
    <td>7</td></tr><tr><td><details><summary>B</summary><div>Second…`;
  const {main} = await open(toolResult(summary([], {annotations:[{style:'error', body, body_truncated:true}]})));
  assert.ok(main.find('strong', '7'));
  assert.ok(main.find('small', '+ 2 ignored'));
  assert.ok(main.find('strong', '12'));
  const report = main.find('details', 'Report\nA\nFirst finding\t7\nB\nSecond…');
  assert.ok(report.find('td', 'A\nFirst finding').find('details', 'A\nFirst finding').find('summary', 'A'));
  assert.ok(report.find('details', 'B\nSecond…'));
});

test('a trace inside a table disclosure keeps its lines and indentation', async () => {
  const body = '<table><tr><td><details><summary>Trace</summary><pre>first\n  second</pre></details></td></tr></table>';
  const {main} = await open(toolResult(summary([], {annotations:[{style:'error', body}]})));
  assert.ok(main.find('details', 'Trace\nfirst\n  second').find('pre', 'first\n  second'));
});

test('Markdown renders bold text and rule labels without activating annotation URLs', async () => {
  const body = '**Call sites**\n\n| Rule | Message |\n| --- | --- |\n| [`rule/name`](https://example.org/rule) | `**literal**` |\n| [`other/ru…';
  const {main} = await open(toolResult(summary([], {annotations:[{style:'warning', body, body_truncated:true}]})), {host:{openLinks:{}}});
  assert.ok(main.find('strong', 'Call sites'));
  assert.ok(main.find('td', 'rule/name').find('code', 'rule/name'));
  assert.ok(main.find('code', 'other/ru…'));
  assert.ok(main.find('code', '**literal**'));
  assert.equal(main.find('a', 'rule/name'), undefined);
  assert.equal(main.find('button', 'rule/name ↗'), undefined);
});

test('list formatting preserves diff signs and the first step number', async () => {
  const body = 'Expected vs actual:\n- expected\n+ actual\n\n3. Run migrations\n4. Retry deploy';
  const {main} = await open(toolResult(summary([], {annotations:[{style:'error', body}]})));
  assert.ok(main.textContent.includes('- expected\n+ actual'));
  assert.equal(main.find('ol', 'Run migrations\nRetry deploy').start, 3);
});

test('Markdown tables preserve code and do not consume the following paragraph', async () => {
  const body = '| Command | Status |\n| --- | ---: |\n| `a | b` | failed |\n\nCheck the log.';
  const {main} = await open(toolResult(summary([], {annotations:[{style:'error', body}]})));
  const table = main.find('table', 'Command\tStatus\na | b\tfailed');
  assert.ok(table.find('code', 'a | b'));
  assert.ok(main.find('p', 'Check the log.'));
});

test('annotation markup cannot add links, images or handlers', async () => {
  const body = '<h1 onclick="bad()">Report</h1><img src="https://example.org"><a href="https://example.org">Read</a> &lt;img&gt;';
  const {main} = await open(toolResult(summary([], {annotations:[{style:'error', body}]})));
  assert.equal(main.find('h3', 'Report').onclick, undefined);
  assert.ok(main.find('p', 'Read <img>'));
  assert.equal(main.find('img', ''), undefined);
  assert.equal(main.find('a', 'Read'), undefined);
});

test('job cards explain the failure', async () => {
  const {main} = await open(toolResult(summary([
    {id: 'a', name: 'running', state: 'running', exit_status: null, promised_exit_status: 1},
    {id: 'b', name: 'stopped', state: 'failed', exit_status: -1, signal_reason: 'agent_stop', error_record: {app: 'terraform', message: 'bad <plan>'}},
  ])));
  for (const text of ['Will fail with exit 1', 'Exit -1', 'Signal reason: agent stop', 'terraform: bad <plan>']) {
    assert.ok(main.textContent.includes(text), `missing ${text}`);
  }
});

test('step labels show local emoji and keep unknown shortcodes', async () => {
  const {main} = await open(toolResult(summary([
    {name: ':pipeline::merged-pr: Deploy :memo: :my-tool:', state: 'failed', log_error: ':memo: error'},
    {name: ':github: Check', state: 'failed', soft_failed: true},
    {name: ':rocket: Publish :constructor:', state: 'waiting_failed'},
  ])));
  const images = main.children.flatMap(function collect(node) {
    return node.tag === 'img' ? [node] : node.children.flatMap(collect);
  });
  assert.deepEqual(images.map(image => image.alt), [':pipeline:', ':merged-pr:', ':github:']);
  for (const image of images) assert.match(image.src, /^data:image\//);
  assert.ok(main.textContent.includes('Deploy 📝 :my-tool:'));
  assert.ok(main.textContent.includes('🚀 Publish :constructor: · waiting failed'));
  assert.ok(main.textContent.includes(':memo: error'));
});

test('jobs are grouped by effect', async () => {
  const {main} = await open(toolResult(summary([
    {id: 'a', name: 'blocking', state: 'failed'},
    {id: 'b', name: 'soft', state: 'failed', soft_failed: true},
    {id: 'c', name: 'never', state: 'waiting_failed'},
  ])));
  for (const text of ['Problem jobs (1)', 'Soft-failed (1)', 'Never ran (1)']) {
    assert.ok(main.textContent.includes(text), `missing ${text}`);
  }
});

test('configuration skips do not count toward the job bar or never-ran group', async () => {
  const build = {number: 7, state: 'failed', job_state_counts: {total: 12, states: {failed: 1, waiting_failed: 1, broken: 10}}};
  const {main} = await open(toolResult(summary([
    {id: 'a', name: 'tests', state: 'failed'},
    {id: 'b', name: 'publish', state: 'waiting_failed'},
    {id: 'c', name: 'deploy', state: 'broken', broken_reason: 'branch_mismatch'},
  ], {build})));
  assert.ok(main.find('strong', '2 jobs'));
  assert.ok(main.find('summary', 'Never ran (1)'));
  assert.doesNotMatch(main.textContent, /broken|deploy|branch_mismatch/);
});

test('a shortened annotation keeps its text and shows a note', async () => {
  const note = 'This annotation is shortened. Open the build to see all of it.';
  const build = {number: 7, state: 'failed', web_url: 'https://example.com/build'};
  const show = annotation => open(toolResult(summary([], {build, annotations: [{context: 'lint', ...annotation}]})), {host: {openLinks: {}}});

  const {main} = await show({body: '<p>first failure</p>\n<a hre…', body_truncated: true});
  assert.ok(main.find('p', 'first failure\n…'));
  assert.ok(main.find('p', note));
  assert.ok(main.find('article', `lint\nfirst failure\n…\n${note}\nOpen build ↗`));

  const code = await show({body: '```\n#<User id: 1\n  name: …', body_truncated: true});
  assert.ok(code.main.find('pre', '#<User id: 1\n  name: …'));

  const complete = await show({body: 'first failure'});
  assert.ok(complete.main.find('p', 'first failure'));
  assert.equal(complete.main.find('p', note), undefined);
});

test('a shortened annotation loses only an incomplete HTML tag', async t => {
  const cases = {
    'in a fenced code block': ['Failed:\n```\n#<User id: 1\n  name: …', 'Failed:\n#<User id: 1\n  name: …'],
    'with an HTML tag in a fenced code block': ['```\n<a hre…', '<a hre…'],
    'in an unclosed code span': ['got `#<User id: 1…', 'got `#<User id: 1…'],
    'in plain text': ['got #<User id: 1…', 'got #<User id: 1…'],
    'in a non-HTML tag name': ['got #<User…', 'got #<User…'],
    'in a plain less-than sign': ['1 <…', '1 <…'],
    'in an HTML tag': ['<p>failed</p> see <a href="https://example.com/re…', 'failed\n see …'],
    'in a partial HTML tag name': ['<p>failed</p> see <summ…', 'failed\n see …'],
    'in a closing HTML tag': ['<b>failed</b…', 'failed…'],
    'in a partial closing HTML tag name': ['<details><summary>A</summary><p>failed</det…', 'A\nfailed…'],
    'right after a closing tag slash': ['<b>failed</…', 'failed…'],
    'right after an opening tag angle bracket': ['<p>failed</p>\n<…', 'failed\n…'],
    'after complete text': ['1 < 2 failed…', '1 < 2 failed…'],
  };
  for (const [name, [input, want]] of Object.entries(cases)) {
    await t.test(name, () => assert.equal(annotationText(input, true), want));
  }
});

test('a shortened annotation drops trailing empty shells', async t => {
  const renderAnnotation = async (body, body_truncated = true) => {
    const build = {number: 7, state: 'failed', web_url: 'https://example.com/build'};
    const {main} = await open(toolResult(summary([], {build, annotations: [{style: 'error', context: 'lint', body, body_truncated}]})), {host: {openLinks: {}}});
    return main;
  };

  await t.test('removes an empty disclosure cut inside summary', async () => {
    const main = await renderAnnotation('<details><summary>Step 1</summary><p>Failed</p></details>\n<details>\n<summ…');
    assert.ok(main.find('details', 'Step 1\nFailed'));
    assert.equal(main.find('details', '…'), undefined);
    assert.ok(!main.textContent.includes('<summ'));
  });

  await t.test('removes a nested empty disclosure while keeping its parent', async () => {
    const main = await renderAnnotation('<details><summary>Report</summary><p>First failure</p><details><summ…');
    const report = main.find('details', 'Report\nFirst failure');
    assert.ok(report);
    assert.equal(report.find('details', '…'), undefined);
  });

  await t.test('removes a trailing disclosure whose body was cut off', async () => {
    const main = await renderAnnotation('<p>Summary</p><details><summary>Next failure</summary><pre><cod…');
    assert.ok(main.find('p', 'Summary'));
    assert.equal(main.find('details', 'Next failure'), undefined);
  });

  await t.test('keeps the summary text when a sole disclosure loses its body', async () => {
    const main = await renderAnnotation('<details><summary>50 errors in <code>app/</code></summary><pre…');
    assert.equal(main.find('details', '50 errors in app/'), undefined);
    assert.ok(main.find('p', '50 errors in app/').find('code', 'app/'));
  });

  await t.test('removes an empty code block from HTML pre or a cut fence', async () => {
    for (const body of ['<p>Error</p>\n<pre><cod…', '<p>Error</p>\n```ruby…', '<p>Error</p>\n```ruby\n…']) {
      const main = await renderAnnotation(body);
      assert.ok(main.find('p', 'Error'));
      assert.equal(main.find('pre', '…'), undefined);
      assert.equal(main.find('pre', ''), undefined);
    }
  });

  await t.test('removes an empty trailing heading or list item', async () => {
    const heading = await renderAnnotation('<p>Done</p><h2><a hre…');
    assert.ok(heading.find('p', 'Done'));
    assert.equal(heading.find('h3', '…'), undefined);

    const emptyTags = await renderAnnotation('<h2></h2><ul><li></li><li>Real</li></ul>', false);
    assert.equal(emptyTags.find('p', '###'), undefined);
    assert.equal(emptyTags.find('p', '-'), undefined);
    assert.ok(emptyTags.find('ul', 'Real'));

    const partialList = await renderAnnotation('<ul><li>First</li><li><a hre…');
    assert.ok(partialList.find('ul', 'First'));
    assert.equal(partialList.find('li', '…'), undefined);

    const emptyList = await renderAnnotation('<p>Intro</p><ul><li>…');
    assert.ok(emptyList.find('p', 'Intro'));
    assert.equal(emptyList.find('ul', '…'), undefined);
  });

  await t.test('removes empty trailing table rows and header-only tables', async () => {
    const emptyRow = await renderAnnotation('<table><tr><th>File</th></tr><tr><td>a.rb</td></tr><tr><td><details><summ…');
    assert.ok(emptyRow.find('table', 'File\na.rb'));

    const partialCell = await renderAnnotation('<table><tr><td>a.rb</td><td><details><summ…');
    const row = partialCell.find('tr', 'a.rb\t');
    assert.ok(row);
    assert.equal(row.find('details', '…'), undefined);

    const headerOnlyHTML = await renderAnnotation('<p>Report</p><table><thead><tr><th>File</th></tr></thead><tbody><tr><td><a hre…');
    assert.ok(headerOnlyHTML.find('p', 'Report'));
    assert.equal(headerOnlyHTML.find('table', 'File'), undefined);

    const headerOnlyMD = await renderAnnotation('Report\n\n| File | Error |\n| --- | --- |\n| …');
    assert.ok(headerOnlyMD.find('p', 'Report\n'));
    assert.ok(!headerOnlyMD.textContent.includes('File'));
  });
});

test('retry needs confirmation', async () => {
  const page = await open(toolResult(summary([{id: 'job-1', name: 'spec', state: 'failed'}]), {retry_job: true}));
  page.main.find('button', 'Retry job').onclick();
  assert.equal(page.toolCalls().length, 0);
  page.main.find('button', 'Confirm retry').onclick();
  const [call] = page.toolCalls();
  assert.equal(call.params.name, 'retry_job');
  assert.deepEqual(call.params.arguments, {org_slug: 'org', pipeline_slug: 'pipeline', build_number: '7', job_id: 'job-1'});
});

test('retry is hidden when the server does not offer it', async () => {
  const {main} = await open(toolResult(summary([{id: 'job-1', name: 'spec', state: 'failed'}])));
  assert.equal(main.find('button', 'Retry job'), undefined);
});

test('the color scheme follows the host theme', async () => {
  const {root} = await open(toolResult(summary()), {context: {theme: 'dark'}});
  assert.equal(root.dataset.theme, 'dark');
  assert.equal(root.style.colorScheme, 'dark');
});

test('a result that the host omits', async t => {
  const limits = page => page.toolCalls().map(call => call.params.arguments.content_limit_bytes);
  const reply = (page, response) => page.receive({id: page.toolCalls().at(-1).id, ...response});
  const good = {result: toolResult(summary())};

  await t.test('is not requested again when it is complete', async () => {
    const page = await open(good.result);
    assert.deepEqual(limits(page), []);
    assert.ok(page.main.textContent.includes('#7'));
  });
  await t.test('is requested again with the original arguments', async () => {
    const page = await open(notice, {input: {max_jobs: 5}});
    assert.equal(page.toolCalls()[0].params.arguments.max_jobs, 5);
    await reply(page, good);
    assert.deepEqual(limits(page), [65536]);
    assert.ok(page.main.textContent.includes('#7'));
  });
  for (const [name, response] of Object.entries({omitted: {result: notice}, rejected: {error: {message: 'Too large'}}})) {
    await t.test(`is requested with a smaller limit when the first request is ${name}`, async () => {
      const page = await open(notice);
      await reply(page, response);
      await reply(page, good);
      assert.deepEqual(limits(page), [65536, 20000]);
      assert.ok(page.main.textContent.includes('#7'));
    });
  }
  await t.test('keeps a smaller limit from the original call', async () => {
    assert.deepEqual(limits(await open(notice, {input: {content_limit_bytes: 9000}})), [9000]);
  });
  await t.test('shows the reason when all requests fail', async () => {
    const page = await open(notice);
    await reply(page, {error: {message: 'Too large'}});
    await reply(page, {error: {message: 'Denied'}});
    assert.equal(page.main.textContent, 'Could not read the build summary. Denied');
  });
  await t.test('shows a reason when the host cannot call tools', async () => {
    const page = await open(notice, {host: {}});
    assert.deepEqual(limits(page), []);
    assert.match(page.main.textContent, /^Could not read the build summary\./);
  });
});

test('a tool error is shown without another request', async () => {
  const page = await open({isError: true, content: [{type: 'text', text: 'Not found'}]});
  assert.equal(page.main.textContent, 'Not found');
  assert.equal(page.toolCalls().length, 0);
});
