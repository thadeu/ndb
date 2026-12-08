import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vitest/config'

export default defineConfig({
  // @/x is src/x in the tests, as in tsconfig.json.
  resolve: { alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) } },

  test: {
    environment: 'happy-dom',
    pool: 'forks',
    maxWorkers: 2,
  },
})
