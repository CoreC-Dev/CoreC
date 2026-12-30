---
title: 快速上手
description: 在本机检查配置、启动空实例，用只读模拟点验证实际采样。
---

# 快速上手

先在本机确认 CoreC 能启动，再决定接入哪个数据源。无需 Dashboard、真实 PLC 或消息服务器；示例不配置外发，也不下发写指令。

## 1. 检查配置

[安装 CoreC](./installation.md) 后，在有 `corec` 程序的目录**新建** `config.yaml`。已有配置不要覆盖，另选空目录或文件名。以下命令使用 Bash、OpenSSL 和 curl。

```yaml
global:
  api:
    listen: 127.0.0.1:9090
    secret: ${COREC_API_SECRET}
```

保留文件里的 `${COREC_API_SECRET}`，不填真实密钥。在**终端 A** 生成本次试用的随机密钥并检查配置：

```bash
COREC_API_SECRET=$(openssl rand -hex 32) && export COREC_API_SECRET &&
  ./corec -check -c config.yaml
```

看到 `Configuration valid` 才继续。`-check` 读取配置、引用的点位和规则文件，校验配置并编译规则；不改写文件、不启动引擎、不占端口、不连接设备。它不检查端口是否空闲、外部服务是否可达，也不能替代插件初始化和实际数据验证。

- **找不到配置**：默认读取当前目录的 `config.yaml`，用 `-c` 指定实际路径。相对 `tags-file` 路径从主配置所在目录算起。
- **密钥引用未解析**：按报错中的字段和变量名检查启动进程的环境。例如 `global.api.secret` 引用了 `COREC_API_SECRET`，缺失或为空时不能启动。不要用公开占位符作密钥，也不要把真实值粘贴到日志中。
- **没有数据源或传输**：这是空实例的预期警告。没有 `global.api.listen` 则连管理 API 也不会启动。

## 2. 启动空实例并确认就绪

在终端 A 前台运行：

```bash
./corec -c config.yaml
```

等到 `CoreC is running`，在**终端 B** 查询：

```bash
curl -q --noproxy '*' -fsS --max-time 5 http://127.0.0.1:9090/healthz/ready
```

`{"status":"ready"}` 表示引擎就绪，**不表示已有采样**。若启动报端口占用，不要把原端口上的响应当作本次启动成功；换用空闲的回环端口，并同步修改后面的请求地址。

在终端 A 按 Ctrl+C，等到 `CoreC shutdown complete`。保留这个终端，下一步复用同一份环境变量。只想验证安装可到此结束，执行 `unset COREC_API_SECRET` 即可。

## 3. 选择一个数据源

### 使用本机模拟点（推荐）

需要 CoreC 源码和 Go 工具链。**终端 B** 进入源码根目录，运行仓库自带的模拟 PLC，保持它在前台运行：

```bash
MOCKPLC_HOST=127.0.0.1 MOCKPLC_PORT=1502 go -C demo/chained/mock-plc run .
```

确认日志显示监听 `127.0.0.1:1502`。若启动失败，请先解决端口冲突，不要连接未知的监听程序。模拟器的保持寄存器 2（地址 `40003`）每秒自增一次。

在 `config.yaml` 旁**新建** `demo.yaml`，原文件保留不变：

```yaml
global:
  api:
    listen: 127.0.0.1:9090
    secret: ${COREC_API_SECRET}
drivers:
  - name: demo-plc
    type: modbus-tcp
    settings:
      host: 127.0.0.1
      port: 1502
      slave-id: 1
    tags:
      - name: counter
        address: "40003"
        type: uint16
        interval: 1s
        protect: read-only
```

### 使用自己的设备

只接入你获准读取的设备。按[驱动指南](./drivers.md)核对协议、地址、点位类型和采样间隔，先设为 `protect: read-only`。不要直接套用模拟器的寄存器地址。后面的命令以模拟器为例，请替换文件名、驱动名和点位名；真实设备的值不一定变化。

## 4. 验证一条采样回执

在**终端 A** 先检查 `demo.yaml`，再让 CoreC 在后台运行，以便在同一个终端使用临时密钥：

```bash
if ./corec -check -c demo.yaml; then
  ./corec -c demo.yaml &
  corec_pid=$!
fi
```

没有配置传输的警告是预期行为。确认这次也出现 `CoreC is running`，等两秒，在终端 A 连续读取两次。密钥通过标准输入传给 curl，不写进 URL 或命令行参数：

```bash
sample() {
  printf 'Authorization: Bearer %s\n' "$COREC_API_SECRET" |
    curl -q --noproxy '*' -fsS --max-time 5 -H @- \
      http://127.0.0.1:9090/drivers/demo-plc/tags
}
sample && sleep 2 && sample
```

检查两次响应里的 `tags.counter`：

- `driver` 是 `demo-plc`，`tag` 是 `counter`，`type` 是 `uint16`；
- 两次 `quality` 都是 `0`（良好），`timestamp` 接近当前时间且第二次更晚；
- 第二次 `value` 不同，说明模拟计数器的新值已经被采到。

这个接口返回最近一次采样的**缓存**。仅有 HTTP 200、旧值或一次成功的就绪检查都不能证明采样仍在更新。若 `tags` 为空或时间不变，检查模拟器是否仍在运行、地址和站号是否匹配，再查看 CoreC 日志。若返回 401，请确认使用了启动实例时的密钥和端口。

验证完毕，在终端 A 停止这次后台启动的 CoreC，再在终端 B 按 Ctrl+C 停止模拟器：

```bash
kill -TERM "$corec_pid" && wait "$corec_pid"
unset COREC_API_SECRET corec_pid
```

## 下一步

- [数据流](./data-flow.md)：了解采样、缓存和发布的区别。
- [规则](./rules.md)与[传输](./transports.md)：确认接收端、凭据和要发送的点位后再配置外发。采样回执不等于下游已接收。
- [安装与部署](./installation.md)：为长期运行的服务单独配置密钥和权限。
