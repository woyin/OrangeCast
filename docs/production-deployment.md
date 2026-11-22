# OrangeCast 生产部署

> 与 `docs/deployment.md`（历史 Cloudflare 文档，不再使用）不同，本文是当前 Go 版本的生产部署说明。
> 可直接照做的部署流程（镜像/Compose/裸二进制、升级、备份恢复、排障）见 [`deploy/README.md`](deploy/README.md)。

## 数据目录（ADR-0010）

所有持久数据位于单一 `DATA_DIR`：

```
DATA_DIR/
├── cloudwisepod.db     # SQLite 数据库
├── evidence/           # 持久 EvidenceAudio（播放/引用只依赖它）
├── voice-notes/        # 私有录音（目录0700，文件0600，鉴权下载）
├── tmp/                # 下载/转码中间产物
└── backups/            # 备份输出目录（CLI 写入）
```

默认 `DATA_DIR=./data`；容器内为 `/app/data`（单一持久卷）。

## 环境变量

| 变量 | 必填 | 说明 |
|---|---|---|
| `SESSION_SECRET` | ✅ | 会话密钥，`openssl rand -hex 32` |
| `GROQ_API_KEY` | ✅ | 默认转录 Provider（ADR-0009） |
| `OPENAI_API_KEY` | 否 | 仅按单次任务显式授权时使用 |
| `POD_BASE_URL` / `POD_API_KEY` / `POD_MODEL` | 否 | 自动文章文本连接，三项齐全才可用；阶段模型配置见[README](../README.md#配置) |
| `VOICE_ASR_PROVIDER` / `VOICE_ASR_MODEL` | 否 | groq/openai音频转录选择；缺省沿用站内设置 |
| `VOICE_ASR_BASE_URL` / `VOICE_ASR_API_KEY` | 否 | 独立音频连接须成对配置，POD文本端点不能替代 |
| `DATA_DIR` | 否 | 统一数据目录（默认 `./data`） |
| `PORT` | 否 | 监听端口（默认 8080） |
| `PUBLIC_URL` | ✅（公网） | 公网 https URL；决定 Secure Cookie 与 Markdown Citation 链接 |
| `TRUSTED_PROXIES` | 否 | 受信任反向代理 CIDR，逗号分隔；仅这些来源的转发头被信任 |

| `TTS_MODEL` / `TTS_API_KEY` | 否 | Gemini TTS（Google AI Studio）的模型与密钥；两项都填才启用解说音轨 |
| `TTS_VOICE` | 否 | 解说默认音色（默认 `Kore`） |
| `TTS_STYLE` | 否 | 朗读风格（如 `calm and informative`），空为默认 |
| `TTS_BASE_URL` | 否 | 端点（自建代理时才改） |
| `TTS_TIMEOUT_SECONDS` | 否 | 单次合成超时（默认 120） |
## 解说音轨（Narration / Gemini TTS）

解说音轨由 Gemini TTS（Google AI Studio）合成，独立于 Groq/OpenAI 连接。未配置
`TTS_MODEL` / `TTS_API_KEY` 时 `Available()==false`，worker 自动跳过合成——原音播放与
全部学习功能不受影响，随时可以补配。

### 成本与调用次数

云端 TTS 按次计费并受 Google AI Studio 配额限制，因此：

- **每个来源默认只允许 1 次真实调用**（`TTS_MAX_CALLS_PER_SOURCE=1`）。这 1 次用于合成
  **本集总结语音**：当前知识卡片的标题 + 摘要 + 最多 5 条要点拼成口播稿，按 `TTS_MAX_CHARS`
  在句末截断。逐段高光解说与 DJ 清单脚本在该模式下不合成（把 `TTS_MAX_CALLS_PER_SOURCE`
  调大即可恢复）；任务结果记录 `summary_narration` 与 `tts_calls.limit/used/skipped_for_budget`。
- **不自动重试**：429/5xx/401 一律原样报错。响应丢失可能已经计费，由 Owner 核对后再显式重试。
- **单次请求预算**（`TTS_MAX_CHARS`，默认 600 字）：超出按句末截断，绝不拆成第二次请求。
- 成功合成写入 `narrations` 表并缓存文本指纹；重放与重试命中缓存，不再消耗调用。

### 实测规模

本地实测（`gemini-3.8-flash-lite-tts`，音色 `Kore`）：295 个汉字 → 64.8 秒、24kHz 单声道
WAV，约 4.5 字/秒。按此换算 600 字约 2 分钟。

### 预检与试听

```sh
orangecast tts-check                      # 仅预检：报告模型、音色、端点，不发请求
orangecast tts-check --output /tmp/a.wav  # 预检 + 真实合成试听（计 1 次调用）
```

### 更换音色或模型

设置 `TTS_VOICE`（如 `Kore`）与 `TTS_STYLE`（如 `calm and informative`）；模型必须是支持
语音输出的 Gemini TTS 型号。


## 反向代理

TLS 由 Caddy 或 Nginx 终止（ADR-0013：OrangeCast 不管理证书）。

- Caddy：见 [`docs/deploy/Caddyfile.example`](deploy/Caddyfile.example)
- Nginx：见 [`docs/deploy/nginx.example`](deploy/nginx.example)

公网部署必须设置 `PUBLIC_URL=https://cwp.example.com`，并把代理地址加入 `TRUSTED_PROXIES`（否则登录限流按错误 IP 计，Secure Cookie 也不会启用）。

## 手机录音与个人任务

手机通过实际HTTPS地址访问并授予麦克风权限；局域网HTTP地址不能当作已验收的录音部署。需要浏览器提供MediaRecorder，以及服务端ffmpeg/ffprobe。设置`PUBLIC_URL`并不能代替TLS反向代理。

原音、私人录音与生成的解说音轨分别保存。`voice-notes`不映射为公开静态目录，录音下载保留登录校验；私有文件纳入数据卷。环境配置改变后重启，旧任务冻结的模型或端点不匹配时需处理阻断，不会隐式改用别的连接。

新方向发现、文章更新和每周题目生成的自动开关独立且默认关闭。Owner在界面明确启用；暂停类别/方向仍在重启后保留。任务面板说明已知响应、未知结果、预算和恢复动作。停止运行任务不能保证供应商停止计费。

文本价格使用确切provider/model；音频价格使用每分钟美元分。有月预算而无确切音频估价时阻止调用；未知实际费用继续显示未知，不当作零。手机真机记录模板见[综合验收报告](acceptance/2026-10-personal-learning-v3.md)。

## Docker（单一持久卷）

```bash
# .env 填好 SESSION_SECRET / GROQ_API_KEY / PUBLIC_URL / TRUSTED_PROXIES
docker compose up -d
```

镜像/容器/卷均见 `docker-compose.yml`；`cwp-data` 一个卷承载全部数据。

## 备份与恢复（CLI）

```bash
# 备份（一致性 SQLite 快照 + EvidenceAudio + 明确保留的私有录音 + manifest）
./orangecast backup /backup/cwp-2026-08-01.tar.gz

# 恢复到全新目录（默认目标必须为空）
DATA_DIR=/new/instance ./orangecast restore /backup/cwp-2026-08-01.tar.gz

# 目标已有数据时显式覆盖
DATA_DIR=/new/instance ./orangecast restore /backup/cwp-2026-08-01.tar.gz --force
```

当前备份格式为v2，增加已保存且明确保留的私有录音，继续恢复v1。清单校验路径、长度及SHA256；恢复录音文件为0600。临时草稿录音不进入备份，草稿文字仍随数据库保存；缺失录音不制造可播放状态。校验失败不会污染目标目录。

备份数据库包含settings中的Provider API key，因此备份包是敏感文件；manifest不包含密钥，不能据此认为整个包不含密钥。使用私有权限及加密通道传输。SESSION_SECRET由新实例另行配置或生成。

升级前备份并先在独立目录恢复验证，再以新程序升级该副本。需要回退时恢复升级前完整备份及对应程序，旧程序不能直接读取0069结构。来源彻底删除会清理队列/问题/回顾关系并安排私人录音清理，已经发生的用量仍保留。

## 首次启动

1. 启动服务后访问 `/register` 认领唯一 Owner（ADR-0003）。
2. 添加 RSS / 上传音频 → 选择处理 → worker 自动完成转录与分析（ADR-0006）。
3. 处理后页面可播放 EvidenceAudio、搜索跳转、下载带 Citation 的 Markdown。

## 第四轮配置与离线运维

配置及使用说明见[第四轮配置示例](configuration-v4.example.md)和[第四轮使用说明](personal-learning-v4.md)。这些说明不代表真实模型质量或手机体验已通过。


仓库 Compose 从源码构建，但其 `environment` 当前只传入会话、Groq、OpenAI、公网和代理基础项。仅在宿主 `.env` 填入 `POD_*`、`VOICE_ASR_*` 或 `LEARNING_EMBEDDING_*` 不会自动把这些项送入容器。使用私有 Compose override 显式传入所需变量，或运行容器时用 `--env-file`；不要把密钥写入仓库或镜像。

```sh
docker build -t orangecast:local .
docker run -d --name orangecast --restart unless-stopped \
  --env-file .env -e DATA_DIR=/app/data \
  -p 127.0.0.1:8080:8080 -v "$(pwd)/data:/app/data" \
  orangecast:local
```

检查反向代理实际来源，设置对应 `TRUSTED_PROXIES`，不要信任全部公网。`PUBLIC_URL` 必须是实际 HTTPS URL，影响 Secure Cookie 和来源链接。参考 [Caddy](deploy/Caddyfile.example) 或 [Nginx](deploy/nginx.example) 配置，TLS 在代理终止。代理地址、证书和防火墙须按实际环境配置，不把示例域名当成已部署地址。

手机录音及离线 Service Worker 需要安全上下文；HTTPS 部署后仍需真实设备验证麦克风、后台播放、缓存配额及登录清理。scope `/` 只决定 SW 控制路径，动态认证页面不应被缓存。离线限制和撤回延迟见[使用说明](personal-learning-v4.md#离线听与学)。


### 第四轮升级与任务恢复


```sh
./orangecast backup /private/path/cwp-v2.tar.gz
DATA_DIR=/new/instance ./orangecast restore /private/path/cwp-v2.tar.gz
```

使用空目标目录；已有数据仅在明确接受覆盖时加 `--force`。先在隔离目录恢复，核对 manifest、文件校验、登录、来源和任务记录再切换服务。v2 兼容旧 v1，备份包括明确保留的私人录音；未保存录音、Narration、临时导出与浏览器离线副本不能据此恢复。

数据库设置可能包含模型密钥，备份包按敏感文件私有保存及加密传输，不作公开发布附件。恢复/重启更换离线 epoch，设备回网先核对并重新授权。已发生模型用量与未知远端状态保留，重启不意味着免费重发。不能在恢复后让过期、撤回、停止或已知响应任务重新调用付费模型。

## 运行核对与未验项

验证服务能登录，数据目录写入正常，启动无迁移错误；在 `/automation` 查看任务恢复和费用状态。不要为健康检查自动触发生成、ASR 或 embedding。模型连接和费用另行明确测试，记录实际调用及结果。质量 CLI 的 `--run` 同样经过持久阶段预算准入、派发 CAS 锁及月度 receipt 幂等记账；已知响应恢复零新调用，未知不得伪记零或自动重发。数据库迁移包含 0088 理解关系和 0089 doc_key 索引；索引优化后仍未满足语义冷性能门槛，保持 FTS 可用、语义关闭。

仓库工程测试与部署验收分别记录。当前本说明没有执行公网部署、升级已有生产数据库、真实 Provider 质量评测或实体手机测试；按[验证记录](superpowers/plans/2026-10-01-personal-learning-and-knowledge-articles-v4-validation.md)和[手机验收表](acceptance/2026-10-02-v4-offline-mobile.md)补充实际证据后才能声明相应通过。
