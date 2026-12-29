# Security

Gwaihir is early and unreleased and has had no outside security review. This
page says what the code does.

## One user

There is one admin account. The first start prints a one-time setup link; only
someone with that link can create the account. Passwords have 10 to 200
characters and are stored as Argon2id hashes. Sessions last 30 days, and
repeated wrong logins are slowed down.

Treat the admin account like a shell account on your network: agents can request
any address you allow and send mail through your mail server.

## Listening and TLS

The server listens on `127.0.0.1:3000`. It serves plain HTTP. To reach it from
elsewhere, put a reverse proxy with TLS in front, for example with Caddy:

```
gwaihir.example.com {
    reverse_proxy 127.0.0.1:3000
}
```

Behind a proxy, set the public `https://` address (`--base-url`) so that cookies
are marked Secure, and trust forwarded headers (`--trust-proxy`) only if the
proxy overwrites them; otherwise a caller can fake their address.

Webhook and feed addresses work without a login. The secret in the address is
the only protection, so use long random values, and keep proxy logs that record
addresses private.

## Outgoing requests

Agents reach public addresses only. Loopback, private, link-local and similar
ranges are blocked unless you list them in Settings. The address is checked when
the connection is made, for every redirect. Proxy environment variables are
ignored. An answer is read up to 10 MB.

## Credentials

Credentials are encrypted with a key in the file `secret.key` in the data
folder. They are not shown again after you save them. The server does not start
with the key of [another data folder](backup.md#a-missing-or-wrong-key). Someone who can read the
data folder can read both the database and the key, so this protects a copy of
the database alone, not the machine.

Secrets written straight into agent options (`basic_auth`, `secret`, `secrets`)
are **not** encrypted. They are stored as written and are part of exports.

Event contents, logs and memory are not encrypted. Use disk encryption if the
data is private.

## Files and process

The data folder is created for its owner only, and so are the database and the
key file. The systemd units and the container image run Gwaihir without special
rights. No agent runs code that you or a scenario file supply.

## Scenario files

Importing a file makes agents that can send requests and mail. Read the check
report first. Imported agents start disabled unless you ask otherwise.

## Reporting a problem

Do not put details of a security problem in a public issue. Use GitHub's private
vulnerability reporting on the repository if it is offered; if not, open an
issue that only asks for a private way to reach the maintainer.
