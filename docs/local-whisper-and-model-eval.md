# 本地 Whisper 与三集节目模型对比

## 启动和配置本地转录

在仓库根目录准备原有 Compose 所需的 `.env`，然后运行：

```sh
docker compose -f docker-compose.yml -f docker-compose.local-whisper.yml up -d
```

1. 打开 OrangeCast 的「设置 → Provider 配置」。在 OpenAI 行填入 Base URL `http://whisper:8000/v1` 和 API Key `local-whisper`。这是当前 OpenAI 适配器需要的占位值。
2. 点击「获取模型列表」。在「任务模型 → 转录」选择 OpenAI，填入列表中的模型 ID，例如 `Systran/faster-whisper-small`，然后保存。使用该连接的其他任务也会访问 Whisper，因此请把原先使用 OpenAI 的文本任务切换到可用的文本 Provider。下文的 `POD_*` 是独立的文本连接。
3. 提交一段短音频，检查转录文本和片段时间戳，再处理完整节目。首次调用会下载模型。`whisper-cache` 会保留模型文件供后续使用。

如果连不上，使用 `curl -fsS http://127.0.0.1:8000/health` 查看宿主机能否访问服务，用 `curl -fsS http://127.0.0.1:8000/v1/models` 确认模型 ID。用下列命令查看下载、端口占用或启动错误。宿主机运行的 OrangeCast 也应使用 `http://127.0.0.1:8000/v1`。

```sh
docker compose -f docker-compose.yml -f docker-compose.local-whisper.yml logs --tail=80 whisper
```

## 用三个真实节目案例对比写作模型

1. 选三集你有权用于评估的节目。完成转录后，每集选一篇仅依据该节目材料生成的精读文章。对原文章版本记录反馈，在「质量案例」接纳反馈并写明期望表现。记下三个案例 ID，确认案例允许向所选文本服务发送材料。每个模型使用同一个已接纳案例及同一审校模型。
2. 在 `.env` 配置文本服务的 `POD_BASE_URL`、`POD_API_KEY` 和 `POD_MODEL`。将下列占位符替换为实际值，先预览三集的冻结案例。示例数据库是默认 Compose 数据库。若使用自定义路径，请替换 `db`。

```sh
db="$PWD/data/cloudwisepod.db"
work=$(mktemp -d)
case1=第一集案例ID
case2=第二集案例ID
case3=第三集案例ID
baseline=基线写作模型ID
candidate=候选写作模型ID
reviewer=固定审校模型ID

for id in "$case1" "$case2" "$case3"; do
  go run ./cmd/quality-eval --db "$db" --case "$id" \
    --output "$work/$id/preview" || break
done
```

3. 核对预览和预算后执行下面的命令。每次 `--run` 授权一次写作和一次独立审校。每集分别对比同一案例的两个报告，第一个报告为基线。

```sh
for id in "$case1" "$case2" "$case3"; do
  POD_WRITE_MODEL="$baseline" POD_REVIEW_MODEL="$reviewer" \
    go run ./cmd/quality-eval --db "$db" --case "$id" \
      --output "$work/$id/baseline" --run || break
  POD_WRITE_MODEL="$candidate" POD_REVIEW_MODEL="$reviewer" \
    go run ./cmd/quality-eval --db "$db" --case "$id" \
      --output "$work/$id/candidate" --run || break
  go run ./cmd/quality-eval compare \
    "$work/$id/baseline/report.json" "$work/$id/candidate/report.json" || break
done
```

4. 逐集查看审校通过率、阶段总耗时、预估费用及其差值。`—` 表示报告缺少指标或费用未知。当前原生报告记录每阶段的审校结论，引用准确率和拒答准确率需要单独评定。抽样核对引文与时间戳，并检查模型是否在证据不足时说明缺口。报告和阶段记录含有私有材料，请保留在私有目录。运行失败时先查看已有记录再决定如何处理。
