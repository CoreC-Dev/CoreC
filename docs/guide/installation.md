---
title: 安装
description: CoreC 的前置条件、源码构建、二进制获取与配置文件位置说明
---

# 安装

CoreC 是一个纯 Go 单二进制程序，部署非常简单。本章介绍前置条件、三种获取方式以及配置文件约定。

## 前置条件

### 运行时要求

| 项目 | 要求 | 说明 |
|:---|:---|:---|
| 操作系统 | Linux / macOS / Windows | — |
| 架构 | amd64 / arm64（Linux 另发布 armv7） | 树莓派等 ARM 设备同样支持，见 Release 构建矩阵 |
| 内存 | 无硬性下限 | 占用随点位规模、DataBus 容量与缓冲配置而定 |
| 网络 | 本机试用只需回环接口 | 接入设备或配置外发时才需要相应端口，例如 Modbus 502、S7 102、OPC UA 4840 |

### 构建要求（仅源码构建需要）

| 项目 | 要求 |
|:---|:---|
| Go | 不低于所构建源码根目录 `go.mod` 的 `go` 指令所要求的版本 |
| Git | 任意版本 |
| Make（可选） | 用于便捷构建命令 |

在仓库根目录用 `grep '^go ' go.mod` 查看要求，用 `go version` 核对当前工具链。

## 方式一：从源码构建

从源码构建可以获得最新特性，且便于二次开发。

```bash
# 1. 克隆仓库
git clone https://github.com/CoreC-Dev/CoreC.git
cd CoreC

# 2. 构建二进制（输出到当前目录的 corec）
go build -o corec ./cmd/corec

# 3. 验证
./corec -h
```

`-h` 输出命令行参数说明（不打印启动横幅）：

```text
Usage of ./corec:
  -c string
        path to configuration file (shorthand) (default "config.yaml")
  -check
        validate configuration and exit without starting CoreC
  -config string
        path to configuration file (default "config.yaml")
  -log-level string
        override log level (debug, info, warn, error)
  -version
        print version and exit
```

> 发布构建从同一个 tag 注入命令行和管理 API 的版本。`-version` 与 `GET /version` 的 `version` 字段均不含前缀 `v`；未注入时均为 `dev`。

### 交叉编译

CoreC 是纯 Go 项目，所有依赖均支持交叉编译。为边缘设备构建 ARM64 二进制：

```bash
# Linux ARM64（如树莓派 4、工业网关）
GOOS=linux GOARCH=arm64 go build -o corec-arm64 ./cmd/corec

# Linux AMD64
GOOS=linux GOARCH=amd64 go build -o corec-amd64 ./cmd/corec

# Windows
GOOS=windows GOARCH=amd64 go build -o corec.exe ./cmd/corec
```

::: tip 减小二进制体积
使用 `-ldflags "-s -w"` 去除调试信息与符号表。发布构建也使用这两个参数：

```bash
go build -ldflags "-s -w" -o corec ./cmd/corec
```
:::

### 构建标签

CoreC 通过空白导入 `driver/all` 与 `transport/all` 注册所有内置驱动与传输：

```go
import (
    _ "github.com/CoreC-Dev/CoreC/driver/all"    // 注册 modbus-tcp/rtu/rtuovertcp/udp/rtuoverudp/tls, s7, opcua
    _ "github.com/CoreC-Dev/CoreC/transport/all" // 注册 mqtt, http, notify
)
```

如果只需要部分协议以减小体积，可以在自己的 `main.go` 中按需导入对应子包，而非 `all` 聚合包。

## 方式二：使用预编译二进制

