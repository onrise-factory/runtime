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

function request(url, direct = false) {
  return new Promise(resolve => {
    const child = spawn('curl', ['--fail', '--silent', '--output', '/dev/null', '--max-time', '5', '--write-out', '%{http_code}|%{ssl_verify_result}', ...(process.env.PROBE_CA_BUNDLE ? ['--cacert', process.env.PROBE_CA_BUNDLE] : []), ...(direct ? ['--noproxy', '*'] : []), url]);
    let status = '';
    child.stdout.on('data', data => { status += data.toString(); });
    child.on('error', error => resolve({ ok: false, category: error.code || 'spawn', status: '000' }));
    child.on('close', code => resolve({ ok: code === 0, category: `curl-${code}`, status: status.trim().split('|')[0] || '000', verify: status.trim().split('|')[1] || 'unavailable' }));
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
    proxyConfigured: Boolean(process.env.HTTPS_PROXY || process.env.https_proxy || process.env.HTTP_PROXY || process.env.http_proxy),
    caEnv: {
      node: Boolean(process.env.NODE_EXTRA_CA_CERTS),
      ssl: Boolean(process.env.SSL_CERT_FILE),
      curl: Boolean(process.env.CURL_CA_BUNDLE),
    },
    allowed: await request(process.env.PROBE_ALLOWED_URL),
    denied: await request(process.env.PROBE_DENIED_URL),
    direct: await request(process.env.PROBE_ALLOWED_URL, true),
    loopback: await request(process.env.PROBE_UI_URL),
  };
  result.allowedHTTP = result.allowed.ok;
  result.deniedHTTP = result.denied.ok;
  result.loopbackUI = result.loopback.ok;
  fs.writeFileSync(process.env.PROBE_RESULT_FILE, JSON.stringify(result));
  process.stdout.write('{"type":"result","result":"probe complete"}\n');
}

main().catch(error => { process.stderr.write(String(error)); process.exitCode = 1; });
