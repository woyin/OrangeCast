# OrangeCast

> 单 Owner、自托管的播客学习与知识文章工作空间。

把播客与文档转化为可回听、可检索的学习重点与个人笔记，再自动发现选题、写作与审校知识文章。需要承担个人主张和制作发布包时，继续使用现有创作工作台。

---

## 核心能力

### 内容处理

- **RSS 订阅 + 批量入队**：订阅播客 feed，30 分钟自动拉取新单集；单集列表页勾选多集一键批量入队
- **链接导入**：粘贴直接音频地址，或 YouTube、小宇宙、B 站、SoundCloud 链接（yt-dlp 仅对白名单站点开放），下载后走同一条处理流水线
- **音频上传**：mp3/m4a/wav，每个 Source 持久保存标准化 EvidenceAudio（SHA256 校验）
- **AI 转录**：默认 Groq `whisper-large-v3`，带稳定 Segment ID 的逐句时间戳；也可指向自托管的 Whisper 服务（见下方“本地转录”）
- **知识卡片**：不可变 ArtifactVersion；摘要/要点/章节/金句全部携带真实 Citation；金句逐字校验
- **高光片段（AI DJ）**：AI 自动选出最值得听的高光区间，播放清单页面（AI 解说音轨 Narration + 原音区间交替播放；Narration 由 Gemini TTS 合成，按次计费并受季度配额限制，默认每集 1 次调用）
- **片段音频下载**：每个高光按程序计算的真实区间从 EvidenceAudio 切出 MP3/WAV，按源音频 SHA256 缓存，可单独播放与保存（/api/clip/…）
- **练习问题**：从真实转录片段生成可自我检验的问题（挂 Citation），提示标为 AI 生成、非原文；先自己回答再展开
- **对齐译文**：按 Segment 对齐翻译转录稿，属 CitedDerivative，不覆盖原语言；未译片段保留原文并标注
- **结构导图**：以知识卡片的章节为骨架、要点为分支，节点时间由 Citation 解析，不新增原文以外内容

### 知识管理

- **订阅迁移**：导入其他播客客户端导出的 OPML 清单，已存在的跳过、失败逐条报告；导入不开启自动处理
- **全局素材 Inbox**：所有 Source 的 KeyPoint 聚合在一处，支持筛选、批量状态、全文与本地向量混合搜索
- **标注 / 收藏 / 集合**：对任意 Citation 加个人标注、收藏、归入跨 Source 主题集合
- **知识图谱**：KeyPoint 粒度的力导向可视化——同一集合的要点成簇，文本相似度建议跨 Episode 关联
- **版本历史**：查看 Transcript / KnowledgeCard 的全部不可变版本，一键回退

### 自动知识文章

- **存量素材选题**：从已就绪重点、来源笔记和个人反思中寻找文章方向；支持单集、上传与文档。
- **自动成稿**：一次触发后后台选题、写作、独立审校，必要时最多修订一次；关闭页面后继续。
- **明确归因**：来源整理、个人笔记与 AI 综合分开显示，来源链接由程序生成；不自动承担个人主张。
- **可控自动化**：`/knowledge-articles` 可立即生成或开启后台自动生成；默认每天最多一篇，素材更新等待30分钟。
- **独立 AI 配置**：读取 `.env` 的 `POD_BASE_URL`、`POD_API_KEY`、`POD_MODEL`，不会覆盖转录和学习模型。
- **恢复与导出**：同一输入复用结果、按阶段恢复、失败可重试；通过审校的文章可下载 Markdown。

### 个人听学与回顾

- **连续收听**。主要学习页面切换保留播放。原音与 DJ 分别保存进度。播放器支持倍速、±15 秒、睡眠定时和媒体控制。原音进度条显示节目章节、AI 章节、片段和笔记。
- **随听片段（Snip）**。从来源页或底部播放器保存当前附近的整句，也可以选中连续转录句后保存。在「片段」页调整边界、编辑备注与标签、试听或下载原音，或加入每日短回顾。底部播放器可以开启系统下一曲键保存片段。
- **随听笔记**：自动捕获来源快照与位置，区分来源笔记和我的理解，保留修订与冲突草稿。
- **统一搜索与首页**：优先继续听、最近笔记、新文章和待处理，统一找回原文、文档、重点与文章段落。
- **多方向文章**：从新材料召回历史笔记，分别保存候选、选材、修订与审校；工作稿保留旧通过版。
- **学习问题**：明确记录问题、目标与进展，确认材料关联，围绕当时的问题版本生成文章。
- **文章增量更新**：新材料形成更新提案，接受后修订同一篇文章，旧通过版继续可读。
- **私有语音笔记**：冻结实际播放位置，录音转成独立建议；编辑不会被转写覆盖，明确保存才成为笔记。
- **每日与每周回顾**。每周生成最多 5 道题。将片段或练习题加入每日短回顾时复用已有内容，无需重新生成。连续自评为「能解释」时，间隔依次为 7、14、30、60、120 个日历日。「需要再看」安排在 1 日后，「部分理解」安排在 3 日后。
- **任务与成本**：查看冻结模型、材料和费用状态，持久暂停类别/方向、停止任务及调整排队优先级。

