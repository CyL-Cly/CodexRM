# CodexRM Server

中继、配对和认证、Web/PWA、Linux Server 更新器及 STUN 服务。`protocol/`、`p2p/`、`securechannel/`、`release/` 和 `updater/` 是 Agent 与 Android 共用的 Go 包；`server/` 也供 Agent 本机中继使用。所有组件从当前主仓库检出构建。

网页聊天支持 Markdown 表格、带语法高亮和独立复制按钮的代码块，以及 LaTeX 公式（行内用 `$…$` 或 `\(…\)`；独立公式用 `$$…$$` 或 `\[…\]`）。渲染模块随 Server 打包，不依赖第三方 CDN。修改 `build/chat-markdown/render.mjs` 后，运行 `npm --prefix build/chat-markdown ci` 和 `npm --prefix build/chat-markdown run build` 重新生成模块。

## 开发

```sh
go test ./...
node --test web/*.test.mjs
bash build/scripts/test-install-server.sh  # Linux

go run ./cmd/codexrm-server --addr 127.0.0.1:8080 --web ./web
```

Web 从 `web/` 提供，不需要 npm 构建。工作区沿用 Android 端的深浅配色、三段式磨砂顶栏、聊天气泡和胶囊输入区；桌面保留可拖动的侧栏，窄屏的设备切换和主题设置收在顶栏 `⋮` 中。可选的 HiUI 状态页见[开发说明](https://github.com/CyL-Cly/CodexRM#hiui-服务状态页)。Linux 安装脚本在 `build/scripts/install-server.sh`，systemd、Nginx 和 STUN 配置在 `deploy/`。正式更新前在 `release/server.go` 递增 Server 版本号和版本码。

网页/PWA 的前端更新由用户点击确认。对话生成中也可以更新，更新后会重连并尝试打开原会话，保留文本草稿；只有消息正在发送、尚未确认时需要稍等。这不会重启电脑 Agent。

参见[主仓库构建与发布说明](../README.md#源码与发布)。

## 排查公网直连

在 RM 的 `p2p end` 日志里，`agent_cands` 和 `client_cands` 是两端上报的公网候选数量，`agent_forwarded` 和 `client_forwarded` 是 RM 校验后实际转发的公网候选数量。局域网地址单独处理。已建立的持久直连脱离中继时，RM 记录 `outcome=active reason=relay_detached`，表示协商成功。此时 `dur_ms` 只统计 RM 跟踪这次协商的时长。

如果反复出现 `client_cands` 大于零、`client_forwarded=0` 和 `passive=true`，手机可能通过不同出口访问 WebSocket 和 UDP。此时 Agent 只能等手机主动发来通过会话校验的探测包。先检查 HTTPS 反向代理传递的来源地址，再检查 UDP 验证服务。仅凭 `passive_timeout` 无法判断是哪一段网络丢包。

已配置业务 STUN 的 RM 可以启用 UDP 地址验证。下面的 systemd 示例使用文档保留地址，部署前需把 `203.0.113.10:3479` 换成实际可从公网访问的 UDP 地址和端口。

```ini
[Service]
Environment=CODEXRM_P2P_VERIFY_LISTEN=0.0.0.0:3479
Environment=CODEXRM_P2P_VERIFY_PUBLIC=203.0.113.10:3479
```

两项地址必须使用同一 IP 协议族。若 RM 位于 NAT 后，公网 UDP 端口需映射到监听端口。单台 RM 可使用进程自动生成的临时密钥。启用后，用不同出口的配对设备复测，检查转发数量和 `active` 记录。验证回执只证明该 UDP 地址属于本次会话，公网直连仍取决于双方的 NAT 和防火墙。
