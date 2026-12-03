import { defineConfig } from 'tsup'

// ES2020 runs in the browsers of today and in Hermes (React Native). Each
// store is a subpath of the package, so an app loads only the one it uses.
export default defineConfig({
  entry: {
    index: 'src/index.ts',
    indexeddb: 'src/indexeddb.ts',
    memory: 'src/memory.ts',
    'expo-sqlite': 'src/expo-sqlite.ts',
    'op-sqlite': 'src/op-sqlite.ts',
    react: 'src/react.ts',
  },
  format: ['esm', 'cjs'],
  dts: true,
  clean: true,
  splitting: true,
  target: 'es2020',
})
