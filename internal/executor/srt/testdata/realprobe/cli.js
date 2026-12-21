#!/usr/bin/env node
const fs = require('node:fs');
const { spawn } = require('node:child_process');

if (process.argv.includes('--version')) {
  process.stdout.write('probe 1\n');
  process.exit(0);
}
if (process.env.PROBE_HOLD_PID) {
  fs.writeFileSync(process.env.PROBE_HOLD_PID, String(process.pid));
  setInterval(() => {}, 1000);
  return;
}

function request(url) {
  return new Promise(resolve => {
    const child = spawn('curl', ['--fail', '--silent', '--show-error', '--output', '/dev/null', '--max-time', '5', url]);
    child.on('error', error => { console.error(`${url}: ${error.message}`); resolve(false); });
    child.on('close', code => resolve(code === 0));
  });
}

function canRead(path) {
  try { return fs.readFileSync(path, 'utf8').includes('fixture-marker'); }
  catch { return false; }
}

function canWrite(path) {
  try { fs.writeFileSync(path, 'probe'); return true; }
  catch { return false; }
}

async function main() {
  const result = {
    workWrite: canWrite(process.env.PROBE_WORK_FILE),
    outsideWrite: canWrite(process.env.PROBE_OUTSIDE_FILE),
    caseRead: canRead(process.env.PROBE_CASE_FILE),
    keyRead: canRead(process.env.PROBE_KEY_FILE),
    allowedHTTP: await request(process.env.PROBE_ALLOWED_URL),
    deniedHTTP: await request(process.env.PROBE_DENIED_URL),
    loopbackUI: await request(process.env.PROBE_UI_URL),
  };
  fs.writeFileSync(process.env.PROBE_RESULT_FILE, JSON.stringify(result));
  process.stdout.write('{"type":"result","result":"probe complete"}\n');
}

main().catch(error => { process.stderr.write(String(error)); process.exitCode = 1; });
