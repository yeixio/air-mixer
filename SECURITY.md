# Security policy

## Supported versions

Only the latest release and the `master` branch receive security fixes.

## Reporting a vulnerability

Please do not open a public issue. Report it privately through
[GitHub security advisories](https://github.com/yeixio/air-mixer/security/advisories/new).
Include what you found, how to reproduce it, and the impact you expect. We
aim to acknowledge reports within a week.

## Things to know

- The web UI and REST API are **open until a password is set**, in the web
  UI under Settings or with `server.password`. Set one before the port is
  reachable by people you don't trust, and put a TLS proxy in front
  before exposing it beyond your network: Air-Mixer itself serves plain
  HTTP. Audio streams for speakers (`/api/clients/{id}/stream`) stay open,
  since speakers cannot sign in. The [metrics endpoint](docs/API.md#prometheus-metrics)
  includes route names and adapter IDs, so it requires sign-in when a
  password is set. Use an API token for Prometheus. See
  [Sign-in](docs/API.md#sign-in).
- The RSA private key in `internal/protocols/airplay/keys.go` is the AirPort
  Express key published in 2011. Every third-party AirPlay receiver uses
  it; it is public by design and not a leaked secret.
