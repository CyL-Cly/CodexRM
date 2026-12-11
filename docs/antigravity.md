# CodexRM Antigravity Agent

将已登录的 Google Antigravity CLI（`agy`）接入 CodexRM。Android 和网页通过 CodexRM 加密配对连接，不需要 QQ 账号、机器人凭据或 QQ 网关。

- **模型和强度**：模型列表来自 AGY 当前账号的 ACP 选择器。Agent 将列表持久化缓存，无缓存时启动即查询，此后每 12 小时在后台刷新；刷新失败保留上次的列表并延后重试。探测不发送消息，结束后只用 AGY 原生命令删除本次创建、经核实无标题且没有任何步骤的会话。新建会话、续聊和同一会话换模型时，Agent 会在发送前应用并确认模型/强度。不可用的选择会报错，不会偷偷改用默认模型发送。成功的选择按会话保存。
- **Android 额度**：连接 Antigravity 设备后，聊天主界面任意非横向滚动区域向左滑，在起手位置弹出卡片（靠边时卡片内移）。先显示上次的设备缓存，没有缓存时显示加载状态。每次重连和左滑都会刷新；失败时保留上次数据。点卡片外或按返回关闭。
- **额度来源**：用同一 AGY 账号执行 `agy -p /usage --output-format json`，只转发模型组、时间窗口、剩余比例、重置时间和读取时间；不读取或上传登录令牌。AGY 版本必须支持只读的非交互 `/usage`。
- **图片**：Android 和网页可以单独发送图片，也可以附上文字。支持 PNG、JPEG、GIF、WebP，每条消息最多 10 张、合计 20 MiB。使用 CodexRM 现有的加密聊天图片上传；Agent 只读取已上传完成的图片，并将图片内容传给 AGY。需要 AGY 通过 ACP 声明支持图片输入；不支持时会报错，不会只发文字。
- **历史**：只读扫描 AGY 的 SQLite 会话文件，限制在固定工作区，支持活动 WAL 和分页；无标题且没有任何步骤的条目不会显示，也不会批量删除旧会话；打开历史不启动 ACP，发消息续聊才恢复原会话。旧版加密 `.pb` 不支持。图片在已加载的会话中可预览；从 AGY 历史重载时目前只还原文本。不提供远程文件管理或交互审批。

## 直接运行

安装官方 `agy`，用计划运行 Agent 的系统账号先登录。可直接解压主站提供的 Windows x64 下载包；从源码构建时，在仓库根目录运行 `./build/scripts/build.ps1 -Target Antigravity`，二进制在 `build/bin/`。在解压目录或 `build/bin/` 运行：

```powershell
$env:AGY_WORKSPACE = 'C:\work\agy'
$env:CODEXRM_DATA_DIR = "$env:LOCALAPPDATA\codexrm-agy-agent"
.\codexrm-agy-agent.exe -check-agent
.\codexrm-agy-agent.exe -check-quota
.\codexrm-agy-agent.exe
```

新开本地终端，**用同一个系统账号、同一 `CODEXRM_DATA_DIR` 和同一 `CODEXRM_SERVER_URL`** 执行 `codexrm-agy-agent -pair`。首次安装请等常驻 Agent 完成注册再生成配对；用 Android 扫终端二维码，或把终端给出的地址与配对码填入网页。配对码能授权访问该设备，不要发送到公共聊天或放进日志。

可选配置：`AGY_BIN` 指定官方可执行文件，`CODEXRM_SERVER_URL` 指定支持加密配对的中继。自建中继需要注册密钥时可设 `CODEXRM_ENROLLMENT_KEY`。默认走 `agy acp --sandbox`，不自动同意 AGY 权限请求。`AGY_HISTORY_DIR` 可指定历史数据目录；默认查找 `~/.gemini/antigravity/conversations`，不存在则用 `~/.gemini/antigravity-cli/conversations`。

## Debian / systemd

1. 将 Linux 构建产物和官方 `agy` 上传，用 root 运行 `sh deploy/antigravity/install-debian.sh /path/to/codexrm-agy-agent /path/to/agy`。安装器拒绝覆盖已有安装，不会自动启动服务。
2. 切换到 `/var/lib/codexrm-agy/workspace`，以 `agyworker` 身份登录 AGY，例如 `runuser -u agyworker -- env HOME=/var/lib/codexrm-agy /opt/codexrm-agy-agent/agy`。如需更换中继，先改 `/etc/codexrm-agy-agent/agent.env`。
3. 运行 `systemctl enable --now codexrm-agy-agent.service`。该服务以 `rmagent` 身份运行，只通过私有 Unix socket 访问 ACP、历史、模型列表和额度；登录数据留在 `agyworker` 的私有目录。
4. 常驻服务就绪后，以 `rmagent` 身份，用服务相同的环境执行 `-pair`。默认中继示例：`runuser -u rmagent -- env CODEXRM_DATA_DIR=/var/lib/codexrm-agy-agent /opt/codexrm-agy-agent/codexrm-agy-agent -pair`。使用自定义中继时也传入相同的 `CODEXRM_SERVER_URL`。

### 从原 QQ 桥接部署迁移

已有同名 systemd 服务时不需要重装：保留现有环境和数据目录，停止服务，只替换 `/opt/codexrm-agy-agent/codexrm-agy-agent`，再启动服务。ZIP 解压后请恢复 Linux 二进制的执行权限（`chmod +x codexrm-agy-agent`）。

先停止旧桥接服务，避免新旧进程共用同一 Agent 身份或同时写 AGY 会话。不要覆盖或删除旧的 CodexRM 状态、AGY 登录和会话文件。保留原来的 `CODEXRM_DATA_DIR`（含 `agent.json`、加密授权和工作区元数据）和中继地址，已有配对才可继续使用。历史筛选按绝对工作区路径匹配，迁移时保留实际 `AGY_WORKSPACE`；旧 systemd 部署升级时需要新增 `codexrm-agy-models.socket` 和 `codexrm-agy-models@.service`，并让 Agent 依赖模型 socket。保留原服务账号和目录时，需在新单元中同步调整用户、路径和 socket 权限，也可通过 `AGY_SOCKET`、`CODEXRM_HISTORY_SOCKET`、`CODEXRM_MODELS_SOCKET`、`CODEXRM_QUOTA_SOCKET` 使用自定义 socket。独立额度 socket 必须与 ACP 使用同一个已登录 AGY 账号。

## 开发验证

`go test ./...` 包含 ACP 选择器、历史和额度解析测试。安装 Node.js 后默认使用当前检出的 `web/` 运行本地加密中继端到端测试。`-check-agent` 和 `-check-quota` 可在目标主机上单独验证模型列表与额度，不发送聊天提示。

## 手动下载包

在干净的提交上运行 `./build/scripts/package-antigravity.ps1`，生成 Windows/Linux amd64 ZIP，输出两包的 SHA-256。Linux 包包含安装器和 systemd 单元；包不含官方 `agy` 或任何登录数据。包通过自家主站 `/updates/` 提供单独的有版本直链，不参与普通 Agent 自动更新。

上线时，在已通过验证的主线提交运行 `./build/scripts/publish-antigravity.ps1`，或用 `-PackageDirectory` 指向已构建的 ZIP。脚本使用忽略的本地发布配置，经 SSH 暂存后通过公开 HTTPS 下载核对两个校验值；不覆盖已有版本，不修改更新清单。
