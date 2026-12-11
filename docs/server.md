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
