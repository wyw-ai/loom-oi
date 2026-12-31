'use strict';
// Run with Node, Playwright and a local Chromium installation.
const assert = require('node:assert/strict');
const path = require('node:path');
const {chromium} = require(process.env.LOOM_PLAYWRIGHT_MODULE || 'playwright');
const pagePath = path.join(__dirname, '../internal/ois/docs.html');
const topic = {app:'oi', doc:'dev', title:'开发指南', summary:'如何发布'};
const privateTopic = {app:'demo', doc:'intro', title:'应用入门', target:'local/demo'};
const sample = '<img src="no-image">示例';
const calls = [];

async function serve(route) {
  const request = route.request(), url = new URL(request.url());
  if (url.pathname === '/docs') return route.fulfill({path:pagePath});
  const data = request.postDataJSON();
  const auth = request.headers().authorization;
  calls.push({path:url.pathname, data, auth});
  const send = json => route.fulfill({json});
  if (url.pathname === '/api/v1/docs') {
    if (auth !== 'Bearer test-key') return route.fulfill({status:401, json:{}});
    if (data.doc) return send({items:[{...privateTopic, text:sample}]});
    return send({items:[privateTopic, {...privateTopic, doc:'docs', title:'动态查询', action:'docs'}]});
  }
  if (data.section) return send({items:[{...topic, text:'章节内容'}]});
  if (data.doc) return send({items:[{...topic, text:data.cursor ? '后文' : sample}], cursor:data.cursor ? undefined : 'read'});
  if (data.cursor) return send({items:[{...topic, title:'发布指南', doc:'publish'}]});
  return send({items:[{...topic, section:data.query && '示例代码', text:data.query && sample}], cursor:'find'});
}

(async () => {
  const browser = await chromium.launch({executablePath:process.env.LOOM_BROWSER_EXECUTABLE || undefined});
  try {
    const p = await browser.newPage({viewport:{width:1280,height:800}});
    const errors = [];
    p.on('pageerror', e => errors.push(e.message));
    p.setDefaultTimeout(5000);
    await p.route('**/*', serve);
    await p.goto('http://127.0.0.1:7360/docs');
    const button = name => p.getByRole('button', {name, exact:true});
    await button('开发指南').waitFor();
    assert.deepEqual(calls[0], {path:'/api/v1/consumer/docs', data:{}, auth:undefined});
    await p.getByLabel('应用 ID').fill('oi');
    await p.getByRole('searchbox').fill('示例');
    await button('搜索').click();
    await p.getByText(sample, {exact:true}).waitFor();
    await button('开发指南 · 示例代码').click();
    await p.getByText('章节内容').waitFor();
    assert.deepEqual(calls.at(-1).data, {app:'oi', doc:'dev', section:'示例代码'});
    await button('阅读全文').click();
    await button('继续阅读').click();
    await p.getByText(sample + '后文', {exact:true}).waitFor();
    assert.deepEqual(calls.at(-1).data, {app:'oi', doc:'dev', cursor:'read'});
    await button('← 返回列表').click();
    await button('更多文档').click();
    await button('发布指南').waitFor();
    assert.deepEqual(calls.at(-1).data, {app:'oi', query:'示例', cursor:'find'});
    await p.setViewportSize({width:320,height:720});
    await button('管理身份').click();
    const password = p.getByLabel('管理令牌或本机授权密钥');
    await password.fill('bad-key');
    await button('查看文档').click();
    await p.getByRole('alert').filter({hasText:'请检查'}).waitFor();
    await password.fill('test-key');
    await button('查看文档').click();
    await p.getByText('动态查询', {exact:true}).waitFor();
    assert.equal(await button('动态查询').count(), 0);
    assert.equal(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    await button('应用入门').click();
    await p.locator('pre').filter({hasText:sample}).waitFor();
    assert.equal(await p.locator('img').count(), 0);
    assert.deepEqual(calls.at(-1), {path:'/api/v1/docs', auth:'Bearer test-key',
      data:{app:'demo',target:'local/demo',doc:'intro'}});
    assert.equal(await password.inputValue(), '');
    assert.doesNotMatch(await p.evaluate(() => JSON.stringify([localStorage, sessionStorage, location.href])), /test-key/);
    await button('退出管理身份').click();
    await button('开发指南').waitFor();
    assert.equal(calls.at(-1).auth, undefined);
    assert.doesNotMatch(await p.content(), /应用入门/);
    assert.deepEqual(errors, []);
    console.log('PASS public and admin docs, source, plain text, paging, mobile layout and credential isolation');
  } finally {
    await browser.close();
  }
})().catch(e => { console.error(e); process.exitCode = 1; });
