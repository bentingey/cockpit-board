# Security

## Reporting a problem

Please report security problems privately, not in a public issue. Use GitHub's private
vulnerability reporting: the "Report a vulnerability" button on this repository's Security tab.
Say what you found, how to reproduce it and what it lets someone do. You should hear back
within two weeks. This is a hobby project, so there is no bounty.

## What Cockpit assumes

Cockpit is built for a trusted network, such as a Tailscale tailnet with a device allowlist
(`-allow`). It is not hardened for the open internet. In particular:

- The board has no passwords, sessions or cookies. Who may read it is decided by the network
  and the allowlist. With no allowlist, anyone who can connect can read it.
- Pushes are accepted by Tailscale node identity. Without Tailscale nothing can push.
- Writes (dismissing or restoring a panel) must come from the board's own page, and
  behind a reverse proxy only in strict mode (`-socket`).

Don't expose it directly to the internet. If you need it from outside, put it behind your
tailnet or a VPN.

Reports about those assumptions themselves, such as "it has no login", are known and out of
scope. A way around the allowlist, the push identity check or the same-origin rule on writes
is in scope.
