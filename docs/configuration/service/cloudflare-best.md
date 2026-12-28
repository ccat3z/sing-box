---
icon: material/new-box
---

# Cloudflare Best

The speed test behind the [`cloudflare-best` outbound](/configuration/outbound/cloudflare-best/):
it runs a
[CloudflareSpeedTest](https://github.com/XIU2/CloudflareSpeedTest)-style test in the
background and keeps the single best Cloudflare edge IP. One service, one best IP: every
`cloudflare-best` outbound of the profile redirects to it.

### Structure

```json
{
  "type": "cloudflare-best",

  "ranges": [],
  "threads": 200,
  "ping_times": 4,
  "max_delay": "",
  "min_delay": "",
  "max_loss_rate": 1,
  "download_disabled": false,
  "download_url": "",
  "download_count": 5,
  "download_time": "",
  "min_speed": 0,
  "interval": "",
  "idle_timeout": "",
  "auto_refresh_disabled": false,

  ... // Dial Fields
}
```

The service is required for a `cloudflare-best` outbound, and there can be only one of it.
### Speed test

Every round follows CloudflareSpeedTest:

1. **Candidates**: one random IP per `/24` of each range, a single IP as it is. The
   default ranges are CloudflareSpeedTest's `ip.txt`, about 5,955 candidates.
2. **Latency**: every candidate is TCP-connected to port 443 `ping_times` times, one
   second per attempt. Candidates without a success are dropped. The rest are sorted by
   loss rate and then by average delay, and filtered by `max_delay`, `min_delay` and
   `max_loss_rate`.
3. **Download**: the `download_count` lowest-latency candidates download `download_url`
   one after another, for at most `download_time` each. Those below `min_speed` are
   dropped, the rest are sorted by speed.

The best IP is the first one. Existing connections are not moved when it changes.

A candidate that fails the download test is never selected: on some networks an edge
accepts the TCP connection and then passes no data. If none of them passes, one more
batch of `download_count` candidates is tried; if none passes there either, the round has
no result.

Redirects are followed the way CloudflareSpeedTest follows them: at most ten, and every
request of the chain goes to the candidate IP too, so a redirect target has to be a host the
Cloudflare edge serves, on HTTPS port 443. One on plain HTTP or on another port fails the
candidate. The first request is always `download_url` itself.

The first round starts once every outbound is started. Later rounds run every `interval`, but only while
a `cloudflare-best` outbound has carried traffic within `idle_timeout`, and again after a network interface
change (a round in flight is discarded then). Two rounds are never less than a minute apart.
A round without a result keeps the previous best IP, or none, in which case connections
keep going to the original destinations.

Both stages report how far they are. The log gets an info line for every tenth of the
latency stage and one per download test, each with a bar:
`latency test 30% [███░░░░░░░] 1786/5955 in 24s`,
`latency test finished in 85s: 1786 of 5955 candidates passed`,
`download test 1/5 [██░░░░░░░░] 104.16.1.2 12.34 MB/s colo SJC`.
The progress is part of the status the apps get; sing-box for Android shows it as a
progress bar on the outbound's dashboard card.

A round can also be started by hand, whatever the schedule: with the refresh button of the
dashboard card in sing-box for Android, or with `sing-box api group urltest <tag>`
for any of its outbounds. The request returns at once and the round runs in the background; a request during
a round is ignored.

The best IP is kept in the [cache file](/configuration/experimental/cache-file/), so a
restart uses it from the first connection on instead of waiting for
the first round. It stays there until a later round replaces it. Without a cache file nothing is kept (the Android
and Apple apps always have one). A saved IP outside `ranges` is ignored.

The best IP is kept **per network**: a round on Wi-Fi `aa:bb:cc:dd:ee:ff` saves its
result for that BSSID, a round on mobile data saves it for `cellular`, next to the last
one measured. When the device is on a network the test ran on before, that network's
best IP is used at once — at start, after a network interface change, and before every
round; on a network never tested, the best IP in use stays until a round has measured
it. With neither (a wired network, or a platform that cannot read the Wi-Fi state) there
is one best IP, the last one measured. To tell the networks apart the service needs the
Wi-Fi state, as a rule with `wifi_ssid` or `wifi_bssid` does: **the Android app asks for
the location permission** (the background one on Android 10 and later). Moving between
the access points of one Wi-Fi is not an interface change; the next round, or the first
connection after an idle period, notices it.

The probes use this service's dial fields, so they leave the device the way a `direct`
outbound's connections do; see [Dial Fields](#dial-fields) for `detour`. With a `tun`
inbound on Linux, set `auto_detect_interface` as for `direct`, otherwise the probes
loop into the tun.

With the defaults, a round downloads for 25 s in total (`download_count` × `download_time`,
twice when the first batch fails), so how much that is depends on the link speed: the default
`download_url` leads to whatever file its redirect link picks. Lower `download_time` on mobile
data.

### Fields

#### ranges

Candidate ranges to test: CIDRs or single IPs.

CloudflareSpeedTest's `ip.txt` (the Cloudflare IPv4 ranges) will be used if empty.

#### threads

How many candidates are probed at the same time in the latency stage. `200` will be used if
empty. CloudflareSpeedTest's `-n`.

#### ping_times

How many times each candidate is TCP-connected in the latency stage. `4` will be used if
empty. CloudflareSpeedTest's `-t`.

#### max_delay

The upper bound of the average latency a candidate may have to survive the latency stage.
Unlimited if empty. CloudflareSpeedTest's `-tl`.

#### min_delay

The lower bound of the average latency. `0` will be used if empty.
CloudflareSpeedTest's `-tll`.

#### max_loss_rate

The upper bound of the loss rate of a candidate, from `0` to `1`. `1` (no filtering) will be
used if empty. CloudflareSpeedTest's `-tlr`.

#### download_disabled

Skip the download stage and rank by latency only. CloudflareSpeedTest's `-dd`.

#### download_url

The first URL of the download stage. The TCP connection always goes to the candidate IP on
port 443, so the URL has to be HTTPS on port 443, and so does every redirect target.

`https://cf.xiu2.xyz/url` will be used if empty. It is CloudflareSpeedTest's default (`-url`):
a third-party redirect link on Cloudflare that sends each request to one of a pool of
community-hosted download addresses. It is deliberately a hostname that is not Cloudflare's
own: Cloudflare keeps some of its IPs for its own services, which answer `speed.cloudflare.com`
but return 403 for any other hostname. With a third-party first request those IPs fail the
download test instead of being selected.

The link answers only requests that carry CloudflareSpeedTest's User-Agent, which this
service sends: the same request with another agent gets Cloudflare's block page, so a browser
or curl is no way to tell whether it works. The addresses behind it differ by region. If every
candidate logs `failed: HTTP 403 from cf.xiu2.xyz`, or none of them passes, point this at a
file served by Cloudflare that you trust.
`https://speed.cloudflare.com/__down?bytes=10485760` does not depend on the redirect link,
but it is Cloudflare's own hostname, so it lets those IPs through.

#### download_count

How many candidates take the download stage at a time: the `download_count`
lowest-latency ones first, the next batch only if none of them passes. `5` will be
used if empty (CloudflareSpeedTest's default is 10, its `-dn`). Lower it on mobile
data.

#### download_time

How long each candidate is downloaded, at most. `5s` will be used if empty
(CloudflareSpeedTest's default is 10s, its `-dt`).

#### min_speed

The lower bound of the download speed in MB/s (1024×1024 bytes) for a candidate to be
selected. `0` will be used if empty. CloudflareSpeedTest's `-sl`.

#### interval

The interval between two speed test rounds. `1h` will be used if empty.

#### idle_timeout

Stop the periodic rounds after no `cloudflare-best` outbound has carried traffic for this
long. The next connection restarts them. `30m` will be used if empty.

#### auto_refresh_disabled

Turn off every automatic speed test: the periodic rounds, the round after a network
interface change and the one after the best IP is dropped. With a best IP saved, nothing is
tested until it is refreshed by hand; with none saved, one round still runs at start.

### Dial Fields

See [Dial Fields](/configuration/shared/dial/) for details.

The probes use these fields. With `detour` they are that outbound's connections instead:
they take its route and its interface binding, and it logs them like any of its
connections (with `direct`, one line per probe at the info level). The detour is
initialized when the service starts, as for the DNS transports, so one that cannot be
used fails the start; as everywhere, a `direct` outbound without dial fields is refused.
Point it at a direct one: the test has to measure this device's own path to Cloudflare,
and through a proxy it would measure the proxy's.

`tcp_fast_open` is not available: with it the dial returns before the connect.
