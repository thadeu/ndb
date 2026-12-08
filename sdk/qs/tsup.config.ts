import { defineConfig } from 'tsup'

// The root is the core and the plain JS API. React and Hotwire are subpaths,
// so an app loads only the adapter it uses.
export default defineConfig({
  entry: {
    index: 'src/index.ts',
    react: 'src/react.ts',
    hotwire: 'src/hotwire.ts',
  },
  format: ['esm', 'cjs'],
  dts: true,
  clean: true,
  splitting: true,
  target: 'es2020',
  external: ['react', '@hotwired/stimulus'],
})
