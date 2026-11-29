# P4 — Last use of a token

Asked for a hosted setup (2026-11-28): the Tokens page of the design has a "Last used" column, so a
person sees a token that no app uses any more and deletes it.

## What is needed

- The daemon keeps, in memory, the time of the last request of each token (the main token and
  each scoped token, by name), and writes it to the data dir about once a minute, so a restart
  keeps it.
- `GET /_tokens` (main token only): `[{"name", "last_used_at"}]`, never a secret.
- The SDKs (Go, Ruby, TS) get `tokens()`; docs in `docs/dev/http/` and `security.md`.
- A host UI reads it as it reads `/_stats` and shows the column on the Tokens page and the
  Security tab.
