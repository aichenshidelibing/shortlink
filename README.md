# Shortlink 1.5 - 高安全短链服务
🔗 一个基于 Go 的短链系统，提供公开短链创建、动态管理后台、API Key 接入、通知告警、举报处理和多层安全防护。

📖 **[API 文档与调用指南](./API.md)**：工作原理、鉴权、参数与响应、批量创建、自助管理、后台 API，以及 curl / Python / JavaScript 示例。

当前发行版本：**1.5** · [版本记录](./CHANGELOG.md#v1-5) · [安装 / 升级 / 卸载说明](./docs/OPERATIONS.md)

## 特性

- **公开创建短链**：无需注册即可创建短链，可配置隐私确认、Cap 自托管人机验证、异常访问升级 Cloudflare Turnstile。
- **短链能力**：支持自定义短码、访问密码、过期时间、一次性链接、二维码展示。
- **动态管理后台**：管理入口使用动态后缀，可手动/定时轮换，内部别名禁止直连。
- **管理员安全**：固定管理员账号、bcrypt 密码、TOTP 双因素认证、Session Cookie。
- **API Key 接入**：支持 `X-API-Key` 与 `Authorization: Bearer` 两种鉴权方式；提供完整的 `/api/v1` 开发者接口，覆盖单条/批量创建、名下短链分页查询与搜索、详情查看、更新启停、单条/批量删除、点击统计、短码可用性校验、URL 策略预检以及实时配额查询（`/api/v1/me`）。参见 [API 接入](#api-接入) 与 [完整 API 文档](./API.md)。
- **通知系统**：支持飞书、Telegram、钉钉、企业微信、Bark、Discord、Email、通用 Webhook。
- **用户消息公告**：后台可配置公开页消息，支持 info/success/warn/danger 等级和浅/深色主题。
- **举报与审核**：公开页可举报短链，后台可人工处理或自动处理。
- **安全防护**：AES-GCM 加密 URL/IP，TOTP secret 加密存储，DFA 敏感词检测，IP 限速封禁，Cap + Turnstile 自适应验证码。
- **运行状态**：公开页和后台均可查看服务可用性/系统状态。
- **网络隔离与雷池 WAF 支持**：Docker Compose 默认仅绑定 `127.0.0.1`；安装脚本内置 **雷池 WAF (SafeLine)** 双向连通性检查，可自动探测雷池容器可访问且宿主机可监听的网桥/内网 IP（避开雷池无法访问的 `127.0.0.1` 和 `0.0.0.0`）。

---

## 部署架构

```text
[Internet]
    ↓
[Nginx / Caddy / 雷池 WAF (SafeLine) / Cloudflare]
    ↓  只需要反代 Shortlink 主服务域名
[HTTP_BIND:HTTP_PORT] → [Go App:8080]
  ├─ 本机反代模式：127.0.0.1:HTTP_PORT
  └─ 雷池 WAF 模式：自动探测的网桥/内网 IP（如 172.30.0.1 / 172.22.222.1 / 172.17.0.1）
                           ├─ /cap/*  →  内部反代到 Cap Standalone:3000
                           ├─ MySQL:3306（Docker 内网）
                           └─ Redis:6379（Docker 内网）

[Cap Dashboard]
    └─ 仅绑定宿主机 127.0.0.1:CAP_HTTP_PORT，作为本机管理入口，不建议暴露公网
```

默认 Compose 会把应用端口绑定到宿主机 `127.0.0.1`，避免绕过反代直接暴露后台。如果前端接入容器化部署的 **雷池 WAF (SafeLine)**，可在 `deploy.sh` 中选择「雷池 WAF 模式」自动探测并监听雷池可达的宿主机网桥/内网 IP。生产环境请在前面配置 HTTPS 反向代理。

> Cap 不需要单独准备公网域名。公开页面和 Cap widget/API 统一走 Shortlink 的同源路径 `/cap/`，你的公网反代只需要指向 Shortlink 主服务即可。Cap 控制台端口默认也是 `127.0.0.1` 随机高位端口，只用于本机管理。

---

## 从 GitHub 拉取项目

原始仓库地址：

```bash
git clone https://github.com/aichenshidelibing/shortlink.git
```

加速站地址（使用 gh-proxy）：

```bash
git clone https://gh-proxy.com/https://github.com/aichenshidelibing/shortlink.git
```

如果你已经克隆过仓库，也可以直接更新：

```bash
git pull --ff-only origin main
```

## 部署指南

### 前置条件

- Docker >= 20.10
- Docker Compose v2 或 `docker compose` 插件
- Docker Buildx 插件 >= 0.17.0（缺失或版本过低时安装脚本会通过 APT / DNF / YUM 自动升级；非 root 用户需要 sudo）
- Python 3.9+、Git、Bash（部署及管理脚本需要）
- Go 1.26（仅本地开发需要；Docker 构建会使用 Go 1.26.5）
- 建议内存 >= 1GB
- 生产环境建议准备域名和 HTTPS 反代

### 统一管理入口（1.5 新增）

```bash
bash manage.sh
```

菜单选择 **1 安装 / 2 检查并升级 / 3 完整卸载**，自动执行对应脚本。也可直接运行：

| 操作 | 命令 | 说明 |
| --- | --- | --- |
| 安装 | `bash manage.sh install` | 调用现有安装向导 `deploy.sh` |
| 升级 | `bash update.sh` | 同时检查本体代码、所有配置的服务/基础镜像，有变化才应用 |
| 仅检查 | `bash update.sh --check` | fetch/pull 到本地缓存，不切换代码或重启 |
| 卸载 | `bash uninstall.sh` | 确认后删除项目容器、卷、网络、可清理镜像、配置、备份及安装目录 |
| 查看版本 | `bash manage.sh version` | 当前为 `1.5` |

升级会备份配置与 MySQL，并保留密钥和数据卷；镜像检查在仓库配置的 tag 内比较内容变化，不自动跨主版本。卸载会永久删除短链数据和源码目录，运行时要求输入项目确认文字；其他项目和共用 Docker 资源保留。完整流程、清理边界、保留源码参数及失败恢复见 **[操作文档](./docs/OPERATIONS.md)**。

升级检查会区分“仓库已最新”“同版本代码修订”和“发行版本更新”，并单独核对容器实际构建，先手动 `git pull` 也能识别旧容器。镜像拉取失败默认尝试最多 3 次，随后继续检查其余镜像；有缓存可继续使用并警告远端未确认，无缓存则在最后汇总并停止应用。卸载逐项处理并汇总错误，失败保留目录供重试；external 卷/网络、其他容器使用的镜像和无关镜像别名保留。重试、超时及缓存规则见 [操作文档](./docs/OPERATIONS.md#image-pull-retries)。

### 一键部署（推荐）

推荐使用 `deploy.sh`，它会一次性完成应用、MySQL、Redis、Cap Standalone 和 Cap Valkey 的安装配置，不需要你手动去 Cap 后台一步一步创建密钥。

```bash
# 1. 进入项目目录
cd shortlink

# 2. 运行一键部署脚本
bash deploy.sh
```

脚本会依次处理：

1. **检查 Docker / Docker Compose**
   - 如果本机没有 Docker，脚本会尝试自动安装。
   - 如果 Docker Compose 不可用，会提示你安装 Compose v2。

2. **预拉取镜像**
   - Go 构建镜像：`golang:1.26.5-alpine3.24`
   - 运行基础镜像：`alpine:3.24`
   - 数据库：`mysql:8.4`
   - 缓存：`redis:8.8.0-alpine`
   - 验证码：`tiago2/cap:latest`
   - Cap 存储：`valkey/valkey:9-alpine`

3. **生成安全密钥**
   - 管理员密码由你输入。
   - `ENCRYPTION_KEY`、`ADMIN_SESSION_SECRET`、数据库密码、Redis 密码、Hashids Salt、Cap Admin Key 等会自动生成。
   - 如果已经存在 `.env`，脚本会安全解析并复用其中的密钥，避免重复部署时破坏已有数据。

4. **填写必要配置与监听地址**
   - 管理员密码：用户名固定为 `admin`。
   - 对外访问端口：例如 `8080` 或 `18080`。
   - 监听地址（`HTTP_BIND`）：
     - **模式 1（默认）**：`127.0.0.1`，适合同机宿主机 Nginx / Caddy 反代。
     - **模式 2（雷池 WAF / SafeLine）**：脚本会自动检测运行中的雷池容器（如 `safeline-tengine`），按优先级收集雷池网桥网关、Docker 网桥和宿主机私网 IP（自动排除 `127.0.0.1`、`0.0.0.0` 和链路本地地址），在宿主机临时绑定该 IP 启动探针，并从雷池容器内部发起实测 HTTP 请求，确认**雷池能访问且本机能监听**后写入 `HTTP_BIND`。
     - **模式 3（自定义 IP）**：手动输入本机网卡 IPv4 地址（脚本会校验本机是否可绑定监听）。
   - 数据库用户名和数据库名。
   - Cap 本地管理端口：默认随机高位端口，并且只绑定 `127.0.0.1`，不要暴露公网。

5. **选择通知渠道**
   - 支持飞书、Telegram、钉钉、企业微信、Bark、Discord、Email、通用 Webhook。
   - 通知渠道会用于发送管理后缀变更、登录提醒等安全消息。
   - 如果暂时不想配置，可以选择 `0` 跳过，并确认跳过。

6. **写入本地配置**
   - `.env`：Docker Compose 使用的环境变量，包含真实密钥，已被 `.gitignore` 和 `.dockerignore` 排除。
   - `configs/config.yaml`：本地可读配置备份，同样包含敏感值，不要提交到公开仓库。

7. **启动容器**
   - `shortlink-app`：Go 主服务。
   - `shortlink-mysql`：MySQL。
   - `shortlink-redis`：Redis。
   - `shortlink-cap`：Cap Standalone 验证码服务。
   - `shortlink-cap-valkey`：Cap 使用的 Valkey 存储。

8. **自动初始化 Cap**
   - 脚本会登录 Cap Dashboard API。
   - 自动创建 Shortlink 使用的 Cap Site Key / Secret Key。
   - 自动写回 `.env` 和 `configs/config.yaml`。
   - 如果旧的 Cap Site Key 已失效，脚本会检测到并自动重新创建。
   - 应用侧使用 `/cap/<siteKey>/` 同源路径访问 Cap，不需要单独的 Cap 公网域名。

部署成功后会看到类似输出：

```text
访问地址: http://127.0.0.1:18080
管理后台: 查看 docker compose logs app 中的 Admin suffix，然后访问 http://127.0.0.1:18080/{suffix}/
Cap 控制台: http://127.0.0.1:xxxxx（本机随机端口，不暴露公网）
Cap 公网页面/组件统一走 Shortlink 同域反代: /cap/
```

通知渠道测试会发送一条包含 6 位验证码的测试消息，必须输入正确验证码后才会继续部署。若你选择跳过通知，后续可以通过日志查看管理后缀。

#### 雷池 WAF (SafeLine) 接入说明

雷池 WAF 默认运行在独立的 Docker 容器网络中，**容器内部无法通过 `127.0.0.1` 或 `0.0.0.0` 访问宿主机端口**，因此需要让 Shortlink 监听在雷池容器能够直达的网桥/内网 IP（常见如 `172.30.0.1`、`172.22.222.1`、`172.17.0.1` 或宿主机内网网卡 IP）。

1. **安装时自动配置**：运行 `bash deploy.sh`，脚本检测到雷池容器后会自动默认推荐选项 `2) 雷池 WAF (SafeLine) 模式`，并执行双向探测（检查本机可监听 + 雷池容器内部可访问）。
2. **独立探测诊断**：无需重装，可随时单独检测当前机器上雷池可达且本机可监听的 IP：

```bash
bash deploy.sh check-safeline
```

3. **雷池后台配置上游服务器**：
   - 在雷池控制台「防护应用」中添加站点，上游服务器填写部署输出的实际地址，例如：`http://172.22.222.1:18080`（或探测到的 `172.30.0.1:18080` / `172.17.0.1:18080`）。
   - Shortlink 已默认信任 `10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16` 私网反代头，能够自动识别雷池转发的 `X-Forwarded-For` / `X-Forwarded-Host` / `X-Forwarded-Proto`。
   - 如宿主机开启了 UFW / firewalld，请确保允许来自雷池 Docker 网桥到 `<HTTP_BIND>:<HTTP_PORT>` 的 TCP 访问，切勿将该端口直接开放到公网网卡。

#### 反向代理示例（Nginx）

生产环境建议只把 Shortlink 主服务暴露给公网，例如：

```nginx
server {
    listen 443 ssl http2;
    server_name s.example.com;

    ssl_certificate     /path/fullchain.pem;
    ssl_certificate_key /path/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:18080;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
    }
}
```

不需要额外给 Cap 配置 `cap.example.com`。`/cap/` 已由 Shortlink 主服务内部代理到 Cap 容器。

### 手动部署

```bash
# 1. 准备 .env 或 configs/config.yaml
# 至少需要 ADMIN_PASSWORD 和 ENCRYPTION_KEY

# 2. 构建并启动
docker compose up --build -d
```

### 构建失败排查

安装脚本会先运行 `docker buildx version`，插件缺失或低于 `0.17.0` 时自动安装或升级，通过检查后继续部署，无需预先手动安装 Buildx。支持 APT、DNF、YUM；root 用户直接安装，非 root 用户通过 sudo 提权。APT 会优先选择匹配现有 Docker 来源的包，并禁止卸载已有软件；脚本不会主动重启 Docker。若系统软件源仍提供过旧版本，脚本会自动尝试安装 Docker 官方 `v0.17.0` 发布包。

自动安装或复检失败时，脚本才会停止并给出手动处理指引。如果手动运行 Compose 时出现 `Docker Compose requires buildx plugin to be installed`，可重新运行 `bash deploy.sh` 让安装向导自动补齐插件，或手动安装：

```bash
# Docker 官方 APT 仓库（非 root 用户需加 sudo）
apt-get update && apt-get install -y docker-buildx-plugin

# 使用发行版 docker.io 时，改为安装以下包
apt-get update && apt-get install -y docker-buildx
```

如果同时出现 `Image shortlink_-app Building` 和 `invalid reference format`，是旧安装器生成的项目名末尾多了 `_`，Compose 自动拼接出了非法镜像名。更新后的配置显式使用 `shortlink-app:<项目名>`，同时修正新安装的项目名生成逻辑。

已经生成 `.env` 的安装保留原来的 `COMPOSE_PROJECT_NAME`，避免切换数据卷。更新文件、安装 Buildx 后，在项目目录执行 `docker compose up --build -d` 即可重试，无需删除数据卷。`index.html` 的 `read/write on closed pipe` 通常是构建提前终止的连带报错，无需删除或重建 HTML 文件。

### 常用命令

```bash
# 检测雷池 WAF 可访问且本机可监听的 IP
bash deploy.sh check-safeline

# 检查本体与全部镜像后按需升级；兼容 bash deploy.sh upgrade
bash update.sh

# 统一安装 / 升级 / 卸载菜单
bash manage.sh

# 查看日志
docker compose logs -f app

# 查看管理后缀
docker compose logs app | grep "Admin suffix"

# 停止服务
docker compose down
```

---

## 首次启动流程

### 1. 绑定 TOTP

首次初始化管理员后，服务日志只会提示 TOTP 待绑定，不会输出包含密钥的 `otpauth://` URI。

请先登录后台，再到设置/TOTP 页面查看绑定信息，并添加到 Google Authenticator、Microsoft Authenticator、Authy 等验证器。

### 2. 获取管理入口

管理后台入口为：

```text
http://your-domain/{admin_suffix}/
```

后缀来源：

- 部署脚本配置的通知渠道会收到后缀变更通知；
- 或查看日志中的 `Admin suffix` 字段。

> 当前代码没有实现“通过机器人命令查询后缀”的入站 Bot 功能。Telegram/飞书等只作为出站通知渠道。

### 3. 登录后台

访问 `/{admin_suffix}/`，使用：

- 用户名：`admin`
- 密码：部署时设置的管理员密码
- TOTP：启用 TOTP 后登录时需要

### 4. 完成后台配置

建议检查：

- TOTP 是否已验证启用
- 通知渠道是否正确
- Cloudflare Turnstile（可选）
- 公开页背景/图标/用户消息
- 短链默认长度
- 限速、白名单、敏感词和举报处理策略

---

## 使用指南

### 创建短链

访问首页：

```text
http://your-domain/
```

支持：

| 功能 | 说明 |
|------|------|
| 自定义短码 | 4-32 位，需与已有短码和管理后缀不冲突 |
| 访问密码 | 访问时需要输入密码 |
| 过期时间 | 默认可选永不过期、1 小时、1 天、7 天、30 天；实际选项、默认 TTL、最大 TTL、是否允许永不过期均可在后台动态配置 |
| 一次性链接 | 第一次成功访问后自动禁用 |
| 二维码 | 创建成功后显示短链二维码 |
| 举报 | 用户可提交短链举报 |

### 人机验证：Cap + Turnstile

本项目默认使用 [Cap](https://github.com/tiagozip/cap) 作为日常验证码。Cap 是自托管的轻量 Proof-of-Work 验证方案，适合减少普通用户受到第三方验证码打扰的频率。

当前策略：

1. **普通访问**：使用 Cap。
   - 前端加载 `/cap/assets/widget.js`。
   - 浏览器完成 Cap challenge 后拿到 token。
   - 后端使用 Cap Secret 调用 Cap `siteverify` 校验 token。

2. **异常访问**：可升级到 Cloudflare Turnstile。
   - 例如同一 IP 多次验证码失败时，服务端会进入短期风险窗口。
   - 只有配置了 `CF_ENABLED=true`、`CF_SITE_KEY`、`CF_SECRET_KEY` 后，才会真正要求 Turnstile。
   - 如果没有配置 Turnstile，不会把用户锁死在无法完成的验证流程里。

3. **API Key 接口**：不使用浏览器验证码。
   - `/api/v1/links` 和 `/api/v1/links/batch` 依赖 API Key 权限、额度和域名策略。
   - 这是为了方便程序化调用，避免服务端 API 被浏览器组件限制。

Cap 相关环境变量：

| 变量 | 说明 |
|------|------|
| `CAPTCHA_ENABLED` | 是否启用验证码，部署脚本默认启用 |
| `CAPTCHA_PROVIDER` | 默认 `cap` |
| `CAPTCHA_MODE` | 默认 `adaptive` |
| `CAPTCHA_NORMAL_PROVIDER` | 普通验证提供方，默认 `cap` |
| `CAPTCHA_ESCALATION_PROVIDER` | 异常升级提供方，默认 `turnstile` |
| `CAPTCHA_FAILURE_THRESHOLD` | 连续失败多少次后进入风险窗口 |
| `CAPTCHA_RISK_WINDOW_SECONDS` | 风险窗口持续秒数 |
| `CAP_SITE_KEY` | Cap Site Key，由脚本自动创建 |
| `CAP_SECRET_KEY` | Cap Secret Key，由脚本自动创建，请勿公开 |
| `CAP_API_ENDPOINT` | 前端使用的同源 Cap API 路径，例如 `/cap/xxxx/` |
| `CAP_VERIFY_URL` | 后端容器内访问 Cap 的 siteverify URL |
| `CAP_ADMIN_KEY` | Cap 控制台管理密钥，请勿公开 |
| `CAP_HTTP_PORT` | Cap 控制台本机端口，只绑定 `127.0.0.1` |

如果你不想使用 Cap，可以在 `.env` 中设置：

```env
CAPTCHA_ENABLED=false
```

然后重新启动：

```bash
docker compose up -d app
```

但不建议在公开服务中完全关闭验证码。更推荐保留 Cap，必要时再配置 Turnstile 作为异常升级验证。

### API 接入

Shortlink 提供面向服务端/脚本集成的 **`/api/v1`** 开发者接口，以及面向单条短链编辑令牌的自助管理接口。完整字段定义、公开验证码流程、管理后台 API 及 Python / JavaScript 完整示例请见 **[API 文档与调用指南](./API.md)**。

#### 1. 鉴权方式

在动态管理后台「API Keys」页面创建密钥后，可通过以下**任意一种**请求头鉴权（无需验证码和隐私确认，仍受权限、额度、IP 限速与域名策略约束）：

```http
X-API-Key: sl_你的密钥
```

或标准 Bearer Token：

```http
Authorization: Bearer sl_你的密钥
```

#### 2. 权限列表

所有 `/api/v1` 资源读写均严格隔离在**当前 API Key 自己创建的短链范围内**，无法越权查看或修改其他 Key 或公开页创建的短链：

| 权限 | 说明 | 是否扣减创建配额 |
| --- | --- | --- |
| `links:create` | 创建单条短链、检查短码可用性、URL 策略预检 | 创建扣 1 次；预检不扣 |
| `links:batch_create` | 批量创建短链（单批最多 50 条） | 按提交条数扣减 |
| `links:read_own` | 分页搜索名下短链、查看单条详情、短码/URL 预检 | 不扣减 |
| `links:update_own` | 更新名下短链（目标 URL、密码、有效期、一次性、启停状态、二维码文字） | 不扣减 |
| `links:delete_own` | 删除单条或批量删除名下短链（单批最多 50 条） | 不扣减 |
| `stats:read_own` | 查看名下短链点击统计（支持 `1~90` 天） | 不扣减 |
| `*` | 拥有以上全部 `/api/v1` 权限 | 同各接口规则 |

#### 3. `/api/v1` 接口一览

| 方法 | 路径 | 所需权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/api/v1/me` | 任意有效 Key | 查询当前 Key 元数据、权限列表、域名策略及分钟/日/月实时配额余量 |
| `POST` | `/api/v1/links` | `links:create` | 创建单条短链，返回 `short_url`、`edit_token`、`manage_url`、有效期与二维码配置 |
| `POST` | `/api/v1/links/batch` | `links:batch_create` | 批量创建短链（1–50 条），支持 `options.continue_on_error` |
| `GET` | `/api/v1/links` | `links:read_own` | 分页查询当前 Key 创建的短链；支持 `page`、`size`(≤100)、`q`(搜索短码/域名/二维码文字)、`status`(`active`/`disabled`/`expired`) |
| `GET` | `/api/v1/links/:code` | `links:read_own` | 获取当前 Key 名下单条短链详情（含解密后的原始 `url`、点击量、状态、风险等级等） |
| `PATCH` | `/api/v1/links/:code` | `links:update_own` | 局部更新名下短链（支持 `url`、`password`、`clear_password`、`ttl`/`expires_at`、`is_once`、`visibility`、`status` 0禁用/1启用、`qr_text`、`qr_template`） |
| `DELETE` | `/api/v1/links/:code` | `links:delete_own` | 删除名下单条短链并使缓存失效、进入短码回收冷却 |
| `POST` | `/api/v1/links/batch-delete` | `links:delete_own` | 批量删除名下短链（`{"codes":[...]}`，最多 50 条），逐项返回结果 |
| `GET` | `/api/v1/links/:code/stats` | `stats:read_own` | 查看名下短链点击统计，支持 `?days=7`（范围 `1~90`），返回总点击、访客数、趋势、地域、来源、设备、浏览器、系统与小时分布 |
| `GET` | `/api/v1/codes/:code/available` | `links:create` 或 `links:read_own` | 预检自定义短码是否合法且未被占用/冷却 |
| `POST` | `/api/v1/urls/check` | `links:create` 或 `links:read_own` | 预检目标 URL 标准化结果、敏感词、域名策略与风险评分 |

#### 4. 常用调用示例

```bash
export BASE_URL='https://s.example.com'   # 替换为你的实际域名或部署地址
export API_KEY='sl_替换为后台创建的真实密钥'

# 1) 查询当前 API Key 信息与实时配额余量
curl -fsS "$BASE_URL/api/v1/me" \
  -H "Authorization: Bearer $API_KEY"

# 2) 创建短链（支持自定义短码、有效期、访问密码、一次性链接）
curl -fsS "$BASE_URL/api/v1/links" \
  -H "X-API-Key: $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"url":"https://example.com/docs","custom_code":"docs2026","ttl":86400}'

# 3) 批量创建短链（单批最多 50 条）
curl -fsS "$BASE_URL/api/v1/links/batch" \
  -H "X-API-Key: $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{
    "items":[
      {"url":"https://example.com/a","ttl":86400},
      {"url":"https://example.com/b","custom_code":"b2026","is_once":true}
    ],
    "options":{"continue_on_error":true}
  }'

# 4) 分页搜索名下短链（支持 q 关键词与 status=active|disabled|expired）
curl -fsS "$BASE_URL/api/v1/links?page=1&size=20&q=example.com&status=active" \
  -H "Authorization: Bearer $API_KEY"

# 5) 修改名下短链（更新目标 URL 或切换启停 status: 0 禁用 / 1 启用）
curl -fsS -X PATCH "$BASE_URL/api/v1/links/docs2026" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"url":"https://example.com/v2/docs","status":1,"clear_password":true}'

# 6) 查询名下短链近 30 天点击统计
curl -fsS "$BASE_URL/api/v1/links/docs2026/stats?days=30" \
  -H "Authorization: Bearer $API_KEY"

# 7) 删除单条 / 批量删除名下短链
curl -fsS -X DELETE "$BASE_URL/api/v1/links/docs2026" \
  -H "Authorization: Bearer $API_KEY"

curl -fsS "$BASE_URL/api/v1/links/batch-delete" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"codes":["docs2026","b2026"]}'

# 8) 创建前预检短码可用性与 URL 风险策略
curl -fsS "$BASE_URL/api/v1/codes/my-link/available" \
  -H "Authorization: Bearer $API_KEY"

curl -fsS "$BASE_URL/api/v1/urls/check" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"url":"example.com/landing"}'
```

> 除了通过 API Key 管理名下短链外，创建响应仍会返回一次性 `edit_token` 与 `manage_url`，方便分享给终端用户在 `/manage` 或 `/api/links/:code/manage` 中自助编辑或删除该单条短链。公开免 Key 创建（`POST /api/links`）及站点级管理后台 API 详见 **[API.md](./API.md)**。

---

## 管理后台功能

| 模块 | 功能 |
|------|------|
| 总览 | 总链接数、总点击量、举报数、封禁数 |
| 短链管理 | 搜索筛选（按短码/状态）、复制、启停切换、多周期统计（7/30/90 天）、删除 |
| API Keys | 创建、编辑、查看与 cURL 示例、吊销、删除 API Key |
| 统计 | 查看短链多维点击统计（趋势、地域、来源、设备、浏览器、系统） |
| 安全 | 限流/举报阈值调整、IP 封禁解封、敏感词与正则白名单在线增删重载 |
| 举报 | 按状态筛选（待处理/已通过/已驳回/全部）、人工处理、Bot 自动处理 |
| 系统状态 | DB/Redis/运行时/容器/宿主资源概览 |
| 设置 | 管理后缀、短链长度、通知渠道、背景、版本、CF、用户消息等 |
| TOTP | 查看绑定信息并验证启用 |

---

## 配置说明

主要环境变量：

| 变量 | 必填 | 默认值 | 说明 |
|------|------|--------|------|
| `ADMIN_USERNAME` | 否 | `admin` | 管理员用户名 |
| `ADMIN_PASSWORD` | 是 | - | 管理员密码 |
| `ENCRYPTION_KEY` | 是 | - | 加密密钥，至少 32 字节随机值 |
| `ADMIN_SESSION_SECRET` | 否 | `ENCRYPTION_KEY` | Session 签名密钥 |
| `HTTP_BIND` | 否 | `127.0.0.1` | 宿主机绑定地址；接入雷池 WAF 时填网桥/内网 IP（可通过 `bash deploy.sh check-safeline` 自动探测） |
| `HTTP_PORT` | 否 | `8080` | 宿主机访问端口 |
| `SERVER_PORT` | 否 | `8080` | 容器内服务端口 |
| `DB_USER` / `DB_PASSWORD` / `DB_NAME` | 否 | 见 compose | MySQL 配置 |
| `REDIS_PASSWORD` | 否 | 空 | Redis 密码 |
| `HASHIDS_SALT` | 否 | 自动派生 | 短码相关盐值 |
| `CF_ENABLED` / `CF_SITE_KEY` / `CF_SECRET_KEY` | 否 | 关闭 | Cloudflare Turnstile，作为异常访问升级验证 |
| `CAPTCHA_ENABLED` | 否 | `true`（deploy.sh） | 是否启用人机验证 |
| `CAP_SITE_KEY` / `CAP_SECRET_KEY` | 否 | 自动创建 | Cap 站点密钥，Secret 不要公开 |
| `CAP_API_ENDPOINT` | 否 | `/cap/<siteKey>/` | 前端同源 Cap API 路径 |
| `CAP_HTTP_PORT` | 否 | 随机高位端口 | Cap 控制台本机端口，仅绑定 `127.0.0.1` |

通知渠道环境变量包括：

- 飞书：`FEISHU_ENABLED`、`FEISHU_WEBHOOK`、`FEISHU_SECRET`
- Telegram：`TELEGRAM_ENABLED`、`TELEGRAM_BOT_TOKEN`、`TELEGRAM_CHAT_ID`
- 钉钉：`DINGTALK_ENABLED`、`DINGTALK_WEBHOOK`、`DINGTALK_SECRET`
- 企业微信：`WECOM_ENABLED`、`WECOM_WEBHOOK`
- Bark：`BARK_ENABLED`、`BARK_KEY`、`BARK_ENDPOINT`
- Discord：`DISCORD_ENABLED`、`DISCORD_WEBHOOK`
- Email：`EMAIL_ENABLED`、`EMAIL_HOST`、`EMAIL_PORT`、`EMAIL_USER`、`EMAIL_PASS`、`EMAIL_FROM`、`EMAIL_TO`
- 通用 Webhook：`WEBHOOK_ENABLED`、`WEBHOOK_URL`、`WEBHOOK_SECRET`

> 注意：`.env` 和 `configs/config.yaml` 会包含真实密码、Token 和密钥。Docker 构建已通过 `.dockerignore` 排除这些文件，最终镜像只内置 `configs/docker.yaml` 的安全默认值；公开仓库中仍请使用模板文件，不要提交生产值。

---

## 通知与 Telegram 安全说明

当前通知系统只做出站发送：登录事件、管理后缀变更等消息会发到配置的渠道。

Telegram 当前不会接收命令，也没有“通过 Telegram 查询管理后缀”的接口。因此陌生人即使找到你的 Bot，也不能通过本服务主动获取管理入口。

仍需注意：

1. 不要泄露 Bot Token。
2. Telegram 建议使用管理员私聊 Chat ID。
3. 如使用群组，请确保是可信私有群，不要把 Bot 加入公开群。
4. 群内所有可见消息的人都能看到后缀变更通知。
5. 如果未来要实现入站命令，必须加 Chat/User allowlist 和 TOTP 二次校验。

---

## 安全策略

1. **数据加密**
   - 原始 URL 使用 AES-GCM 加密存储。
   - 点击 IP 使用 AES-GCM 加密存储。
   - TOTP secret 使用应用加密封装后存储。
   - API Key 只保存哈希。

2. **访问控制**
   - 管理后台使用动态后缀。
   - `AdminMux` 动态转发当前后缀到内部后台引擎。
   - 内部别名 `/__admin` 禁止外部直连。
   - TOTP 获取和验证接口需要管理员登录后访问。

3. **防护机制**
   - 敏感词 DFA 检测。
   - 根据违规等级封禁 IP。
   - Redis 限速。
   - Cap 自托管验证码默认启用。
   - Cloudflare Turnstile 可选，用于异常访问升级。
   - 安全响应头和 CSP 背景资源白名单。

4. **部署隔离**
   - Go 服务默认只绑定宿主机 `127.0.0.1`。
   - MySQL/Redis 位于 Docker 内部网络。
   - 建议使用反代统一处理 TLS、域名和公网访问。

---

## 项目结构

```text
shortlink/
├── cmd/server/main.go          # 服务入口、路由注册
├── internal/
│   ├── api/                    # 公开/管理/跳转 Handler
│   ├── auth/                   # API Key、Session、TOTP
│   ├── config/                 # 配置加载
│   ├── crypto/                 # 强/弱加密
│   ├── filter/                 # DFA 敏感词引擎
│   ├── middleware/             # 限流、封禁、后缀、认证、安全头
│   ├── model/                  # Gorm 模型
│   ├── notice/                 # 通知渠道 provider
│   ├── repository/             # 数据访问
│   ├── service/                # 业务逻辑
│   └── worker/                 # 点击异步写入
├── web/
│   ├── public/                 # 公开页静态文件
│   └── admin/                  # 管理后台静态文件
├── data/default-words.txt      # 默认敏感词
├── configs/config.yaml         # 本地配置（含敏感值时不要公开）
├── API.md                      # API 文档
├── VERSION                     # 发行版本 1.5
├── CHANGELOG.md                # 版本记录
├── docs/OPERATIONS.md           # 安装 / 升级 / 卸载与恢复说明
├── update.sh                   # 代码和镜像更新检查、备份升级
├── uninstall.sh                # 项目完整卸载
├── manage.sh                   # 统一管理菜单
├── scripts/lifecycle.py        # 生命周期实现
├── tests/test_lifecycle.py      # 隔离环境回归测试
├── Dockerfile                  # Go 1.26.5 / Alpine 3.24 多阶段构建，镜像内只复制 configs/docker.yaml
├── docker-compose.yml          # 容器名：shortlink-app、shortlink-mysql、shortlink-redis
└── deploy.sh                   # 一键部署脚本
```


## 新增功能说明

本版本新增/增强了以下能力：

- **智能 URL 标准化**：用户可输入 `example.com/path`，后端会统一规范化为安全的 `https://...`，并拒绝非 HTTP(S)、控制字符、用户信息、内网/本地 IP 等高风险目标。
- **用户自助管理短链**：创建短链后会返回一次性的 `manage_url`，用户可通过该链接修改目标 URL、过期时间、密码、一次性状态、二维码文字或删除短链。
- **TTL 策略**：后台可设置默认 TTL、最大 TTL、是否允许永不过期、前台可选 TTL 列表。
- **风险确认页**：系统会对目标 URL 做风险扫描，可疑链接访问时先显示“即将访问外部链接”确认页，确认后才跳转；一次性链接不会在确认页阶段被消耗。
- **完整 `/api/v1` 开发者 API**：支持 `X-API-Key` 和 `Authorization: Bearer` 鉴权，除单条/批量创建外新增名下短链分页搜索、详情查看、局部更新（含启用/禁用）、单条/批量删除、1–90 天统计查询、短码可用性检查、URL 策略预检以及 `/api/v1/me` 实时配额查询。
- **雷池 WAF (SafeLine) 双向连通性部署**：`deploy.sh` 支持自动检测雷池容器并实测「雷池可达 + 本机可监听」的网桥/内网 IP，同时提供 `bash deploy.sh check-safeline` 独立诊断命令。
- **二维码策略**：后台可配置创建后是否直接显示二维码、是否允许用户自定义文字、默认文字/模板和管理员 Logo URL；用户只能做简单文字定制。
- **增强统计**：点击记录增加 referer host、设备、浏览器、系统、小时分布、匿名访客 hash 等字段，用于后台统计扩展。
- **审计日志**：管理员登录、设置保存、API Key 操作、域名操作、举报处理、解封等关键动作会写入审计日志，不记录密码/token/webhook/TOTP 等敏感值。
- **多域名管理**：后台可维护短链域名列表（`public` / `admin` / `both`、默认域名、HTTPS、启用状态）；当前实现主要提供后台 CRUD 和展示，短链生成仍使用当前请求 Host / `X-Forwarded-Host` 拼接 `short_url`，暂未根据域名表自动选择默认域名、强制 HTTPS 或限制 Host；短码仍全局唯一。

