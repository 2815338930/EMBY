<div align="center">

<img src="web/static/logo.png" alt="维昼 WeiZhou" width="76" height="76" />

# 维昼 · WeiZhou

**单文件 Emby 多站点反代 & 主从机三网智能分流面板**

把多台 Emby 源站与手里闲置的线路鸡 / NAT 小鸡整合成丝滑的观影网络：<br/>
**源站账号永不外泄 · 电信/联通/移动智能分流 · 同源单 IP 防封 · 账号联动弹幕反代**

[![Release](https://img.shields.io/github/v/release/2815338930/EMBY?style=flat-square&color=f95725&label=Release)](https://github.com/2815338930/EMBY/releases)
[![CI](https://img.shields.io/github/actions/workflow/status/2815338930/EMBY/ci.yml?branch=master&style=flat-square&label=CI)](https://github.com/2815338930/EMBY/actions/workflows/ci.yml)
[![Docker](https://img.shields.io/badge/GHCR-weizhou-2496ed?style=flat-square&logo=docker&logoColor=white)](https://github.com/2815338930/EMBY/pkgs/container/weizhou)
[![Go](https://img.shields.io/badge/Go-1.26+-00add8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![License](https://img.shields.io/github/license/2815338930/EMBY?style=flat-square&color=16a34a)](LICENSE)

[核心亮点](#核心亮点) · [界面预览](#界面预览) · [架构与分流](#架构与流量路径) · [快速部署](#快速部署) · [从机接入](#添加轻量从机vps--nat-小鸡) · [更新记录](CHANGELOG.md)

</div>

---

## 为什么做维昼？

- **手里有多台线路鸡 / NAT 小鸡，想按三网就近加速 Emby**：一台主控统一管理，从机仅一个轻量 Go Agent（内存约 `15–25 MB`，支持 Debian / Ubuntu / Alpine / NAT 端口映射），电信 / 联通 / 移动各自按优先级、负载均衡与分时避峰自动调度。
- **想把 Emby 安全分享给亲友，不想暴露源站密码，也不想折腾多套地址**：给朋友发独立账号 + 专属固定后缀（如 `/alice`），源站由维昼代登；朋友在自助页拖拽即可无感切服（正在播放不中断，看完自动切），还能防朋友忘关海外代理烧双倍流量。
- **遇到限 IP 的严格源站或赠送弹幕 API**：支持**同源单 IP 全链路**与**指定从机出口弹幕反代**（Fail-Closed 强绑定，从机离线直接拒绝，绝不回落主机 IP 泄露），且弹幕与分享账号有效期实时联动。

---

## 界面预览

<table>
  <tr>
    <td width="50%">
      <img src="docs/screenshots/isp-routes.png" alt="三网智能分流" />
      <p align="center"><b>三网智能分流 & 禁止海外代理 IP</b><br/><sub>电信 / 联通 / 移动独立排序、负载均衡、分时避峰与阻断熔断</sub></p>
    </td>
    <td width="50%">
      <img src="docs/screenshots/sites-danmaku.png" alt="站点与弹幕服务管理" />
      <p align="center"><b>多站点反代 & 弹幕服务管理</b><br/><sub>弹幕源可绑定指定从机出口（强绑定防泄露），支持一键测通</sub></p>
    </td>
  </tr>
  <tr>
    <td width="50%">
      <img src="docs/screenshots/share-users.png" alt="分享账号与按用户分配弹幕" />
      <p align="center"><b>分享账号管理 & 按用户灵活分配弹幕</b><br/><sub>拖拽调整首选 Emby 服，弹幕源与站点解耦、跨站按人分配</sub></p>
    </td>
    <td width="50%">
      <img src="docs/screenshots/share-self.png" alt="朋友自助页" />
      <p align="center"><b>朋友自助页（/me）</b><br/><sub>客户端固定地址、拖拽切服、专属弹幕地址与播放器填写指引</sub></p>
    </td>
  </tr>
</table>

---

## 核心亮点

### 1. 主从机架构 & 三网智能分流（兼容普通 VPS 与 NAT 小鸡）
- **极简轻量从机**：同一个单文件二进制内置 `meridian agent` 从机模式，无数据库、无面板，内存仅占约 `15–25 MB`，支持 `systemd` 与 Alpine `OpenRC`。
- **NAT 友好 & 自动泛域名 HTTPS**：添加从机只需填**名称 + 对外端口**，首次心跳自动上报公网 IP 接入；可选绑定主机泛域名子域名，从机自动同步主控证书，任意端口同端口兼容 HTTP/HTTPS。
- **三网独立调度（含延迟优先自动排序）**：按**电信 / 联通 / 移动 / 其他**四个运营商分组调度，支持**手动优先级**、**延迟优先（依据三网探测延迟自动选路 + 自动排序展示 + 20ms 防抖动迟滞，可自动跳过主机）**、**按排序阶梯填满的负载均衡**与**分时避峰策略**；内置基于纯 Go 零依赖离线 `ip2region`（IPv4 + IPv6）的本地路由识别，不向任何第三方上传访客 IP。
- **三网主动阻断探测与自动熔断**：支持按单节点切换 **TCP 握手 / ICMP Ping / 关闭主动探测**（适配禁出站 TCP 的优化线路机），三地目标连续失败自动熔断切流并推送 Telegram 告警，恢复后自动复活。
- **防误开代理烧流量（主控 + 从机双端拦截）**：一键**禁止海外 / 非中国大陆 IP 连接 Emby**（返回 `403`），并支持**从机同步校验客户端 IP**——主控签发 `307` 播放票据时加密写入已核验大陆 IP，若视频流误走梯子或被转发盗链，从机直接 `403` 拒流并实时回传主控在朋友自助页顶部弹出直连规则提醒（管理面板网页、朋友自助页与从机心跳永远放行）。
- **流媒体防缓冲 & 小内存 NAT 优化**：主从机流媒体响应自动注入 `X-Accel-Buffering: no` 并逐块实时 `Flush`，解决宝塔 / Nginx 反代后“有速度不加载视频 / `499`”问题；Agent 内置低内存 GC 调优（`GOGC=40`、`GOMEMLIMIT=64MiB`、`sync.Pool` 复用 `32KB` 缓冲）并支持自动镜像兜底安装。

### 2. 严格源站保护 & 弹幕服务反代
- **纯净回源 & 站点级出口代理（防上游拦截反代）**：支持按站点开启**纯净回源**（剥离 `X-Forwarded-*` / `Via` 等代理头并重写 `Origin`/`Referer` 为上游同源）以及配置**站点级出口代理**（`http` / `https` / `socks5` / `socks5h`）。
- **禁止源站转码与下载（保护源站 CPU / 带宽）**：支持按站点开启**禁止转码**（移除 `PlaybackInfo` 转码地址并拦截 `/hls1/`、`master.m3u8`）与**禁止下载原片**（拦截 `/Items/.../Download` 及 `download=true`），强制客户端直连播放。
- **Strm / 网盘 302 直链改写**：支持按站点配置多行 `源路径前缀 => 目标直链前缀` 规则，命中 `PlaybackInfo` 中的 `MediaSources.Path` 时自动改写为 `DirectStreamUrl` 并开启直连播放。
- **同源单 IP 全链路模式**：针对限制多 IP / 跨区登录的严格 Emby 站，可将站点设为「同源单 IP 全链路」——登录、API、WebSocket、视频播放与注销全程经同一从机加密隧道（`/_yundu/egress` AES-256-GCM）出站，从机离线时 **Fail-Closed** 拒绝回落，绝不泄露主机 IP。
- **多源站账号负载均衡与故障切换**：同一站点保存多个源站号时，自动选择活跃会话最少的账号代登，遇 `401 / 403 / 429` 自动切换备用号。
- **专属弹幕服务**：
  - 管理端可配置多个上游弹幕 API（隐藏上游地址与密钥）并绑定指定从机出口（同样 Fail-Closed 防泄露，支持一键连通性测试）；
  - **与 Emby 站点完全解耦**：在「分享账号」中可按用户灵活分配任意弹幕源（看其他 Emby 站点也能共用同一弹幕源）；
  - 每位用户拥有独立 `/dm/{id}/{token}` 链接，**实时联动账号生命周期**——未分配、账号过期、停用或流量耗尽立即返回 `403`，支持单用户一键重置凭证；
  - 分享用户自助页提供独立「弹幕服务」卡片、一键复制与 **SenPlayer / Forward / Hills / Yamby** 填写指引。

### 3. 亲友分享账号、防倒卖风控 & Telegram Mini App 控制台
- **Telegram Bot、Mini App 与 Emby 入库 Webhook**：内置 `/tg-miniapp` 移动端控制台（通过 Telegram `initData` HMAC-SHA256 严格鉴权），提供**概览/实时观影踢出、自助开号与账号管理、站点启停、防倒卖风控与实时日志**五大模块；同时提供 `/api/webhook/emby` 接收地址，支持将 Emby `library.new` 新片入库与 `playback.start` 播放事件实时推送到 Telegram。
- **防倒卖风控体系**：内置滑动时间窗风控引擎，实时统计单账号在设定窗口内的**不同 IP 数**与**跨地区/省份跳变数**，触发阈值自动记录风控事件并推送 Telegram 告警，可选**自动封禁账号并踢出在线会话**。
- **全景实时观影 & 用户级请求日志**：后台「正在观影」面板实时展示媒体标题、播放进度条、客户端类型、IP 与归属地、已用流量与在线设备数；「请求日志」精确记录并支持按**具体分享账号**搜索与筛选。
- **宝塔 / Nginx 反代自检与配置生成**：面板「设置 → 反代自检与配置」可实时检测真实 IP、可信代理命中与 `Range` 头透传状态，并一键复制防缓冲 Nginx 配置。
- **专属固定入口 + 无感切服 + 分用户隐藏媒体库**：为朋友分配专属后缀（如 `https://emby.example.com/alice`），客户端只需填这一个地址；朋友登录网页拖拽即可切换 Emby 服（**正在看片时不会中断，关闭视频后自动生效**）；支持按分享账号隐藏指定媒体库（在代理 `/Users/{id}/Views` 时实时过滤）。
- **精细配额与兑换码**：有效期（含续期）、流量额度与每月固定重置日、同时在线设备上限、全局限速、客户端黑/白名单、批量生成**续期码**与**开号兑换码**、加密备份/还原与手机端自适应 UI。

---

## 架构与流量路径

```mermaid
flowchart LR
    Client["Emby 客户端 / 播放器<br/>(SenPlayer / Forward / Hills / Yamby)"]
    Master["维昼主控 Master<br/>面板 · 分享账号鉴权 · 三网路由决策"]
    Edge["轻量从机 Agent (VPS / NAT)<br/>仅 ~20MB 内存 · 零数据库"]
    Emby["上游 Emby 源站"]
    Danmaku["上游弹幕 API<br/>(可限特定节点 IP)"]

    Client -- "登录 / 海报 / 弹幕(/dm/...)" --> Master
    Client -. "视频播放流 307 跳转直连<br/>(AES-256-GCM 票据)" .-> Edge
    Master -- "全链路 / 弹幕加密出口隧道<br/>(Fail-Closed 防泄露)" --> Edge
    Edge -- "独立 HTTP/1.1 回源" --> Emby
    Edge -- "指定出口 IP 访问" --> Danmaku
```

---

## 快速部署

### 方式一：Docker Compose（推荐）

#### A. 从源码一键构建部署（推荐测试与二次开发）

仓库根目录已内置 [`compose.yaml`](compose.yaml)，直接拉取仓库并构建启动：

```bash
git clone https://github.com/2815338930/EMBY.git
cd EMBY
docker compose up -d --build
docker compose logs --tail 50 weizhou
```

#### B. 使用 GHCR 预构建镜像（需先发布 Release Tag）

首次启动时容器会自动生成 5 个独立随机密钥并持久化保存在 `./data/.meridian-secrets`，无需手动拼接复杂环境变量：

```yaml
services:
  weizhou:
    image: ghcr.io/2815338930/weizhou:latest
    container_name: weizhou
    restart: unless-stopped
    ports:
      - "9090:9090"
    volumes:
      - ./data:/app/data
    environment:
      - TZ=Asia/Shanghai
```

启动并查看首次初始化令牌（`SETUP_TOKEN`）：

```bash
docker compose up -d
docker compose logs weizhou
```

打开 `http://<服务器IP>:9090`，使用日志中打印的 `SETUP_TOKEN` 创建管理员账号即可开始使用（生产环境建议在前端反代 HTTPS 或在面板内直接配置域名与 TLS 证书）。

> **升级镜像**：源码部署执行 `git pull && docker compose up -d --build`；镜像部署执行 `docker compose pull && docker compose up -d` 即可平滑升级，数据库与配置自动迁移保留。

### 方式二：Linux 一键安装脚本（裸机 systemd）

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/2815338930/EMBY/master/install.sh)
```

---

## 添加轻量从机（VPS / NAT 小鸡）

在主控面板进入 **节点 → 添加从机**，填写**节点名称**与**对外端口**（NAT 机填外网映射端口，并按需指定监听端口），点击创建后直接复制面板生成的一键安装命令到目标服务器执行：

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/2815338930/EMBY/master/install.sh) agent \
  --master https://你的主机面板域名 \
  --id 1 \
  --token 节点密钥 \
  --port 19090
```

彻底卸载从机（兼容 Debian / Ubuntu / CentOS 与 Alpine `ash`，不影响主机）：

```bash
curl -fsSL https://raw.githubusercontent.com/2815338930/EMBY/master/uninstall-agent.sh | sh
```

---

## 从源码构建

需要 Go `1.26.11+` 与 Node.js `22+`（如需修改前端 UI）：

```bash
# 如修改了 ui/ 前端代码，先构建内嵌静态资源
cd ui && npm ci && npx vite build && cd ..

# 编译单文件二进制（零 CGO）
CGO_ENABLED=0 go build -trimpath -buildvcs=false -o yundu ./cmd/yundu
```

裸跑二进制前请设置 5 个互不相同的 32+ 字节密钥：`JWT_SECRET`、`UPSTREAM_HEADER_KEY`、`DYNAMIC_ROUTE_KEY`、`MERIDIAN_SECRET_KEY`、`SETUP_TOKEN`，然后运行 `./yundu --port 9090 --db ./data/yundu.db`。更多说明见 [docs/wiki](docs/wiki)。

---

## 版本与开源致谢

- 最新发布：`v1.8.11` · [完整更新记录](CHANGELOG.md) · [Releases](https://github.com/2815338930/EMBY/releases/tag/v1.8.11)
- **开源协议**：[MIT License](LICENSE)
- **致谢上游**：维昼基于 [snnabb/Meridian](https://github.com/snnabb/Meridian) `v1.14.2`（MIT）二次开发，完整保留原作者版权声明；上游原始说明见 [docs/MERIDIAN-README.md](docs/MERIDIAN-README.md)。
- **定位说明**：本项目面向个人多线路 Emby 体验优化与亲友小范围分享，请遵守所在地区法律法规及上游媒体服务器的使用条款。
