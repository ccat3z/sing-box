---
icon: material/new-box
---

# Cloudflare 优选

[`cloudflare-best` 出站](/configuration/outbound/cloudflare-best/)背后的测速：在后台按
[CloudflareSpeedTest](https://github.com/XIU2/CloudflareSpeedTest) 的方法测速，保留唯一的最优
Cloudflare 边缘 IP。一个服务、一个最优 IP：配置里所有 `cloudflare-best` 出站都改写到它。

### 结构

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

  ... // 拨号字段
}
```

`cloudflare-best` 出站必须有这个服务，而且只能有一个。
### 测速

每一轮都按 CloudflareSpeedTest 的流程：

1. **候选**：每个网段里每个 `/24` 随机取 1 个 IP，单个 IP 原样使用。默认网段是
   CloudflareSpeedTest 的 `ip.txt`，约 5,955 个候选。
2. **延迟**：每个候选对 443 端口做 `ping_times` 次 TCP 连接，每次限时 1 秒。一次都没成功的
   丢弃；其余按丢包率、再按平均延迟排序，并用 `max_delay`、`min_delay`、`max_loss_rate` 过滤。
3. **下载**：延迟最低的 `download_count` 个候选依次下载 `download_url`，每个最多
   `download_time`。低于 `min_speed` 的丢弃，其余按速度排序。

排名第一的就是最优 IP。最优 IP 变化时，已有的连接不受影响。

下载测速没通过的候选不会被选中：有些网络里某些边缘 IP 能建立 TCP 连接却不传数据。
一批都没通过时，会再试下一批 `download_count` 个；还是没有通过的，这一轮就没有结果。

跳转按 CloudflareSpeedTest 的方式跟随：最多 10 次，链上每个请求同样连到候选 IP，所以跳转目标
必须是 Cloudflare 边缘能提供的主机名，且是 443 端口的 HTTPS 地址；指向明文 HTTP 或其他端口的
会让该候选失败。第一个请求总是 `download_url` 本身。

所有出站都启动之后才跑第一轮。之后每 `interval` 一轮，但只在任一 `cloudflare-best` 出站近 `idle_timeout` 内有流量时进行；
网络接口变化后也会重测（进行中的那一轮作废）。两轮之间至少间隔 1 分钟。没有结果的
一轮保留原来的最优 IP；原本就没有的话，连接继续发往原始目标。

两个阶段都会报告进度。日志里延迟阶段每 10% 一行、下载阶段每个候选一行（info 级别），
带一条文字进度条：
`latency test 30% [███░░░░░░░] 1786/5955 in 24s`、
`latency test finished in 85s: 1786 of 5955 candidates passed`、
`download test 1/5 [██░░░░░░░░] 104.16.1.2 12.34 MB/s colo SJC`。
进度也随状态报告给客户端，Android 版 sing-box 在出站的仪表盘卡片上显示为进度条。

也可以随时手动触发一轮：在 Android 版 sing-box 里点仪表盘卡片上的刷新按钮，
或者对任一 `cloudflare-best` 出站执行 `sing-box api group urltest <tag>`。请求立即返回，测速在后台进行；正在测速时
的请求会被忽略。

最优 IP 保存在[缓存文件](/configuration/experimental/cache-file/)里，
所以重启后从第一个连接起就用它，不用再等第一轮测速。它一直保留到被之后某轮的结果替换。
没有缓存文件时不保存（Android 和 Apple 客户端始终有）。
保存的 IP 不在 `ranges` 内时会被忽略。

最优 IP **按 Wi-Fi 分开保存**：在 Wi-Fi `aa:bb:cc:dd:ee:ff` 上测出的结果记在这个 BSSID 名下，
和最后一次测出的那个放在一起。连到之前测过的 Wi-Fi 时，立刻改用那个 Wi-Fi 的最优 IP——启动时、
网络接口变化之后、以及每轮测速之前；连到没测过的 Wi-Fi 时，沿用当前的最优 IP，直到在这个 Wi-Fi
上测出结果。不在 Wi-Fi 上时（移动数据、有线网络，或平台读不到 Wi-Fi 状态）只有一个最优 IP，
即最后一次测出的那个。为了区分 Wi-Fi，这个服务和带 `wifi_ssid`、`wifi_bssid` 的规则一样需要读取
Wi-Fi 状态：**Android 客户端会请求位置权限**（Android 10 起是后台位置权限）。在同一个网络的
不同接入点之间移动不算接口变化，要等下一轮测速或空闲后的第一个连接才会发现。

探测用的是这个服务的拨号字段，所以和 `direct` 出站的连接走同一条路出设备；`detour`
见[拨号字段](#拨号字段)。在 Linux 上配合 `tun` 入站时，和 `direct` 一样需要设置
`auto_detect_interface`，否则探测连接会绕回 tun。

按默认值，一轮累计下载 25 秒（`download_count` × `download_time`，第一批失败时会试第二批），
流量多少取决于网速：默认的 `download_url` 会跳到跳转链接选中的文件。用移动数据时调小
`download_time`。

### 字段

#### ranges

要测速的候选网段：CIDR 或单个 IP。

为空时使用 CloudflareSpeedTest 的 `ip.txt`（Cloudflare 的 IPv4 网段）。

#### threads

延迟阶段同时探测的候选数量。为空时使用 `200`。对应 CloudflareSpeedTest 的 `-n`。

#### ping_times

延迟阶段每个候选 TCP 连接的次数。为空时使用 `4`。对应 CloudflareSpeedTest 的 `-t`。

#### max_delay

候选通过延迟阶段的平均延迟上限。为空时不限制。对应 CloudflareSpeedTest 的 `-tl`。

#### min_delay

平均延迟下限。为空时使用 `0`。对应 CloudflareSpeedTest 的 `-tll`。

#### max_loss_rate

候选丢包率的上限，取值 `0` 到 `1`。为空时使用 `1`（不过滤）。对应 CloudflareSpeedTest 的
`-tlr`。

#### download_disabled

跳过下载阶段，只按延迟排序。对应 CloudflareSpeedTest 的 `-dd`。

#### download_url

下载阶段的第一个地址。TCP 连接固定连到候选 IP 的 443 端口，所以地址必须是 443 端口的
HTTPS 地址，跳转目标也一样。

为空时使用 `https://cf.xiu2.xyz/url`。它是 CloudflareSpeedTest 的默认值（`-url`）：一个托管在
Cloudflare 上的第三方跳转链接，每次请求跳到一组公益测速地址之一。特意用非 Cloudflare 自家的
域名，是因为 Cloudflare 把一部分 IP 留给自家服务，这些 IP 能访问 `speed.cloudflare.com`，
但访问其他任何域名都返回 403。第一个请求用第三方域名，这些 IP 就通不过下载测速，不会被选中。