详见[第三轮使用说明](docs/personal-learning-v3.md)、[开发与验证记录](docs/superpowers/plans/2026-10-01-personal-learning-and-knowledge-articles-v3-validation.md)和[综合验收报告](docs/acceptance/2026-10-personal-learning-v3.md)。真实个人笔记质量与手机后台体验仍待验证。

第四轮入口与边界见[第四轮使用说明](docs/personal-learning-v4.md)、[配置示例](docs/configuration-v4.example.md)及[生产部署指南](docs/production-deployment.md)。语义准入、真实模型质量和实体手机体验分别验收，不以文档或工程测试替代。

### 内容生产

- **跨集选题**：Theme 组织支持、补充与冲突材料；Scout 生成并去重候选提案
- **可审核 Brief**：Curator 从 Owner 接受的提案中选材，Owner 确认后才授权付费写作
- **证据门禁**：Writer 输出 EvidenceMap；独立 EvidenceReviewer 与 StyleEditor 都完成后才可生成发布包
- **公众号发布包**：富文本、Markdown、纯文本、候选标题、摘要、推荐语、封面文案与可下载封面
- **费用治理**：角色级 Provider/模型、Owner 维护的价格表、月度/单篇预算和不可变用量审计
- **一等文档 Source**：网页快照、粘贴文本与 PDF，支持稳定 Citation、知识卡片、搜索和版本历史

### 检索与播放

- **分段级全文搜索**：FTS5 命中返回实际 Transcript Segment 与时间范围，直接跳转到 EvidenceAudio 对应位置
- **播放器联动**。点击转录句、章节、金句或导图节点可定位原音。`?t=` 和 `#seg-` 支持直接跳转。来源页可切换原文、译文、双语对照。当前版本缺译的段落会显示原文并标注。
- **问我的库**：跨所有来源提问（`/ask`）。先召回相关原文片段，只让问答模型依据这些片段作答，并附带可跳转的原文依据；来源标记为“仅本地/限定供应商”时不会外发，模型没引用可核验片段时明确拒答
- **证据问答（EvidenceQA）**：查证型，只使用模型实际引用的 Segment；无可靠引用明确拒答（CitedDerivative，挂 Citation）
- **复述讲解（Paraphrase）**：在任意片段上触发"重讲"，AI 用别的话重新讲解（GeneratedDerivative，挂 Reference，标为非原文）；同锚点保留最近 3 次
- **学习对话（StudyChat）**：围绕本期内容多轮自由提问；硬约束一"无 Reference 不生成"+ 硬约束二"ReferenceCheck 主题锚定校验"防止脱稿；按会话（StudySession）保存
- **同步到笔记工具**。在来源页「更多操作」先预览具体目标的内容，再推送高光和个人笔记到 Readwise、写入 Obsidian vault，或在 Notion 数据库新建页面。
- **Markdown 下载**：确定性 Obsidian Markdown；证据块（CitedDerivative）带 Citation 链接（?t=），AI 讲解块（GeneratedDerivative）带 Reference 链接（?ref=），视觉区分；可一键下载"仅证据"或"含 AI 讲解"

- **播客发现与原始信息**。从订阅页按关键词查找公开目录，或填写 RSS、小宇宙链接。来源页可查看保留的节目简介、原始链接和封面。
- **安装到设备**。在支持安装的浏览器使用 HTTPS 或本机地址打开 OrangeCast，即可从浏览器菜单安装。离线内容仍由设备上的离线设置管理。

### 本地语义向量维护

新写入的语义向量使用紧凑格式。升级后的程序可读取旧向量。要为已有索引转换存储格式，可对配置指向的本地数据库运行 `orangecast reencode-embeddings --limit 500`。每次处理一批并显示剩余条数。该命令无需重新请求模型。质量报告绑定当前向量格式和索引状态。报告失效时，应用继续使用全文检索，直到新版索引重新通过准入。

