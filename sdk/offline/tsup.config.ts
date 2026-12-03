import { defineConfig } from 'tsup'

// ES2020 runs in the browsers of today and in Hermes (React Native). Each
// store is a subpath of the package, so an app loads only the one it uses.
export default defineConfig({
  entry: ['src/index.ts'],
  format: ['esm', 'cjs'],
  dts: true,
  clean: true,
  splitting: true,
  target: 'es2020',
})