这个跳转链接只回应带 CloudflareSpeedTest User-Agent 的请求，本服务发的正是这种：换一个 UA
得到的是 Cloudflare 的拦截页，所以用浏览器或 curl 访问它判断不了是否可用。它背后的地址因地区
而异。如果每个候选的日志都是 `failed: HTTP 403 from cf.xiu2.xyz`，或者全都没通过，就把它换成
你信任的、由 Cloudflare 提供的
文件。`https://speed.cloudflare.com/__down?bytes=10485760` 不依赖跳转链接，但它是 Cloudflare
自家的域名，会让那些 IP 通过。

#### download_count

每批有多少个候选参加下载阶段：先测延迟最低的这一批，全部没通过时再测下一批。
为空时使用 `5`（CloudflareSpeedTest 默认是 10，对应 `-dn`）。用手机流量时可以调低。

#### download_time

每个候选最多下载多久。为空时使用 `5s`（CloudflareSpeedTest 默认是 10s，对应 `-dt`）。

#### min_speed

候选被选中所需的下载速度下限，单位 MB/s（1024×1024 字节）。为空时使用 `0`。对应
CloudflareSpeedTest 的 `-sl`。

#### interval

两轮测速之间的间隔。为空时使用 `1h`。

#### idle_timeout

所有 `cloudflare-best` 出站这么久没有流量后，停止定时测速。下一次连接会重新开始。为空时使用 `30m`。

#### auto_refresh_disabled

关闭所有自动测速：定时测速、网络接口变化后的重测，以及最优 IP 被丢弃后的重测。已有保存的
最优 IP 时，手动刷新之前不再测速；没有保存过时，启动后仍会测一次。

### 拨号字段

详见[拨号字段](/configuration/shared/dial/)。

探测连接用的是这些字段。设了 `detour` 时，探测连接就是那个出站的连接：走它的路由和
网卡绑定，它也会像记录自己的其它连接一样记录它们（用 `direct` 时，info 级别下每个探测
一条）。`detour` 在服务启动时初始化，和 DNS 传输一样，用不了的话启动就失败；和其它地方
一样，没有任何拨号字段的 `direct` 出站会被拒绝。请指向一个 direct 出站：测速要测的是
本机到 Cloudflare 的链路，经代理测到的就是代理的链路了。

不支持 `tcp_fast_open`：那样拨号在真正连接之前就返回了。