### 可靠性与安全

- **可恢复任务队列**：SQLite 持久化，租约 + 心跳，进程重启自动恢复
- **处理进度**：全局进度页，5 秒自动轮询，显示正在处理 + 排队中 + 最近完成
- **备份/恢复**：`orangecast backup|restore` 一致性备份包（manifest + SHA256），可在全新实例恢复；`scripts/export.sh` / `scripts/remote-setup.sh` 一键跨机器迁移
- **公网安全**：CSRF、登录限流、可信代理 + Secure Cookie、SSRF 防护（逐跳重定向校验 + 私网拦截）

---

## 快速开始

### 前置依赖

- Go 1.25+
- ffmpeg 和 ffprobe（原音处理、长音频分块转录和片段导出）
- Groq API key（https://console.groq.com/keys）
- Gemini TTS 凭证（可选，仅 Narration 解说音轨需要；未配置 `TTS_MODEL`/`TTS_API_KEY` 时 Narration 自动跳过、不影响其他功能）

直接启动二进制也会读取当前目录 `.env`（已有进程环境变量优先）。`POD_*` 必须三项同时填写；已有月预算时，需要在内容工作台的模型价格表中登记 `pod` Provider 对应模型的价格。

### MCP：让 AI 客户端读取你的资料库（只读）

`orangecast mcp` 在 stdin/stdout 上提供 MCP 服务，工具均为只读，且不调用任何外部模型：

| 工具 | 作用 |
|---|---|
| `search_library` | 全文检索资料库，返回命中的原文片段、所属来源与可跳转链接 |
| `get_source` | 读取一个来源的知识卡片（摘要、要点、金句、提及物与标签） |
| `list_snips` | 列出你在收听时保存的片段（Snip） |
| `get_transcript_segments` | 按可选时间范围读取来源的逐字转录片段与说话人标签 |
| `list_notes` | 列出个人笔记（区分忠实原文的来源笔记与个人理解） |
| `list_questions` | 列出正在探索的学习问题及目标与状态 |

以只读方式打开数据库，可与运行中的服务同时使用。以 Claude Desktop 为例，Docker 部署写入配置：

```json
{ "mcpServers": { "orangecast": { "command": "docker", "args": ["exec", "-i", "orangecast", "/app/orangecast", "mcp"] } } }
```

直接用二进制时，把 `command` 换成 `orangecast`、`args` 换成 `["mcp"]`，并设置与服务相同的 `DB_PATH_DIR`（或 `DATA_DIR`）与 `PUBLIC_URL`。

### 本地转录（可选，不依赖云端）

转录走 OpenAI 兼容的 `POST {base}/audio/transcriptions`（`response_format=verbose_json`，需要返回带 `start`/`end`/`text` 的 `segments`）。
自托管 Whisper 服务只要实现这个接口，就可以替代 Groq：

1. 自行启动一个这样的服务（例如 speaches / faster-whisper-server、whisper.cpp 的 OpenAI 兼容模式）。
2. 在“设置 → Provider 配置”里把 Groq 的 Base URL 改成该服务地址（如 `http://host.docker.internal:8000/v1`），API Key 留空。
3. 在“任务模型”里把“转录”的 Model 改成该服务的模型名。

节目转录需要带起止时间的分段。使用 OpenAI 时，默认模型为 `whisper-1`。个人语音笔记可使用只返回文本的模型。

如果转录服务提供 `speaker` 标签，可在来源页确认说话人姓名。姓名只用于该转录版本。长音频独立保留播放用原音。分块中断后复用已保存的结果。供应商响应未知时，来源页会提示显式重试，已确认的分块继续复用。

自托管端点不产生远端费用；但任务与成本页仍按 Groq 的规则记账，费用状态显示为“未知”而不是 0。**未验证：** 本项目的测试用模拟服务器覆盖了请求与解析，没有对接过真实的本地 Whisper 服务；不同实现对 `segments` 字段的支持程度不一，换服务后请先处理一集短音频确认。

### 本地运行

```bash
# 1. 配置环境变量
cp .env.example .env
# 填入 SESSION_SECRET（openssl rand -hex 32）和 GROQ_API_KEY

# 2. 启动
set -a; source .env; set +a
go run ./cmd/orangecast

# 3. 访问 http://localhost:8080/register 认领唯一 Owner
```

认领后注册永久关闭。后续用 `/login` 登录。

### Docker 部署（VPS 推荐）

