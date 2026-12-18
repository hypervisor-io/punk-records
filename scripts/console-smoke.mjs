// Run after make build with Node 22+ and CHROME_BIN or google-chrome on PATH.
// The disposable server, database and browser profile are local to this run.
import { spawn, execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createServer } from 'node:net';
import { setTimeout as sleep } from 'node:timers/promises';
import { once } from 'node:events';
import assert from 'node:assert/strict';

const tmp = mkdtempSync(join(tmpdir(), 'punk-ui-'));
const punk = resolve('bin/punk');
const children = [];
let socket;

async function until(description, read, timeout = 16000) {
  const end = Date.now() + timeout;
  while (Date.now() < end) {
    const result = await read();
    if (result) return result;
    await sleep(100);
  }
  throw Error('Timed out waiting for ' + description);
}

function start(path, args, env) {
  const child = spawn(path, args, { cwd: tmp, env, stdio: 'ignore' });
  children.push(child);
  return once(child, 'spawn');
}

async function browser() {
  const profile = join(tmp, 'chrome');
  await start(process.env.CHROME_BIN || 'google-chrome', [
    '--headless=new', '--disable-background-networking', '--disable-sync', '--no-first-run',
    '--remote-debugging-port=0', '--user-data-dir=' + profile, 'about:blank',
  ], { HOME: tmp, PATH: process.env.PATH });
  const port = await until('Chrome debugging port', () => {
    try { return readFileSync(join(profile, 'DevToolsActivePort'), 'utf8').split('\n')[0]; }
    catch { return null; }
  });
  const pages = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
  socket = new WebSocket(pages.find(p => p.type === 'page').webSocketDebuggerUrl);
  await once(socket, 'open');
  const pending = new Map();
  let id = 0;
  socket.onmessage = ({data}) => {
    const {id, result, error} = JSON.parse(data);
    const entry = pending.get(id);
    if (!entry) return;
    pending.delete(id);
    if (error) entry.reject(Error(error.message));
    else entry.resolve(result);
  };
  return (method, params = {}) => new Promise((resolve, reject) => {
    pending.set(++id, {resolve, reject});
    socket.send(JSON.stringify({id, method, params}));
    AbortSignal.timeout(12000).onabort = () => {
      if (pending.delete(id)) reject(Error('No browser reply for ' + method));
    };
  });
}

async function smoke() {
  const port = createServer().listen(0, '127.0.0.1');
  await once(port, 'listening');
  const addr = '127.0.0.1:' + port.address().port;
  port.close();
  await once(port, 'close');
  const url = 'http://' + addr;
  const env = { HOME: tmp, PATH: process.env.PATH, PUNK_HTTP_ADDR: addr, PUNK_DB_DSN: join(tmp, 'test.sqlite') };
  const cli = (...args) => execFileSync(punk, args, {cwd: tmp, env, stdio: 'pipe'});
  cli('migrate', 'up');
  // Create the namespace before the server warms its overview cache.
  const now = new Date().toISOString().replace('Z','000000Z');
  const decision = {
    version:2, created_at:now, valid_at:now, id:'rollout', key:'/decisions/rollout',
    action:'add', body:'Use the zephyr rollout plan to check one worker before widening the release.',
  };
  execFileSync(punk, ['import','--ns','billing'], {cwd:tmp, env, input:JSON.stringify(decision), stdio:'pipe'});
  await start(punk, ['serve'], env);
  await until('temporary server', () => fetch(url + '/readyz').then(r => r.ok).catch(() => false));
  async function write(path, data) {
    const r = await fetch(url + '/v1/namespaces/billing/' + path, {
      method: 'POST', headers: {'Content-Type':'application/json'}, body:JSON.stringify(data),
    });
    assert.ok(r.ok, path + ' returned ' + r.status);
  }
  const fact = (key, body) => write('memories', {key, body, author:'builder'});
  await fact('/tasks/R1', 'Verify the rollout');
  await fact('/tasks/R2', 'Record the outcome');
  for (let i = 0; i < 55; i++) await fact(`/agent-sessions/s${i}/note`, 'zephyr ' + i);
  const call = await browser();
  async function run(expression) {
    const r = await call('Runtime.evaluate', {expression, returnByValue:true});
    if (r.exceptionDetails) throw Error(r.exceptionDetails.exception.description);
    return r.result.value;
  }
  const check = async expression => {
    try { await until(expression, () => run(expression)); }
    catch (error) {
      console.error(await run('document.body.innerText.slice(0,700)'));
      throw error;
    }
  };
  const key = async (key, code) => {
    for (const type of ['keyDown','keyUp']) await call('Input.dispatchKeyEvent', {type,key,code:key,windowsVirtualKeyCode:code});
  };
  await call('Emulation.setDeviceMetricsOverride', {width:1280,height:800,deviceScaleFactor:1,mobile:false});
  await call('Page.navigate', {url:url + '/ui#board'});
  await check("document.readyState === 'complete' && document.querySelector('#loginSubmit')?.disabled === false && document.querySelector('#loginContinue')?.offsetWidth > 0");
  await run("$('#loginContinue').click()");
  await check("!!document.querySelector('[data-ns=billing]')");
  await run("$('[data-ns=billing]').click()");
  await check("$('#boardTabs').innerText.includes('Open 2')");
  await write('tasks/R1/status', {state:'done',summary:'Test passed',agent:'builder'});
  await check("$('#boardTabs').innerText.includes('Open 1') && $('[data-ns=billing]').innerText.includes('1 open')");
  await run("$('#tabs [data-view=memory]').click(); $('#memQuery').value='zephyr'; $('#memSearchForm').requestSubmit()");
  await check("$('#memList [data-history]')?.dataset.history === '/decisions/rollout'");
  await call('Emulation.setDeviceMetricsOverride', {width:390,height:844,deviceScaleFactor:1,mobile:false});
  await check("$('#rail').inert");
  await run("$('#railToggle').click()");
  await check("document.activeElement.id === 'nsFilter' && !$('#rail').inert");
  await key('Escape', 27);
  await check("document.activeElement.id === 'railToggle' && $('#rail').inert");
  await run("$('#signOut').focus()");
  await key('Tab', 9);
  assert.ok(await run("!$('#rail').contains(document.activeElement) && document.activeElement.getBoundingClientRect().x >= 0"));
  cli('apikey','create','--name','test');
  await call('Page.navigate', {url:url + '/'});
  await check("document.querySelector('#consoleLink')?.innerText.includes('Sign in')");
  console.log('Console passed board refresh, filtered search, drawer focus and sign-in checks.');
}

try {
  await smoke();
} finally {
  socket?.close();
  for (const child of children.reverse()) {
    if (child.pid && child.exitCode === null && !child.signalCode) {
      const closed = once(child, 'close');
      child.kill();
      await closed;
    }
  }
  rmSync(tmp, {recursive:true, force:true, maxRetries:3});
}
