import { fileURLToPath } from 'node:url'
import { defineConfig, type Plugin } from 'vitest/config'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

const srcDir = fileURLToPath(new URL('./src', import.meta.url))

function themeBootstrapHeadScript(): Plugin {
  return {
    name: 'onrise-theme-bootstrap-head-script',
    apply: 'build',
    transformIndexHtml: {
      order: 'post',
      handler(html) {
        return html.replace('<head>', '<head>\n    <script src="/theme-bootstrap.js"></script>')
      },
    },
  }
}

export default defineConfig({
  plugins: [react(), tailwindcss(), themeBootstrapHeadScript()],
  resolve: {
    alias: {
      '@': srcDir,
    },
  },
  build: {
    outDir: '../internal/web/static',
    emptyOutDir: true,
    sourcemap: false,
    rollupOptions: {
      input: {
        app: fileURLToPath(new URL('./index.html', import.meta.url)),
        gallery: fileURLToPath(new URL('./gallery.html', import.meta.url)),
        bootstrap: fileURLToPath(new URL('./src/theme/bootstrap.entry.ts', import.meta.url)),
      },
      output: {
        entryFileNames: (chunkInfo) =>
          chunkInfo.name === 'bootstrap' ? 'theme-bootstrap.js' : 'assets/[name]-[hash].js',
      },
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./vitest.setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
    exclude: ['scripts/**/*.test.mjs'],
  },
})