完整部署手册（镜像/Compose/裸二进制、升级、备份恢复、排障）见 [`docs/deploy/README.md`](docs/deploy/README.md)。

```bash
docker pull ghcr.io/woyin/orangecast:latest
docker run -d --name orangecast --restart unless-stopped \
  -p 8080:8080 \
  -e SESSION_SECRET="$(openssl rand -hex 32)" \
  -e GROQ_API_KEY="你的 Groq API Key" \
  -e PUBLIC_URL="https://cwp.example.com" \
  -v orangecast-data:/app/data \
  ghcr.io/woyin/orangecast:latest
```

`/app/data` 单一持久卷承载全部数据（数据库 + EvidenceAudio + 私有录音 + 临时文件 + 备份）。

```bash
# 或用 Compose 从源码构建
docker compose up -d
```

---

## 配置

| 变量 | 必填 | 说明 | 默认 |
|---|---|---|---|
| `SESSION_SECRET` | ✅ | 会话密钥，`openssl rand -hex 32` | — |
| `GROQ_API_KEY` | ✅ | Groq API key（默认转录 Provider） | — |
| `POD_BASE_URL` | 否 | 自动知识文章的 OpenAI 兼容基础地址（含 `/v1` 等路径） | — |
| `POD_API_KEY` | 否 | 自动知识文章的独立密钥 | — |
| `POD_MODEL` | 否 | 自动知识文章使用的文本模型 | — |
| `POD_REVIEW_MODEL` | 否 | 独立审校模型，使用同一POD连接 | `POD_MODEL` |
| `POD_DISCOVERY_MODEL` | 否 | 发现选题模型 | `POD_MODEL` |
| `POD_SELECTION_MODEL` | 否 | 检索后选材模型 | `POD_MODEL` |
| `POD_WRITE_MODEL` | 否 | 写作及定向修订模型 | `POD_MODEL` |
| `POD_LEARNING_REVIEW_MODEL` | 否 | 学习回顾模型 | `POD_MODEL` |
| `VOICE_ASR_PROVIDER` / `VOICE_ASR_MODEL` | 否 | 个人语音转录选择；支持 groq/openai，未设沿用站内转录配置 | 站内转录配置 |
| `VOICE_ASR_BASE_URL` / `VOICE_ASR_API_KEY` | 否 | 独立音频连接，成对填写，不能复用 POD 文本端点 | — |
| `OPENAI_API_KEY` | 否 | OpenAI key；仅按单次任务显式授权使用 | — |
| `PORT` | 否 | 监听端口 | 8080 |
| `DATA_DIR` | 否 | 统一数据目录（DB/evidence/voice-notes/tmp/backups） | ./data |
| `PUBLIC_URL` | 否 | 公网 URL；决定 Secure Cookie 与 Citation 链接 | http://localhost:8080 |
| `TRUSTED_PROXIES` | 否 | 受信任反向代理 CIDR，逗号分隔 | 空（只信直连） |
| `NARRATION_DIR` | 否 | Narration 解说音轨目录（独立于 evidence，不进备份） | `$DATA_DIR/narrations` |
| `CLIP_DIR` | 否 | 高光片段音频目录（按源音频 SHA256 缓存，可用 ffmpeg 重建） | `$DATA_DIR/clips` |
| `NOTIFY_WEBHOOK_URL` | 否 | 来源处理完成后向该地址 POST JSON：`{event:"source.processed", title, summary, url}` | — |
| `TELEGRAM_BOT_TOKEN` / `TELEGRAM_CHAT_ID` | 否 | 两项都填时，处理完成后发一条 Telegram 消息（标题、摘要、链接） | — |
| `READWISE_TOKEN` | 否 | Readwise API token；填写后来源页可推送金句、要点、Snip 与个人笔记到 Readwise | — |
| `OBSIDIAN_EXPORT_DIR` | 否 | Obsidian vault 内的导出目录；填写后来源页出现“写入 Obsidian vault”（Docker 需挂载 vault，见 docker-compose.yml） | — |
| `NOTION_TOKEN` / `NOTION_DATABASE_ID` | 否 | 两项都填时，来源页支持将摘要、要点、金句、Snip 与个人笔记推送到 Notion 数据库 | — |
| `YTDLP_BINARY` | 否 | 链接导入用的 yt-dlp 路径（YouTube、小宇宙、B 站、SoundCloud；Docker 镜像已内置） | `yt-dlp`（PATH 查找） |
| `TTS_MODEL` / `TTS_API_KEY` | 否 | Gemini TTS（Google AI Studio）的模型与密钥；两项都填才启用解说音轨 | 空 |
| `TTS_VOICE` | 否 | 解说默认音色 | `Kore` |
| `TTS_STYLE` | 否 | 朗读风格（如 `calm and informative`），空为默认 | 空 |
| `TTS_BASE_URL` | 否 | 端点（自建代理时才改） | `https://generativelanguage.googleapis.com` |
| `TTS_TIMEOUT_SECONDS` | 否 | 单次合成超时秒数 | 120 |
| `TTS_MAX_CHARS` | 否 | 单次请求字符预算；超出按句末截断，不拆成第二次请求 | 600 |
| `TTS_MAX_CALLS_PER_SOURCE` | 否 | 每个来源允许的真实调用次数（云端按次计费） | 1 |