从 [GitHub Releases](https://github.com/CoreC-Dev/CoreC/releases) 的**同一版本**下载目标平台的压缩包和 `checksums.txt`，不要选源码包。文件名中的 `vX.Y.Z` 对应 Release 的 tag。

| 平台 | 压缩包 | 解压后的程序 |
|:---|:---|:---|
| Linux x64 / ARM64 | `corec-vX.Y.Z-linux-amd64.tar.gz` / `corec-vX.Y.Z-linux-arm64.tar.gz` | `corec` |
| Linux ARMv7 | `corec-vX.Y.Z-linux-arm-arm7.tar.gz` | `corec` |
| macOS Intel / Apple Silicon | `corec-vX.Y.Z-darwin-amd64.tar.gz` / `corec-vX.Y.Z-darwin-arm64.tar.gz` | `corec` |
| Windows x64 / ARM64 | `corec-vX.Y.Z-windows-amd64.zip` / `corec-vX.Y.Z-windows-arm64.zip` | `corec.exe` |

每个包还包含 `config.example.yaml` 与 `README.md`。以 Linux x64 为例，在**只放本次下载的两个文件**的目录执行（Bash、GNU coreutils）：

```bash
set -euo pipefail
tag=vX.Y.Z  # 替换为实际 tag
archive="corec-${tag}-linux-amd64.tar.gz"
test -f "$archive"
sha256sum --check --strict --ignore-missing checksums.txt
mkdir unpacked
tar -xzf "$archive" -C unpacked
cd unpacked
# 兼容以压缩包基名命名程序的旧包
if [[ ! -e corec ]]; then mv -- "${archive%.tar.gz}" corec; fi
chmod +x corec
./corec -h
```

`--ignore-missing` 跳过未下载的平台；必须看到所选文件校验成功。macOS 可用 `shasum -a 256`，Windows 可用 PowerShell 的 `Get-FileHash -Algorithm SHA256` 与清单中对应文件的摘要比对。校验和用于检查完整性，不是发布签名。

旧版 Windows 包可将与 ZIP 同名的 `.exe` 重命名为 `corec.exe`。旧版程序的参数以 `-h` 为准；若没有 `-version`，启动后通过 `GET /version` 核对版本。

预编译二进制已包含全部内置驱动（`modbus-tcp`、`modbus-rtu`、`modbus-rtuovertcp`、`modbus-udp`、`modbus-rtuoverudp`、`modbus-tls`、`s7`、`opcua`）与传输（`mqtt`、`http`、`notify`——多通道告警通知：Slack/Teams/Email/通用 webhook，见 [传输配置](../config/transports.md#notify-传输-告警通知)），开箱即用。

## 方式三：Go install

如果已配置 Go 工具链，且模块能通过 `GOPROXY` 公开拉取，也可以直接安装：

```bash
go install github.com/CoreC-Dev/CoreC/cmd/corec@latest
```

安装后的二进制位于 `$GOPATH/bin`（或 `$GOBIN`）目录下。`cmd/corec` 通过空白导入 `driver/all` 与 `transport/all` 注册全部内置插件，`go install` 构建的二进制同样包含全部驱动与传输。

## 配置文件位置

CoreC 启动时通过命令行参数指定配置文件路径，支持两种等价写法：

```bash
# 完整参数
./corec -config /path/to/config.yaml

# 简写
./corec -c /path/to/config.yaml
```

### 默认路径

若未指定任何参数，CoreC 会在**当前工作目录**下寻找 `config.yaml`：

```bash
./corec   # 等价于 ./corec -config config.yaml
```

::: tip 找不到配置文件？
CoreC 不会自动创建或覆盖文件。先确认当前工作目录，已有配置用 `./corec -check -c /path/to/config.yaml` 指定。第一次使用可按下面的步骤新建配置。若错误指向 `tags-file`，请检查点位文件；其相对路径以主配置所在目录为准。
:::

### 仅在本机启用管理 API

首次安装时，在工作目录**新建** `config.yaml`。下面的空实例只在本机监听，不连接设备或外部服务。保留 `${COREC_API_SECRET}` 占位符，由进程环境提供随机密钥；不要把密钥写进仓库。包内 `config.example.yaml` 还包含注释掉的驱动、传输和规则示例。

```yaml
global:
  api:
    listen: 127.0.0.1:9090
    secret: ${COREC_API_SECRET}
```

先检查，再前台启动（同一个 Bash 终端，需 OpenSSL）：

```bash
COREC_API_SECRET=$(openssl rand -hex 32) && export COREC_API_SECRET &&
  ./corec -check -c config.yaml &&
  ./corec -c config.yaml
```

`-check` 通过时退出码为 0；配置错误时非零退出，不会执行后一条命令。若提示 `global.api.secret` 的 `COREC_API_SECRET` 未解析，检查进程环境，不能使用占位符本身作密钥。空实例的无数据源、无传输警告不阻止启动。

看到 `CoreC is running` 后，在另一终端检查：

```bash
curl -q --noproxy '*' -fsS --max-time 5 http://127.0.0.1:9090/healthz/ready
```

`{"status":"ready"}` 只表示就绪。按 Ctrl+C 停止前台进程，再任选一项：按[快速上手](./quickstart.md)接入本机模拟点并核对采样回执，或按下面的步骤安装为服务。正式部署请同时[验证安装](#验证安装)。

### Linux：使用 systemd

以下为**首次安装**，使用独立的 `corec` 系统用户和组。在包含程序和上述 `config.yaml` 的目录执行。升级时只替换程序并重启服务，不要重新生成密钥或覆盖已有配置、备份和缓冲数据。

```bash
set -euo pipefail
sudo useradd --system --user-group --home-dir /var/lib/corec --no-create-home --shell /usr/sbin/nologin corec
sudo install -o root -g root -m 0755 corec /usr/local/bin/corec
sudo install -d -o root -g root -m 0700 /etc/corec
sudo install -d -o corec -g corec -m 0700 /var/lib/corec /var/lib/corec/buffer
sudo install -o corec -g corec -m 0600 config.yaml /var/lib/corec/config.yaml
sudo sh -ec '
  umask 077
  set -C
  secret=$(openssl rand -hex 32)
  printf "COREC_API_SECRET=%s\n" "$secret" > /etc/corec/corec.env
'
```

- `/etc/corec/corec.env` 只允许 root 读写，格式为 `COREC_API_SECRET=密钥`（不加 `export`）。由 systemd 读取，不依赖登录 shell。修改后需重启服务。
- `/var/lib/corec` 是工作目录和持久数据目录。使用 Dashboard 保存配置时，服务用户需要能写配置文件和同目录下的备份。启用[离线缓冲](../config/global.md)时将 `global.buffer.path` 指向 `/var/lib/corec/buffer` 或其他服务用户可读写的持久目录，检查磁盘空间和权限。

将以下内容保存为 `/etc/systemd/system/corec.service`：

```ini
# /etc/systemd/system/corec.service
[Unit]
Description=CoreC Connect Collect Control
After=network.target

[Service]
Type=simple
User=corec
Group=corec
UMask=0077
NoNewPrivileges=true
WorkingDirectory=/var/lib/corec
EnvironmentFile=/etc/corec/corec.env
ExecStartPre=/usr/local/bin/corec -check -c /var/lib/corec/config.yaml
ExecStart=/usr/local/bin/corec -c /var/lib/corec/config.yaml
Restart=on-failure
RestartSec=5
KillSignal=SIGTERM

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now corec
sudo systemctl status corec
sudo journalctl -u corec -n 50 --no-pager
```

已配置 `global.api.listen` 时，启动阶段绑定失败会以非零状态退出。若服务反复重启，检查日志、端口占用、密钥和目录权限。未配置 `listen` 时不会启动管理 API。

## 生产部署的 CORS 姿势

CoreC 管理 API 默认对浏览器开放 CORS：未配置 `global.api.allowed-origins` 时输出 `Access-Control-Allow-Origin: *`；公网直连部署须配置 allowlist。CORS 不影响认证：所有业务端点仍需 `Authorization: Bearer <secret>`，无 token 的跨域页面只能拿到 401。

两种部署形态：

| 形态 | 说明 | CORS |
|:---|:---|:---|
| **同源反向代理**（生产首选） | Dashboard 部署形态的 `server.mjs` 将 `/corec-api/*` 反代到 CoreC，浏览器只访问同源 | 无需 CORS，也无需配置 |
| **直连** | 浏览器直接访问 CoreC API 地址 | **公网部署务必**配置 `global.api.allowed-origins` 为 Dashboard 域名 allowlist |

::: warning 公网直连务必收紧
默认 `*` 的残余风险是：一旦 API secret 泄露，**任意网页**都能跨域读写该 API——带 `Authorization` 头的请求在 CORS 语义里不算 credentialed request，`*` 下响应体可被读取，比"只能写不能读"更宽。生产环境公网直连部署，请显式配置 [`global.api.allowed-origins`](../config/global.md) 收紧来源；同时配合 TLS 与高熵 secret。
:::

## 命令行参数

| 参数 | 简写 | 默认值 | 说明 |
|:---|:---|:---|:---|
| `-config` | `-c` | `config.yaml` | 配置文件路径 |
| `-check` | — | 关闭 | 读取配置、引用的点位和规则文件，静态校验并编译规则，不改写文件、不启动引擎、不监听端口或连接设备；不验证运行时连通性 |
| `-log-level` | — | 配置文件中的值 | 覆盖日志级别：`debug` / `info` / `warn` / `warning` / `error` / `silent` |
| `-version` | — | — | 打印注入的版本号并退出（版本一致性校验用） |

`-log-level` 参数会覆盖配置文件中 `global.log-level` 的设置，便于临时调试：

```bash
# 临时开启调试日志
./corec -c config.yaml -log-level debug
```

## 验证安装

先确认请求会到达目标实例。systemd 部署可用 `systemctl show -p MainPID corec` 和 `sudo ss -ltnp 'sport = :9090'` 核对监听进程。**端口可连不等于新版本启动成功。**

下面的命令适用于上面的回环地址配置（Bash、curl、jq）。`tag` 沿用下载时的值；在新终端执行时先设置为实际发布 tag，源码默认构建则设置 `tag=dev`。

```bash
set -euo pipefail
bin=./corec  # systemd 部署改为 /usr/local/bin/corec
api=http://127.0.0.1:9090
: "${tag:?请先设置目标 tag}"
version=$("$bin" -version)
test "$version" = "${tag#v}"
get() { curl --noproxy '*' --max-time 5 -fsS "$api/$1"; }
get version       | jq -e --arg expected "$version" '.version == $expected'
get healthz/live  | jq -e '.status == "alive"'
get healthz/ready | jq -e '.status == "ready"'
```

仅启用 API 的空管道可以就绪。`/healthz/live` 验证进程能响应；`/healthz/ready` 检查引擎就绪状态。就绪失败时查看响应和服务日志，不要把下游短时断连当作进程死亡。

::: tip 下一步
在[快速上手](./quickstart.md)中选择本机模拟点或已获授权的设备，验证实际采样。
:::
