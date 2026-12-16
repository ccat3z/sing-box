`cloudflare-best` 是本 fork 添加的出站。它把目标端口为 443 的 TCP 连接发给最优的 Cloudflare
边缘 IP，这个 IP 由后台按
[CloudflareSpeedTest](https://github.com/XIU2/CloudflareSpeedTest) 的方法做的测速选出来。
连接的内容不做改动，所以 TLS SNI 和 HTTP `Host` 仍是原来的站点。这就是「Cloudflare 优选」，
不需要另外跑一个程序。

### 结构

```json
{
  "type": "cloudflare-best",
  "tag": "cf-a",

  ... // 拨号字段
}
```

出站自己没有任何设置。测速属于 [cloudflare-best 服务](/configuration/service/cloudflare-best/)，
这个服务是必需的，所有 `cloudflare-best` 出站共用它：不管有几个，它们都改写到同一个最优 IP。

### 哪些连接会被改写

| 连接 | 发往 |
| ---- | ---- |
| TCP，目标端口 443，且已选出最优 IP | 最优 IP 的 443 端口 |
| TCP，目标端口 443，但还没选出最优 IP | 原始目标，与 `direct` 相同 |
| 其它端口的 TCP、UDP | 原始目标，与 `direct` 相同 |

!!! warning "只把 Cloudflare 托管的目标路由到这里"

    到达这个出站的 443 端口 TCP 连接都会被发往最优 IP，不管目标是什么。不是 Cloudflare 托管的
    目标经它出去是不通的。请用路由规则匹配 Cloudflare 托管的域名，其余流量交给别的出站。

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

### 拨号字段

详见[拨号字段](/configuration/shared/dial/)。

不支持 `detour`。
