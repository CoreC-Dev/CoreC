# 场景⑨：主备切换、断线落盘与重启重放

在本目录运行。模拟 PLC 的计数器是 `id` 点位的值；两个 HTTP 接收端都打印收到的点。只有 CoreC API 映射到宿主机回环地址。Dashboard 连接 `http://127.0.0.1:9090`，密钥为 `COREC_API_SECRET`（未设置时为 `demo-token`，仅限本机演示）。

## 自动验收

使用独立项目和空缓存卷，先确认宿主机的 `9090` 端口空闲。需要支持内置 `fetch` 的 Node.js。在本目录运行：

```bash
(
  set -e
  export COMPOSE_PROJECT_NAME="corec-replay-$$"
  trap 'docker compose down -v --remove-orphans' EXIT
  docker compose up -d --build
  node smoke.mjs
)
```

脚本检查主、备站的实际收件和投递计数。双站离线后，它停止 CoreC，复制缓存卷中的批次，记录每个 `plc/id` 的 `(value, timestamp)`。仅重建 CoreC、保留缓存卷，再用空日志的主站接收重放。重放计数增长、`pending` 清零且主站收齐重建前的每一对值和采集时间才通过。时间取点位的原始 `timestamp`，不是批次落盘时间或日志时间。

## 手动观察

```bash
docker compose up -d --build
api() { curl -fsS -H "Authorization: Bearer ${COREC_API_SECRET:-demo-token}" "http://127.0.0.1:9090/$1"; }
observe() {
  api transports; echo
  api metrics | grep '^corec_offline_buffer_'
  docker compose logs --tail=4 primary backup
}
observe
```

逐步执行下表中的命令。在 CoreC 运行时重复执行 `observe`，确认右栏结果再继续。`delivery` 看 `name=primary` 的条目，HTTP 连接状态不能代替投递结果。

| 操作 | 验证 |
| --- | --- |
| 启动后 | `primary` 日志有 `POST /points`，`delivery.primary` 增长 |
| `docker compose stop primary` | 主站重试耗尽，`backup` 开始收到点，`fallback_delivered` 增长 |
| `docker compose stop backup` | `buffered` 增长，`corec_offline_buffer_pending` 和 `corec_offline_buffer_bytes` 大于零 |
| `old=$(docker compose ps -q corec); docker compose stop corec` | 停止采样，保留缓存卷 |
| `snapshot=$(mktemp -d); docker cp "$old:/data/offline/." "$snapshot"; jq '.points[]' "$snapshot"/*.json` | 记录重建前每个点的 `value` 和 `timestamp`，清单必须非空（需 `jq`） |
| `docker compose up -d --no-deps --force-recreate corec` | `since` 更新，进程计数重新开始；持续采样也会增加 `pending`，不能仅凭它判断缓存是否保留 |
| `docker compose up -d --no-deps --force-recreate primary` | 等待周期重放；`replayed` 增长、`pending` 归零。用 `docker compose logs primary` 中的 `body` 逐对核对清单，缺少任意一对即失败 |

```bash
api stats
api 'diagnostics/snapshot?include=transport_status'
docker compose down -v  # 演示结束，删除缓存卷及未重放的点
rm -r -- "$snapshot"
```

PLC 在 CoreC 停机时仍会递增，未采集的值不属于缓存。要按受控 ID 核对每次尝试和成功接收（MQTT 主站、HTTP 备站），从仓库根目录执行：

```bash
COREC_DELIVERY_FIXTURES="$(mktemp -d)"
export COREC_DELIVERY_FIXTURES
go test -race ./e2e -run '^TestE2E_OutageReplay$' -count=1 -timeout=90s
ls "$COREC_DELIVERY_FIXTURES" "$COREC_DELIVERY_FIXTURES/replay"
```

测试不依赖 Docker。设置该变量时，测试在双站故障落盘后、重启前将三个 API 响应（`transports.json`、`stats.json`、`diagnostics.json`）保存到指定目录，重启并成功重放后再将同名响应保存到 `replay/` 子目录。不需要导出时可取消设置该变量。