更多接口细节见 [API.md](./API.md)。

---

## 开发命令

```bash
# 构建本地二进制
make build

# 本地运行
make run

# 整理依赖
make tidy

# Docker 开发启动（容器名：shortlink-app、shortlink-mysql、shortlink-redis）
make dev

# 运行后端与脚本测试
make test
```

---

## 性能建议

| 场景 | 配置建议 |
|------|----------|
| 个人/小团队 | 1C2G，Docker Compose 单机部署 |
| 中小项目 | 2C4G，优化 MySQL/Redis 参数，反代加缓存 |
| 高并发 | 多实例横向扩展 Go 服务，外部 MySQL/Redis，前端静态资源 CDN |

---

## 常见问题

### 1. Cap 需要单独反代一个域名吗？

不需要。公网只需要反代 Shortlink 主服务。Cap 的公开组件和 API 走同源 `/cap/` 路径，Shortlink 会在内部把请求代理到 `shortlink-cap:3000`。

### 2. 为什么 Cap 控制台端口是随机的？

Cap 控制台属于管理入口，不建议使用默认 `3000` 暴露到公网。部署脚本会选择随机高位端口，并绑定到 `127.0.0.1`，例如：

```text
http://127.0.0.1:40871
```

如果你需要访问 Cap 控制台，请在服务器本机访问，或使用 SSH 隧道，不建议直接公网开放。