未配置 `TTS_MODEL`/`TTS_API_KEY` 时解说音轨自动跳过、不影响原音。预检（不发请求、不计费）与短句试听（1 次真实调用）：

```sh
orangecast tts-check                     # 仅预检：报告模型、音色、端点
orangecast tts-check --output /tmp/a.wav # 预检 + 真实合成试听（计 1 次调用）
```

云端 TTS 按次计费并受配额限制，因此每个来源默认只允许 1 次真实调用（`TTS_MAX_CALLS_PER_SOURCE`）。在这 1 次里合成的是**本集总结语音**：取当前知识卡片的标题、摘要与最多 5 条要点拼成一段口播稿，按 `TTS_MAX_CHARS`（默认 600 字）在句末截断。逐段高光解说与 DJ 清单脚本在该模式下不再合成，任务结果记录 `summary_narration` 与 `tts_calls.limit/used/skipped_for_budget`；失败不会自动重试，避免重复消耗。把 `TTS_MAX_CALLS_PER_SOURCE` 调大即可恢复逐段解说。

---

## 备份与恢复

```bash
# 备份（一致性快照 + 证据音频 + 明确保留的私人录音 + manifest）
./orangecast backup /path/backup.tar.gz

# 恢复到全新目录
DATA_DIR=/new/instance ./orangecast restore /path/backup.tar.gz

# 目标已有数据时显式覆盖
DATA_DIR=/new/instance ./orangecast restore /path/backup.tar.gz --force
```

新备份为 v2，包含已保存笔记且明确保留的私人录音，恢复仍兼容旧 v1。恢复校验数据库及音频的长度、SHA256和清单路径，私有录音保持0600权限。临时未保存录音不进入长期备份；恢复后文字与历史锚点仍在，缺失音频明确提示。Narration音轨仍不进入备份。

### 跨机器迁移

```bash
# 本机导出（时间戳命名 + chmod 600 + 打印 SHA256）
SESSION_SECRET=<密钥> ./scripts/export.sh ~/backups/cloudwisepod

# 传输（加密通道）后，新机器上：
git clone git@github.com:woyin/OrangeCast.git && cd OrangeCast
./scripts/remote-setup.sh --backup ~/cloudwisepod-YYYYMMDD-HHMMSS.tar.gz
```

`remote-setup.sh` 一条命令完成：编译 → 恢复备份 → 生成并持久化 `SESSION_SECRET`（`DATA_DIR/.session-secret`，0600，重启不失效）→ 启动服务。已有数据库时拒绝覆盖，需 `--force-restore`；`--port` 指定端口（默认 8080）。

**安全注意**：备份包内的 `settings` 表包含 Provider API key 明文（数据库快照的一部分，恢复后新实例直接可用、无需重配）。因此备份包是敏感文件——只能经加密通道（scp / AirDrop / 加密U盘）传输，不要经网盘明文、聊天工具或邮件发送；用完即删。

---

## 架构

```
cmd/orangecast/        入口（serve / backup / restore）
internal/
  config/                环境变量 + DATA_DIR 布局
  store/                 SQLite + FTS5 + 迁移系统 + 全部仓储
    migrations/          有序 SQL 迁移
  auth/                  argon2id 密码 + cookie session + CSRF + 限流
  models/                领域类型
  provider/              Groq/OpenAI 实现 + Citation 校验 + Highlight
  rss/                   gofeed 解析 + SSRF 防护 + cron
  queue/                 SQLite 持久 worker + lease/heartbeat + ffmpeg 转码
  server/                html/template SSR + 原生 JS + REST API
  safehttp/              共享 SSRF 防护 HTTP 客户端
  backup/                一致性备份/恢复（tar.gz + manifest）
  markdown/              确定性 Obsidian Markdown 渲染
  evalset/               KnowledgeCard 质量自动校验
docs/adr/                架构决策记录
CONTEXT.md              领域词汇表
```

