# 运行观测

Go API、投递器和入库 Worker 各自提供回环监听的 `/metrics`，使用 Prometheus 文本格式。本机运行时用各进程的 `METRICS_PORT` 启用，端口需各不相同。预发布 Compose 默认在每个容器回环地址监听 9092，通过 `docker compose exec` 读取，宿主机不映射该端口。

| 指标 | 用途 |
| --- | --- |
| `video_queue_waiting`、`video_queue_oldest_seconds` | 从 API 查看 MySQL 中的处理任务、待投递 Outbox、在线问答和评测积压。最老等待按该条目首次创建计时，重试后的条目会保留此前耗时。 |
| `video_stage_duration_seconds` | 按阶段查看本进程完成或返回的执行尝试。包含处理和提交耗时，与排队时间分开。 |
| `video_stage_retries_total` | 本进程处理过的重复尝试数，包含任务重试与执行权接管。 |
| `video_model_calls_total`、`video_model_timeouts_total` | 按操作统计模型调用及客户端观察到的超时。普通取消单独处理。DashScope 以一次文件转写操作计数，兼容接口转写按实际发送的音频分段计数。 |

采集多个 Worker 时分别抓取每个进程，计数器在进程重启时重置。数据库队列指标故障返回 503。容器内核查示例。

```powershell
$env:RELEASE_REVISION = git rev-parse HEAD
docker compose --env-file .local/rehearsal.env -p video-rehearsal -f deploy/compose.yaml -f deploy/compose.release.yaml exec -T api curl -fsS http://127.0.0.1:9092/metrics
docker compose --env-file .local/rehearsal.env -p video-rehearsal -f deploy/compose.yaml -f deploy/compose.release.yaml exec -T --index 1 worker curl -fsS http://127.0.0.1:9092/metrics
```

模型超时率可用 `sum by (operation) (rate(video_model_timeouts_total[5m])) / sum by (operation) (rate(video_model_calls_total[5m]))`。发布验证和负载测试的数据可作为设置告警阈值的起点。

投递积压上升时，查看投递器的 `outbox dispatch deferred` 日志，再用 `request_id` 或 `task_id` 查找入库尝试日志。模型超时日志只记录模型操作类别和可用的请求 ID。请求 ID、任务与账号身份不作为指标标签。