### 3. 部署后怎么确认 Cap 正常？

```bash
# 查看公开配置，确认 captcha_enabled=true 且 cap_api_endpoint 非空
curl http://127.0.0.1:18080/api/config

# 检查 Cap widget 资源
curl -I http://127.0.0.1:18080/cap/assets/widget.js

# Cap challenge 使用 POST
curl -X POST http://127.0.0.1:18080/cap/<siteKey>/challenge \
  -H 'Content-Type: application/json' \
  -d '{}'
```

`<siteKey>` 可以从 `/api/config` 返回的 `cap_api_endpoint` 中看到。

### 4. 管理后台地址在哪里？

管理后台不是固定 `/admin/`。真实入口是动态后缀：

```text
http://127.0.0.1:18080/{admin_suffix}/
```

查看方式：

```bash
docker compose logs app | grep "Admin suffix"
```

如果配置了通知渠道，后缀变更也会发送到通知渠道。

入口请保留末尾 `/`，`/__admin/` 是禁止外部直达的内部路径。旧部署出现跳转后 404 时，先使用带 `/` 的完整入口并升级应用。登录返回 `428` 表示需要先完成人机验证，并不表示密码错误；完成 Cap / Turnstile 验证后再登录，已启用 TOTP 时还需填写动态验证码。详见 [入口 404 排查](./docs/OPERATIONS.md#admin-entry)及[登录 428 排查](./docs/OPERATIONS.md#admin-login-captcha)。

### 5. 可以把 `.env` 和 `configs/config.yaml` 提交到 GitHub 吗？

不可以。它们包含管理员密码、数据库密码、Redis 密码、加密密钥、Cap Secret 等敏感信息。本项目已经在 `.gitignore` 和 `.dockerignore` 中排除了这些文件。

---

## 致谢

本项目的人机验证能力使用并集成了以下优秀开源项目：

- [tiagozip/cap](https://github.com/tiagozip/cap)：自托管、轻量的 Proof-of-Work CAPTCHA。Shortlink 使用 Cap 作为默认日常验证码，并通过同源 `/cap/` 路径集成其 widget、WASM 和验证 API。
- [mortspace/playcaptcha](https://github.com/mortspace/playcaptcha)：一个有趣的交互式验证码项目。感谢

同时感谢 Go、Gin、GORM、Redis、MySQL、Docker 等开源生态。

---

## 许可证

请根据你的实际项目授权补充 LICENSE。
