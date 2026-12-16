`cloudflare-best` is an outbound of this fork. It sends TCP connections to port 443 to the
best Cloudflare edge IP, found by a
[CloudflareSpeedTest](https://github.com/XIU2/CloudflareSpeedTest)-style speed test in the
background. The connection payload is left alone, so the TLS SNI and the HTTP `Host` still
name the original site. This is what "Cloudflare 优选" does, without a separate program.

### Structure

```json
{
  "type": "cloudflare-best",
  "tag": "cf-a",

  ... // Dial Fields
}
```

The outbound has no settings of its own. The speed test is the
[cloudflare-best service](/configuration/service/cloudflare-best/)'s, which is required, and
every outbound of this type shares it: they all redirect to the same best IP, however many
there are.

### What is redirected

| Connection | Goes to |
| ---------- | ------- |
| TCP, destination port 443, a best IP is selected | the best IP, port 443 |
| TCP, destination port 443, nothing is selected yet | the original destination, like `direct` |
| TCP on any other port, UDP | the original destination, like `direct` |

!!! warning "Only route Cloudflare-hosted destinations to it"

    Every TCP connection to port 443 that reaches this outbound is sent to the best IP,
    whatever the destination is. A destination that is not hosted on Cloudflare does not
    work through it. Match the Cloudflare-hosted domains with route rules and leave the
    rest to another outbound.

```json
{
  "route": {
    "rules": [
      {
        "domain_suffix": ["workers.dev", "pages.dev", "example.com"],
        "outbound": "cf-best"
      }
    ],
    "final": "direct"
  }
}
```

### Dial Fields

See [Dial Fields](/configuration/shared/dial/) for details.

`detour` is not available.
