# HBDH · MODBUS 温湿度网关

将动环设备通过 HTTP 上报的机柜温湿度与烟感数据，转换为标准 **Modbus TCP** 保持寄存器（功能码 03），按机柜编号自动暴露独立的服务端口，供动环主机、PLC 或监控平台读取。

程序使用 Go 编写，单个静态二进制，内置管理页面，无外部运行时依赖。设计目标：长期无人值守运行、配置热更新、端口自动恢复、异常自愈。

## 功能

- 接收设备上报：`/registChest`、`/resetModule`、`/uploadInfo`、`/warnInfoClear`
- 按 `onekey → id` 映射计算端口：`10000 + 端口偏移 + id × 100 + num`
- 每个端口暴露 120 个保持寄存器（FC03，兼容 FC04 只读镜像）
- 温度、湿度值使用 IEEE754 FLOAT32，AB 字序（高字在前）
- 温湿度 / 烟感数据 5 分钟无更新自动置为异常（2）
- 可选的来源 IP / CIDR 白名单校验
- 内置管理页面：运行状态、寄存器实时值、映射与端口配置、密码修改
- 配置原子写入并保留上一份可用备份；运行槽位持久化
- Modbus 端口独立监督，异常退出自动重连；配置变更热生效
- 安装为 systemd 服务或 Windows 服务，开机自启

## 端口与寄存器

### 端口计算

```
port = 10000 + port_offset + id × 100 + num
```

例如 `id=1, port_offset=0, num=2` → `10102`。`num` 即机柜/烟感编号，取值 `0-99`。

### 寄存器表（全部为保持寄存器）

| 地址 | 类型 | 含义 |
| ---- | ---- | ---- |
| 0 | uint16 | 温湿度数据状态：0 未收到，1 正常，2 超时（5 分钟） |
| 1 | uint16 | 烟感数据状态：0 未收到，1 正常，2 超时（5 分钟） |
| 3 | uint16 | 烟感状态：0 未初始化，1 正常，2 异常 |
| 100-101 | FLOAT32 | 温度 1（热通道），AB 字序 |
| 102-103 | FLOAT32 | 温度 2（冷通道），AB 字序 |
| 104-105 | FLOAT32 | 湿度 |
| 106-107 | FLOAT32 | 平均温度 / 柜内温度（来自 `profile.temp`） |
| 108-109 | FLOAT32 | 柜外 / 房间温度（来自 `profile.otemp`，127 表示缺省） |

数据来源约定：

- `100/102/104` 优先使用机柜包 `cab` 中的 `temp1/temp2/hum`
- 某端口尚未收到机柜湿度时，`104` 使用 `profile.hum` 兜底
- `106/108` 使用 `profile.temp/otemp`，并应用到该设备的所有端口
- 烟感超时只把寄存器 1 置为 2，寄存器 3 保持最后一次告警状态
- 未初始化端口在 5 分钟后同样按超时处理（寄存器 0/1 置 2）

设备 JSON 中 `temp1/temp2/hum/num/state` 等字段同时接受数字与字符串形式（例如 `"21.1"` 与 `21.1` 均可）。

## 设备接口

所有接口均为 `POST application/json`，成功统一返回：

```json
{"code": 0, "msg": "ok"}
```

### /uploadInfo

支持 `profile`、`cab`、`fswe` 三类数据，可同时出现在一个请求中。

```json
{
  "cab": [{
    "onekey": "26100206",
    "num": 2,
    "temp1": 25,
    "temp2": 24.5,
    "hum": 20,
    "door": "00",
    "locks": "11"
  }]
}
```

```json
{
  "profile": {
    "onekey": "26100206",
    "ip": "192.168.12.2",
    "version": "M5.54.250031",
    "temp": 21,
    "hum": 18,
    "otemp": 127
  }
}
```

```json
{
  "fswe": [{
    "onekey": "26100206",
    "type": 2,
    "num": 1,
    "state": 0,
    "value": -1,
    "rele": -1
  }]
}
```

仅 `type=2`（烟感）参与寄存器映射；消防、漏水、市电数据会被接收并记录，但不会写入寄存器。

### /registChest 与 /resetModule

模块数量上报。程序使用 `cabcount`、`smokecount`、`thccount` 三者最大值预创建端口，使 Modbus 客户端在首包数据到达前即可连接。

### /warnInfoClear

告警清除通知，记录日志并返回成功；寄存器状态由后续 `uploadInfo` 数据刷新。

## 快速开始

### 默认凭据

- 用户名：`admin`
- 密码：`dtct+123`

首次登录后请立即在“修改密码”中更换。

### Linux

```bash
# deb (amd64 / arm64 / armhf)
sudo dpkg -i hbdh_1.0.0_amd64.deb

# rpm (x86_64 / aarch64)
sudo rpm -Uvh hbdh-1.0.0-1.x86_64.rpm

# 通用 tar.gz
tar -xzf hbdh_1.0.0_linux_amd64.tar.gz -C /tmp/hbdh
cd /tmp/hbdh && sudo ./install.sh
```

安装完成后：

