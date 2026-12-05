// Browser QA with synthetic API responses. UI_REVIEW_PRODUCTION=1 serves the built template.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE ||
  (process.env.CODEX_PRIMARY_RUNTIME_NODE_MODULES ? process.env.CODEX_PRIMARY_RUNTIME_NODE_MODULES + '/playwright' : 'playwright'));
const { spawn } = require('node:child_process');
const output = process.env.SCREENSHOT_DIR || '/tmp/lajdnsma-ui-review';
const url = process.env.UI_REVIEW_URL || 'http://127.0.0.1:5199';
const fixture = {
  key_count: 3, model_count: 3, last_24h_calls: 18426, hourly_calls: 842, minute_calls: 23,
  last_24h_tokens: 2840000, hourly_tokens: 126400, minute_tokens: 4200,
  max_requests_per_minute: 60, concurrent_requests: 3, max_concurrent_requests: 8,
  max_retry_num: 3, max_empty_responses: 3, max_requests_per_day_per_ip: 1000,
  enable_thinking: true, max_thinking: true, fake_streaming: false,
  current_time: '2026-10-26 12:30',
  available_models: ['gemini-2.5-flash', 'gemini-2.5-pro', 'gemini-2.5-flash-search'],
  api_key_stats: Array.from({length: 3}, (_, i) => ({ api_key: `key#demo-${i+1}`, calls_24h: 1400-i*210, total_tokens: 240000-i*20000, usage_percent: 28-i*7, limit: 5000,
    model_stats: { 'gemini-2.5-flash': { calls: 1400-i*210, tokens: 240000 } } })),
  calls_time_series: Array.from({length: 18}, (_, i) => ({ time: `${String(10+Math.floor(i/6)).padStart(2,'0')}:${String(i%6*10).padStart(2,'0')}`, value: 22 + (i*17 % 65) })),
  tokens_time_series: Array.from({length: 18}, (_, i) => ({ time: `${String(10+Math.floor(i/6)).padStart(2,'0')}:${String(i%6*10).padStart(2,'0')}`, value: 1000 + (i*151 % 1800) })),
  logs: [{ timestamp: '12:30:04', level: 'INFO', message: '请求完成', model: 'gemini-2.5-flash', status_code: 200 }, { timestamp: '12:30:02', level: 'INFO', message: '模型列表已更新' }],
};
fixture.monitor = {
  instance_id: 'qa-process', cursor: 1, scope: '当前进程', active_count: 3,
  waiting_count: 1, streaming_count: 1, retrying_count: 1, upstream_active: 4, coalesced_count: 0,
  period_started_at: '2026-10-26T00:00:00Z', counts: {received: 42, '成功': 36, '失败': 2, '中断': 1}, tokens: {total_tokens: 24000}, history_capacity: 300,
  time_series: Array.from({length: 31}, (_, i) => ({timestamp: Date.now() - (30-i)*60000, calls: i%7, tokens: i*300, failures: i%5===0 ? 1 : 0})),
  requests: ['等待上游', '正在输出', '重试等待'].map((stage,i) => ({
    request_id: `qa-request-${i}`, received_at: new Date(Date.now()-12000-i*1000).toISOString(),
    stage, outcome:'', model:'gemini-2.5-flash', requested_model:'gemini-2.5-flash', backend:'AI Studio',
    path:'/v1/chat/completions', source:'上游', duration_ms:12000, request_type:'stream',
    thinking_label:'等级 high', max_output_tokens:8192,
    params:{protocol:'Chat',thinking_label:'等级 high',max_output_tokens:8192,effective_thinking:{level:'high',mode:'level',source:'模型指定覆盖'},temperature:0.6,message_count:3},
    usage:{input_tokens:120,output_tokens:null,reasoning_tokens:null,total_tokens:null}, usage_source:'未知',
    attempt_count:1, attempts:[], timeline:[{label:'收到请求',elapsed_ms:0},{label:'请求上游',elapsed_ms:3}],
  })),
};
fixture.monitor.requests.push({
  request_id:'qa-retry-request', received_at:new Date(Date.now()-5000).toISOString(), ended_at:new Date().toISOString(),
  stage:'成功',outcome:'成功',model:'gemini-2.5-flash',requested_model:'gemini-2.5-flash',backend:'AI Studio',
  path:'/v1/chat/completions',source:'上游',duration_ms:1000,request_type:'non-stream',finish_reason:'stop',
  thinking_label:'预算 24,576',max_output_tokens:16384,
  params:{
    protocol:'Chat',thinking_label:'预算 24,576',max_output_tokens:16384,requested_max_output_tokens:8192,
    requested_thinking:{budget:4096,raw_field:'thinking_budget'},
    effective_thinking:{budget:24576,mode:'budget',enabled:true,source:'全局最高档'},
    temperature:0.5,top_p:0.9,tools_count:2,search_enabled:true,message_count:4,has_system_prompt:true,cache_key_prefix:'9e4f12a0',
  },
  usage:{input_tokens:120,output_tokens:30,reasoning_tokens:10,total_tokens:150},usage_source:'上游报告',
  attempt_count:2,attempts:[
    {attempt_id:'att-1',backend:'AI Studio',key:'key#demo-a',model:'gemini-2.5-flash',outcome:'限流',status_code:429,started_ms:0,ended_ms:250,params:{thinking_label:'预算 24,576',thinking_source:'全局最高档',max_output_tokens:16384}},
    {attempt_id:'att-2',backend:'AI Studio',key:'key#demo-b',model:'gemini-2.5-flash',outcome:'成功',status_code:200,started_ms:270,ended_ms:1000,usage:{total_tokens:150},params:{thinking_label:'预算 24,576',thinking_source:'全局最高档',max_output_tokens:16384,search_enabled:true}},
  ],timeline:[{label:'收到请求',elapsed_ms:0},
    {label:'重试退避',elapsed_ms:20,retry_delay:.25,status_code:429,next_attempt_number:2,reason:'上游限流或配额耗尽'},
    {label:'切换密钥',elapsed_ms:270,previous_key:'key#demo-a',next_key:'key#demo-b',reason:'上一密钥配额耗尽'},
    {label:'请求结束：成功',elapsed_ms:1000}],
});
(async () => {
  fs.mkdirSync(output, { recursive: true });
  const browser = await chromium.launch({ executablePath: process.env.BROWSER_EXECUTABLE || undefined, headless: true, args: ['--no-sandbox', '--disable-dev-shm-usage', '--disable-gpu'] });
  const errors = [];
  const production = process.env.UI_REVIEW_PRODUCTION;
  const root = path.join(__dirname, '..');
  const binary = process.env.HAJIMI_BIN || path.join(root, 'lajdnsma-go/bin/hajimi');
  const server = process.env.UI_REVIEW_URL ? null : production
    ? spawn(binary, ['-port', '5199'], {
      cwd: root,
      stdio: 'pipe',
      env: {
        HOST: '127.0.0.1',
      },
    })
    : spawn(process.execPath, [
      path.join(root, 'hajimiUI/node_modules/vite/bin/vite.js'),
      '--host', '127.0.0.1', '--port', '5199', '--strictPort',
    ], { cwd: path.join(root, 'hajimiUI'), stdio: 'pipe' });
  server?.once('error', error => errors.push(error.message));
  server?.stdout.resume();
  server?.stderr.resume();
  try {
    for (let attempt = 0; attempt < 50; attempt++) {
      try { const ready = await fetch(url); if (ready.ok) break; } catch {}
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    for (const [name, width, height, dark, authenticated] of [
      ['desktop', 1440, 1080, false, true], ['dark', 1440, 1080, true, true],
      ['mobile', 390, 844, false, true], ['login', 1440, 900, false, false],
      ['vertex', 1440, 1080, false, true], ['empty', 390, 844, false, true],
    ]) {
      const context = await browser.newContext({ viewport: { width, height }, reducedMotion: 'reduce' });
      const page = await context.newPage();
      page.on('pageerror', error => errors.push(error.message));
      await page.addInitScript(({ dark, authenticated }) => {
        localStorage.setItem('darkMode', String(dark));
        if (authenticated) sessionStorage.setItem('gw_pw', 'local-preview');
      }, { dark, authenticated });
      const data = { ...fixture };
      if (name === 'vertex') Object.assign(data, { monitor: { ...fixture.monitor, requests: fixture.monitor.requests.map(r => ({...r, backend:'Vertex AI'})) }, enable_vertex: true, vertex_express_api_key: true, google_credentials_json: true });
      if (name === 'empty') Object.assign(data, { key_count: 0, model_count: 0,
        api_key_stats: [], available_models: [], calls_time_series: [], tokens_time_series: [],
        monitor: {instance_id:'qa-empty',requests:[],counts:{},tokens:{},time_series:[]}, last_24h_calls: 0, last_24h_tokens: 0, hourly_calls: 0, minute_calls: 0, hourly_tokens: 0, minute_tokens: 0, logs: [] });
      const savedKeys = [];
      await page.route('**/api/**', route => {
        if (route.request().method() === 'POST' && new URL(route.request().url()).pathname === '/api/update-config') {
          const body = route.request().postDataJSON();
          savedKeys.push(body.key);
          data[body.key] = body.value;
          return route.fulfill({ json: { status: 'success' } });
        }
        const pathname = new URL(route.request().url()).pathname;
        if (pathname === '/api/runtime-data') return route.fulfill({json:data.monitor});
        if (pathname === '/api/logs') return route.fulfill({json:{instance_id:'qa-logs',cursor:2,capacity:1000,logs:data.logs.map((l,i)=>({...l,log_id:`qa-log-${i}`}))}});
        if (pathname === '/api/deploy-info') return route.fulfill({json:{repo:'zhu748/lajdnsma',branch:'main',commit:'abcdef1234567890',commit_short:'abcdef1',source:'git',upstream:{status:'identical',commit_short:'abcdef1',message:'qa preview'}}});
        if (pathname === '/api/debug/records') return route.fulfill({json:{enabled:false,count:0,total_bytes:0,max_records:100,max_total_mb:200,records:[]}});
        return route.fulfill({ json: data });
      });
      if (process.env.QA_FONT_DIR) {
        await page.route('**/__qa-fonts/**', route => route.fulfill({
          body: fs.readFileSync(path.join(process.env.QA_FONT_DIR, 'files', path.basename(new URL(route.request().url()).pathname))),
          contentType: 'font/woff2',
        }));
      }
      await page.goto(url);
      if (process.env.QA_FONT_DIR) {
        const css = fs.readFileSync(path.join(process.env.QA_FONT_DIR, '400.css'), 'utf8').replaceAll('./files/', '/__qa-fonts/');
        await page.addStyleTag({ content: css });
      }
      await page.getByRole('heading', { name: authenticated ? '服务总览' : '欢迎回到控制台', exact: true }).waitFor();
      if (authenticated && !['vertex', 'empty'].includes(name)) await page.locator('canvas').first().waitFor();
      await page.evaluate(() => document.fonts.ready);
      if (authenticated) {
        await page.getByRole('button', { name: '刷新数据', exact: true }).click();
        await page.setViewportSize({ width, height: height + 1 });
        await page.setViewportSize({ width, height });
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, `${name}: horizontal overflow`);
      await page.screenshot({ path: path.join(output, `${name}.png`), fullPage: true });
      if (authenticated && name !== 'vertex') {
        const opener = page.getByRole('button', { name: '查看可用模型' });
        await opener.click();
        const dialog = page.getByRole('dialog', { name: '可用模型' });
        await dialog.waitFor();
        await page.keyboard.press('Tab');
        assert.equal(await dialog.evaluate(el => el.contains(document.activeElement)), true);
        await page.keyboard.press('Escape');
        await dialog.waitFor({ state: 'hidden' });
        assert.equal(await opener.evaluate(el => el === document.activeElement), true);
      }
      if (name === 'desktop') {
        assert.equal(await page.getByText('18.4k', {exact:true}).getAttribute('title'), '18,426');
        await page.getByRole('button', {name:/qa-retry-request/}).click();
        assert.match(await page.locator('.inspector').innerText(), /生成参数与输入上下文/);
        assert.match(await page.locator('.inspector').innerText(), /预算 24,576/);
        assert.match(await page.locator('.inspector').innerText(), /全局最高档/);
        assert.match(await page.locator('.inspector').innerText(), /16,384/);
        assert.match(await page.locator('.timeline').innerText(), /上游限流或配额耗尽/);
        assert.match(await page.locator('.timeline').innerText(), /计划等待 250 ms/);
        assert.match(await page.locator('.timeline').innerText(), /key#demo-a → key#demo-b/);
        await page.screenshot({path:path.join(output,'request-timeline.png'),fullPage:true});
        await page.keyboard.press('Escape');
        // A failed refresh must preserve the previous data and offer recovery.
        await page.route('**/api/**', route => route.fulfill({ status: 503, json: { detail: 'test outage' } }));
        await page.getByRole('button', { name: '刷新数据', exact: true }).click();
        const dataAlert = page.getByRole('alert').filter({ hasText: '上次成功同步' });
        await dataAlert.waitFor();
        await page.getByText('更新失败 · 上次同步', { exact: false }).waitFor();
        await page.screenshot({ path: path.join(output, 'offline.png'), fullPage: true });
        await page.route('**/api/**', route => route.fulfill({ json: fixture }));
        await dataAlert.getByRole('button', { name: '重试', exact: true }).click();
        await dataAlert.waitFor({ state: 'hidden' });
      }
      if (name === 'vertex') {
        await page.getByText('当前面板暂不汇总 Vertex 用量', { exact: false }).waitFor();
        await page.getByRole('button', { name: '协议接入', exact: true }).click();
        assert.deepEqual(await page.locator('.protocol-backend').allTextContents(), ['Vertex AI', 'Vertex AI', 'Vertex AI', 'AI Studio']);
        await page.getByRole('button', { name: '服务配置', exact: true }).click();
        const vertexConfig = page.locator('.card').filter({ has: page.getByText('Vertex AI 配置', { exact: true }) });
        assert.equal(await vertexConfig.getByLabel('Vertex Express API 密钥', { exact: true }).inputValue(), '');
        assert.equal(await vertexConfig.getByLabel('Google 凭证 JSON', { exact: true }).inputValue(), '');
        await vertexConfig.getByRole('switch', { name: '伪流式', exact: true }).click();
        await vertexConfig.getByLabel('管理密码', { exact: true }).fill('local-preview');
        await vertexConfig.getByRole('button', { name: '保存', exact: true }).click();
        await vertexConfig.getByRole('status').filter({ hasText: '本次提交已保存' }).waitFor();
        assert.deepEqual(savedKeys, ['fake_streaming'], 'blank stored credential fields must not be submitted');
        assert.equal(await vertexConfig.getByLabel('管理密码', { exact: true }).inputValue(), '');
      }
      if (name === 'empty') {
        assert.equal(await page.locator('canvas').count(), 0, 'empty state should not load the chart');
        await page.getByRole('button', { name: '打开导航菜单', exact: true }).click();
        await page.getByRole('button', { name: /密钥与模型/ }).click();
        const message = await page.getByText('点击「+ 添加」导入密钥。', { exact: true }).boundingBox();
        assert.ok(message.x >= 0 && message.x + message.width <= width, 'empty-state instructions must fit the viewport');
      }
      await context.close();
    }
    assert.deepEqual(errors, []);
    console.log('Passed: desktop, dark, mobile, login, Vertex, empty, offline/recovery; no overflow or browser errors; dialog focus and Escape.');
  } finally { server?.kill(); await browser.close(); }
})().catch(error => { console.error(error); process.exit(1); });