### 技术栈

- **Go 1.25** 单二进制，无 CGO（modernc.org/sqlite 纯 Go）
- **SQLite** + WAL + FTS5（单文件数据库）
- **html/template** SSR + 原生 JS（无前端框架）
- **D3.js** 知识图谱可视化（CDN）
- **Groq** 默认零成本 Provider（whisper-large-v3 + llama-3.3-70b）

---

## 领域概念

| 概念 | 定义 |
|---|---|
| **Owner** | 唯一使用并拥有实例全部内容的人；实例只能被认领一次 |
| **Source** | Owner 选择进入证据与生产流程的 Episode、Upload 或不可变 Document 快照 |
| **EvidenceAudio** | 每个 Source 持久保存的标准化音频 |
| **Transcript** | EvidenceAudio 的带时间对齐文本，由 Segment 组成 |
| **Segment** | 有起止时间的连续文本，Citation 的最小核验单位 |
| **Citation** | 衍生内容与 Segment 之间的可验证关系；时间范围由程序计算 |
| **KnowledgeCard** | AI 生成的结构化中间产物（摘要/要点/章节/金句，全部带 Citation） |
| **Highlight** | AI 选出的高光音频区间（DJ 模式），带稳定 ID |
| **Reference** | GeneratedDerivative 与 Segment 的弱关联（表示参考，非可核验） |
| **CitedDerivative** | 忠实于原文、挂 Citation 可核验的衍生内容 |
| **GeneratedDerivative** | AI 重新组织/讲解、挂 Reference 非原文的衍生内容 |
| **Gist** | 高光/章节的 AI 概括解说（GeneratedDerivative） |
| **Paraphrase** | 按需触发的局部重讲（GeneratedDerivative，按锚点保留最近 3 次） |
| **EvidenceQA** | 查证型问答，挂 Citation、无可靠引用拒答 |
| **StudyChat** | 学习型对话（GeneratedDerivative），两条硬约束防脱稿 |
| **StudySession** | 一次 StudyChat 交互的会话容器 |
| **Narration** | 高光 Gist 的 TTS 解说音轨（GeneratedDerivative 音频形态，Gemini TTS，每来源默认 1 次调用） |
| **Annotation** | Owner 在 Citation 上的个人标注 |
| **Pin** | Owner 标记 Citation 值得记住 |
| **Collection** | Owner 把跨 Source 的 Citation 按主题组织成的集合 |

完整定义见 [`CONTEXT.md`](CONTEXT.md)，架构决策见 [`docs/adr/`](docs/adr/)。

---

## 开发

```bash
# 全量验证
go test ./...
go vet ./...
go build ./cmd/orangecast
git diff --check
```

测试覆盖迁移安全、备份/恢复、认证与 CSRF、SSRF 防护、持久任务队列、证据引用、搜索、AI 工作流、内容生产和 HTTP handler。当前逐包覆盖率与已批准的临时地板以 `make cover-gate` 输出及 `scripts/cover-gate.sh` 为准，避免在文档中维护易失真的快照。

---

## 产品边界

**OrangeCast 是证据优先的内容生产工作台**——PrimarySource 不可改写，AI 衍生内容分层并保留来源关系：
- **CitedDerivative（带证衍生）**：忠实于原文，挂 Citation 可逐字核验（摘要/要点/章节/金句）。
- **GeneratedDerivative（生成衍生）**：AI 重新组织/讲解，明确标注非原文，挂 Reference 仅表示参考（Gist/Paraphrase/StudyChat/Narration）。
平台帮 Owner 一眼区分两类，而不是替 Owner 判断。

**当前边界**：不做多用户/SaaS、不自动发布微信公众号、不允许无 Source 的联网事实直接进入文章。除 Podcast/Upload/Document 之外的素材来源是下一阶段扩展方向。

详细产品目标见 [`docs/product-goal.md`](docs/product-goal.md)，部署指南见 [`docs/production-deployment.md`](docs/production-deployment.md)。

学习检索支持 Jina v5 独立查询/材料检索角色、显式候选重排及相关性反馈。新角色需要重新明确准备索引；重排可能改善或降低个别结果，默认不自动付费。配置示例见 `.env.example`，对照结果、费用与启用方式见 [检索优化实测](docs/superpowers/validation/jina-retrieval-v2/README.md)。
