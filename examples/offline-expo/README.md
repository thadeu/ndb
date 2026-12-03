# offline-expo

A todo list on the phone with `@ndbcorp/offline` and `expo-sqlite`. It checks the
`ExpoSqliteStore` and the React hooks on a real device. It is not in `make check`
and not in CI: it needs a phone or a simulator.

## Run

```sh
(cd ../../sdk/offline && pnpm install && pnpm build)
pnpm install
pnpm start            # then press i (iOS) or a (Android), or scan the QR code with Expo Go
```

## What to check

- Add some todos, close the app, and open it again: the todos are still there.
- Tap a todo: it goes to the end as done, and the count above the list changes.
- Hold a todo: it is deleted.

## React Native with no Expo

Change the store, and nothing else:

```ts
import { open } from '@op-engineering/op-sqlite'
import { OpSqliteStore } from '@ndbcorp/offline/op-sqlite'

const db = new Ndb('todos-example', { store: new OpSqliteStore({ open }) })
```
