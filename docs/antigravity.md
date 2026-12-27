# CodexRM Antigravity Agent

将已登录的 Google Antigravity CLI（`agy`）接入 CodexRM。Android 客户端和网页通过 CodexRM 与 Agent 加密配对。

- **模型和强度**：模型列表来自 AGY 当前账号的 ACP 选择器。Agent 将列表持久化缓存，无缓存时启动即查询，此后每 12 小时在后台刷新；刷新失败保留上次的列表并延后重试。探测不发送消息，结束后只用 AGY 原生命令删除本次创建、经核实无标题且没有任何步骤的会话。新建会话、续聊和同一会话换模型时，Agent 会在发送前应用并确认模型/强度。不可用的选择会报错，不会偷偷改用默认模型发送。成功的选择按会话保存。
- **Android 额度**：连接 Antigravity 设备后，聊天主界面任意非横向滚动区域向左滑，在起手位置弹出卡片（靠边时卡片内移）。先显示上次的设备缓存，没有缓存时显示加载状态。每次重连和左滑都会刷新；失败时保留上次数据。点卡片外或按返回关闭。
- **额度来源**：用同一 AGY 账号执行 `agy -p /usage --output-format json`，只转发模型组、时间窗口、剩余比例、重置时间和读取时间；不读取或上传登录令牌。AGY 版本必须支持只读的非交互 `/usage`。
- **图片**：Android 和网页可以单独发送图片，也可以附上文字。支持 PNG、JPEG、GIF、WebP，每条消息最多 10 张、合计 20 MiB。使用 CodexRM 现有的加密聊天图片上传；Agent 只读取已上传完成的图片，并将图片内容传给 AGY。需要 AGY 通过 ACP 声明支持图片输入；不支持时会报错，不会只发文字。
- **历史**：只读扫描 AGY 的 SQLite 会话文件，限制在固定工作区，支持活动 WAL 和分页；无标题且没有任何步骤的条目默认隐藏，保留已创建的空白分支，也不会批量删除旧会话；打开历史不启动 ACP，续聊或按消息分支时才连接原会话。旧版加密 `.pb` 不支持。图片在已加载的会话中可预览；从 AGY 历史重载时目前只还原文本。不提供远程文件管理或交互审批。
- **Token 统计**：侧栏工作区累计 Token 用量复用现有只读历史服务（`history.sock` 的 `usage` 命令），按固定工作区汇总本地 SQLite `steps.metadata` 中的未缓存输入、缓存输入和输出 Token，并计入归属于已校验根会话的子任务用量与归档用量。永久删除后不再计入；旧版历史服务或不可读时隐藏用量。

## 对话管理

建议使用支持 ACP `session/load`、`session/fork` 和 `agy conversations clean` 的 AGY。连接后可搜索历史、置顶、重命名、归档、恢复和查看关联分支。置顶、标题、归档、分支关系及模型偏好保存在 CodexRM 本地。网页和 Android 的功能入口有所不同。

- Android 在「工具」中选择「从当前进度创建分支」。长按用户消息可编辑原指令或重试，分支只继承该消息之前的历史，指令进入草稿，确认后才发送。选择首条消息时创建空白分支。
- 网页在「会话设置」中从当前进度创建分支，也可在回复下方选择「从此处创建分支」，保留该条回复。新分支复用工作区，可独立续聊。按消息分支时，Agent 会通过 ACP 回放定位原生消息并核对分支历史，无法确认时会报错。若创建后校验或连接失败，刷新列表确认结果再重试。
- Android 在对话菜单或「工具」里删除，网页在对话列表菜单中删除。永久删除前请先停止任务、处理排队消息，并关闭其他占用该会话的 AGY 客户端。Agent 在固定工作区校验根会话，按完整 ID 调用 AGY 清理并检查删除结果。原生清理会一并处理该会话的子任务和压缩前备份。独立分支和工作区文件保留。只想暂时隐藏对话时请选择归档。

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
3. 运行 `systemctl enable --now codexrm-agy-agent.service`。该服务以 `rmagent` 身份运行，只通过私有 Unix socket 访问 ACP、历史、删除服务、模型列表和额度；登录数据留在 `agyworker` 的私有目录。
4. 常驻服务就绪后，以 `rmagent` 身份，用服务相同的环境执行 `-pair`。默认中继示例：`runuser -u rmagent -- env CODEXRM_DATA_DIR=/var/lib/codexrm-agy-agent /opt/codexrm-agy-agent/codexrm-agy-agent -pair`。使用自定义中继时也传入相同的 `CODEXRM_SERVER_URL`。

### 已安装的 Linux 服务升级

更新 Agent 二进制和历史读取进程后，安装同包的 `codexrm-agy-delete.socket` 和 `codexrm-agy-delete@.service` 到 `/etc/systemd/system/`，将 `codexrm-agy-agent.service` 中的 `After` 和 `Requires` 同步到新版。自定义部署要保持 worker 的用户、HOME、工作区、历史目录和 AGY 路径一致，删除 worker 的 `ReadWritePaths` 需覆盖对应的 AGY 数据目录。运行 `systemctl daemon-reload` 并重启 `codexrm-agy-agent.service`。自定义删除 socket 可设置 `CODEXRM_DELETE_SOCKET`。原有历史 socket 继续只读，缺少删除服务时永久删除会失败。

### 迁移旧版 Linux 服务

已有同名 systemd 服务时不需要重装：保留现有环境和数据目录，停止服务，替换 Agent 二进制并按上面的升级步骤配置删除服务后再启动。ZIP 解压后请恢复 Linux 二进制的执行权限（`chmod +x codexrm-agy-agent`）。

先停止旧服务，避免新旧进程共用同一 Agent 身份或同时写 AGY 会话。不要覆盖或删除旧的 CodexRM 状态、AGY 登录和会话文件。保留原来的 `CODEXRM_DATA_DIR`（含 `agent.json`、加密授权和工作区元数据）和中继地址，已有配对才可继续使用。历史筛选按绝对工作区路径匹配，迁移时保留实际 `AGY_WORKSPACE`。旧 systemd 部署升级时需要新增 `codexrm-agy-models.socket` 和 `codexrm-agy-models@.service`，并让 Agent 依赖模型 socket。保留原服务账号和目录时，需在新单元中同步调整用户、路径和 socket 权限，也可通过 `AGY_SOCKET`、`CODEXRM_HISTORY_SOCKET`、`CODEXRM_MODELS_SOCKET`、`CODEXRM_QUOTA_SOCKET` 使用自定义 socket。独立额度 socket 必须与 ACP 使用同一个已登录 AGY 账号。

## 开发验证

`go test ./...` 包含 ACP 选择器、历史和额度解析测试。安装 Node.js 后默认使用当前检出的 `web/` 运行本地加密中继端到端测试。`-check-agent` 和 `-check-quota` 可在目标主机上单独验证模型列表与额度，不发送聊天提示。

## 手动下载包

在干净的提交上运行 `./build/scripts/package-antigravity.ps1`，生成 Windows/Linux amd64 ZIP，输出两包的 SHA-256。Linux 包包含安装器和 systemd 单元；包不含官方 `agy` 或任何登录数据。包通过自家主站 `/updates/` 提供单独的有版本直链，不参与普通 Agent 自动更新。

上线时，在已通过验证的主线提交运行 `./build/scripts/publish-antigravity.ps1`，或用 `-PackageDirectory` 指向已构建的 ZIP。脚本使用忽略的本地发布配置，经 SSH 暂存后通过公开 HTTPS 下载核对两个校验值；不覆盖已有版本，不修改更新清单。
