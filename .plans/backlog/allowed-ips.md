# P3 — Allowed IPs

Asked for a hosted setup (2026-11-28): the Network access page of a server shows "Allowed IPs",
and a customer wants to limit who can connect, on top of TLS and the token.

## What is needed

- `allowed_ips` in `ndb.yml` (and `NDB_ALLOWED_IPS`, for an image with no config file): a list
  of IPs and CIDRs. A TCP connection from another address is closed before it reads a request.
  The unix socket is not limited.
- Behind a proxy that ends TLS (Caddy on Voodu, as on a managed host), the daemon sees the IP of the
  proxy. So the daemon also reads the PROXY protocol v2 header, only from the addresses of
  `trusted_proxies` (`NDB_TRUSTED_PROXIES`), and checks the client IP of the header.
- voodu-caddy must send `proxy_protocol` to the upstream for the ndb ingress.
- Docs (`configuration.md`, `security.md`), a spec case, and the field on the Network access
  page of a host UI (it sets `NDB_ALLOWED_IPS` in the manifest).

## Until then

TLS and the token protect each server. The Network access page shows "Allowed IPs: any".
