import { createServer } from 'node:http'
import { readFile } from 'node:fs/promises'
import { extname, join, normalize } from 'node:path'
import { fileURLToPath } from 'node:url'

const STATIC_ROOT = fileURLToPath(new URL('../../internal/web/static', import.meta.url))

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.json': 'application/json; charset=utf-8',
}

export function createStaticServer() {
  return createServer((req, res) => {
    res.setHeader('Content-Security-Policy', "default-src 'self'")
    void (async () => {
      const url = new URL(req.url ?? '/', 'http://localhost')
      let pathname = decodeURIComponent(url.pathname)
      if (pathname === '/') pathname = '/index.html'
      const filePath = normalize(join(STATIC_ROOT, pathname))
      if (!filePath.startsWith(STATIC_ROOT)) {
        res.statusCode = 403
        res.end('forbidden')
        return
      }
      try {
        const content = await readFile(filePath)
        const type = MIME_TYPES[extname(filePath)] ?? 'application/octet-stream'
        res.setHeader('Content-Type', type)
        res.statusCode = 200
        res.end(content)
      } catch {
        res.statusCode = 404
        res.end('not found')
      }
    })()
  })
}

export function startStaticServer(port) {
  return new Promise((resolvePromise, reject) => {
    const server = createStaticServer()
    server.on('error', reject)
    server.listen(port, '127.0.0.1', () => resolvePromise(server))
  })
}