- 管理页面：`http://<设备IP>:8600/`
- 程序：`/usr/local/bin/hbdh`
- 配置：`/opt/apps/hbdh/config/config.json`
- 日志：`/opt/apps/hbdh/logs/hbdh.log`（50 MB 自动轮转，保留 7 份）
- 数据：`/opt/apps/hbdh/data/runtime.json`
- 服务：`systemctl status hbdh`

卸载：

```bash
sudo systemctl disable --now hbdh
# deb/rpm 按包管理器卸载；tar.gz 使用
sudo ./uninstall.sh            # 保留 /opt/apps/hbdh
sudo ./uninstall.sh --purge    # 一并删除配置与数据
```

### Windows

1. 解压 `hbdh_<version>_windows_amd64.zip`
2. 以管理员身份运行 `install.bat`
3. 打开 `http://localhost:8600/`

服务名 `hbdh`，数据目录 `C:\ProgramData\hbdh`。卸载运行 `uninstall.bat`（加 `--purge` 删除配置与数据）。

便携运行（不安装服务）：

```bat
hbdh.exe --home D:\hbdh-data --log-level debug
```

## 管理页面

页面与设备上报共用同一 HTTP 端口（默认 8600）。管理 API 仅使用 `GET` 与 `POST`，便于通过只放行这两种方法的防火墙。

- 运行概览：监听端口、端口偏移、Modbus 端口数、告警/超时数
- 设备映射：每个 `id` 的 onekey、来源限制、槽位数、每个端口的实时寄存器值
- 运行设置：启动端口、端口偏移、映射列表（id / onekey / 来源 IP）
- 修改密码：成功后所有会话失效，需要重新登录

状态接口每 3 秒自动刷新。修改监听端口时会先预绑定新端口，成功后才切换并跳转，失败则保留原配置。

键盘与读屏可用，支持 `prefers-reduced-motion`。管理页不依赖任何外部 CDN。

## 配置说明

`config/config.json`（权限 0600）：

```json
{
  "version": 1,
  "listen_port": 8600,
  "port_offset": 0,
  "admin": {
    "username": "admin",
    "password_hash": "pbkdf2-sha256$..."
  },
  "mappings": [
    {"id": 1, "onekey": "26100206", "source_ip": "192.168.12.0/24"}
  ]
}
```

- `source_ip` 留空表示不校验；支持单个 IP、CIDR、以逗号或空格分隔的多个条目
- 配置采用“临时文件 + 原子重命名”，并保留 `config.json.bak`
- 文件损坏时自动备份为 `config.json.corrupt-<时间>`，优先从 `.bak` 恢复
- 端口偏移可为正负；所有生成端口必须位于 1024-65535 且不能与监听端口冲突
- 同一 `id` 与 `onekey` 均不允许重复

## 构建

需要 Go 1.24 或更高版本。

```bash
# 本地构建
go build -trimpath -o hbdh ./cmd/hbdh

# 测试
go test ./...
go test -race ./...

# 生成全部安装包（deb / rpm / tar.gz / Windows zip）
bash scripts/package.sh

# 指定版本
VERSION=1.0.0 bash scripts/package.sh
```

打包依赖 [nfpm](https://github.com/goreleaser/nfpm)。脚本优先使用 PATH 中的 `nfpm`，否则通过 `go run` 自动下载固定版本。

### GitHub Actions

仓库工作流 `.github/workflows/release.yml`：

- 推送 `v*` 标签：自动测试、打包并创建 GitHub Release
- 手动触发 `workflow_dispatch`：可填写版本号，构建并上传 Artifacts（不创建 Release）

```bash
git tag v1.0.0
git push origin v1.0.0
```

## 运行参数

```
hbdh --home <目录> --log-level <debug|info|warn|error> --version
```

- `--home`：配置、日志、数据根目录。Linux 默认 `/opt/apps/hbdh`，Windows 默认可执行文件所在目录
- 可通过环境变量 `HBDH_HOME` 指定默认根目录
- 单实例锁：`data/hbdh.lock`，重复启动会被拒绝
- 健康检查：`GET /healthz` 返回 `ok`

## 运维建议

- 首次部署后立即修改默认密码
- 设备与服务位于不同网段时，为映射填写来源 IP/CIDR
- 仅建议在受控内网使用；管理页面为 HTTP，不提供 TLS，请勿直接暴露到公网
- 修改服务端口或映射前，确认新端口未被其它程序占用
- 日志级别默认 `info`，排查设备报文时可临时改为 `debug`

## 目录结构

```
cmd/hbdh                程序入口
internal/api            HTTP 设备接口、管理 API、内嵌页面
internal/gateway        寄存器引擎、端口计算、超时判定
internal/modbus         Modbus TCP 多端口服务与监督管理
internal/config         配置模型、校验、原子持久化
internal/state          运行槽位持久化
internal/auth           密码哈希、会话、登录限流
internal/logging        结构化日志与轮转
internal/platform       单实例锁、Windows 服务适配
packaging               systemd 单元、安装脚本、nfpm 模板
scripts/package.sh      统一打包脚本
docs                    需求与通讯记录
```

## 许可

Proprietary. 未经授权不得分发。
