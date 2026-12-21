import { startStaticServer } from './staticServer.mjs'

const port = Number(process.env.PORT ?? 4310)
await startStaticServer(port)
console.log(`static server listening on http://127.0.0.1:${port}`)
