#!/usr/bin/env node
const fs = require('node:fs');
const http = require('node:http');
const https = require('node:https');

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
    const client = url.startsWith('https:') ? https : http;
    const req = client.get(url, { timeout: 5000 }, response => {
      response.resume();
      response.on('end', () => resolve(true));
    });
    req.on('timeout', () => req.destroy());
    req.on('error', () => resolve(false));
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
