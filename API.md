# Shortlink API 文档与调用指南

当前发行版本 **1.5**；安装、升级、卸载见 [操作文档](./docs/OPERATIONS.md)。

本文说明工作原理、鉴权、参数、响应与调用流程。接口以 [路由注册](./cmd/server/main.go) 和当前已提交代码为准；后台配置会影响验证码、有效期、二维码和域名策略。

## 目录

- [快速接入](#quickstart)
- [工作原理](#principles)
- [通用约定与鉴权](#conventions)
- [公开配置、状态与验证码](#public-config)
- [创建短链](#create-link)
- [批量创建](#batch-create)
- [API Key 短链管理、统计与预检（/api/v1 扩展）](#v1-manage)
- [用户自助管理（编辑令牌）](#manage-link)
- [访问短链与举报](#redirect-report)
- [管理后台 API](#admin-api)
- [Python 与 JavaScript 示例](#sdk-examples)
- [错误处理与排查](#errors)
- [实现入口](#source-map)

<a id="quickstart"></a>

## 1. 快速接入

自动化脚本或服务端应用推荐使用 API Key：

1. 启动 Shortlink，确认能访问站点首页。
2. 从启动日志中的 `Admin suffix` 或通知消息取得当前管理后缀，访问 `/{suffix}/` 登录后台。
3. 在 API Keys 中创建密钥，按需勾选权限（如 `links:create`、`links:batch_create`、`links:read_own`、`links:update_own`、`links:delete_own`、`stats:read_own` 或 `*`）。
4. 使用 `X-API-Key` 或 `Authorization: Bearer` 请求头调用 `/api/v1`，保存响应中的短链及管理凭据。

```bash
# 站点根地址，不要带 /api 或管理后缀。
# 服务默认使用 8080 端口；若部署时选了 18080，请按实际端口修改。
export BASE_URL='http://127.0.0.1:8080'
export API_KEY='sl_替换为后台创建的真实密钥'

curl --fail-with-body -sS "$BASE_URL/api/v1/links" \
  -H "X-API-Key: $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"url":"https://example.com/docs","ttl":86400}'
```

成功时 HTTP 状态为 `200`。响应如下，随机短码和令牌仅为示意：

```json
{
  "code": 200,
  "data": {
    "short_code": "xk3Ab8",
    "short_url": "http://127.0.0.1:8080/xk3Ab8",
    "edit_token": "0123456789abcdef0123456789abcdef",
    "manage_url": "http://127.0.0.1:8080/manage?code=xk3Ab8&token=0123456789abcdef0123456789abcdef",
    "expires_at": "2026-12-30T12:00:00Z",
    "has_password": false,
    "is_once": false,
    "created_at": "2026-12-29T12:00:00Z",
    "qr_show_direct": true,
    "qr_text": "",
    "qr_template": "classic",
    "qr_logo_enabled": false,
    "qr_logo_url": ""
  }
}
```

打开 `short_url` 访问目标地址；打开 `manage_url` 修改或删除短链。`edit_token` 是该短链的管理凭据，只在创建响应中返回，请保存。API Key 路由无需隐私确认和验证码，但仍受权限、额度、IP 限速、域名和内容策略约束。

<a id="principles"></a>

## 2. 工作原理

### 2.1 创建：保存短码与目标 URL 的映射

```mermaid
flowchart TD
    A[客户端提交 URL] --> B[IP 限速与封禁检查]
    B --> C{调用入口}
    C -->|公开 API| D[验证码与隐私确认]
    C -->|API Key| E[密钥有效期、权限、额度检查]
    D --> F[URL 标准化、敏感词和域名风险策略]
    E --> F
    F --> G[验证有效期、密码和二维码参数]
    G --> H[校验自定义短码或生成随机短码]
    H --> I[加密 URL、哈希密码、生成编辑令牌]
    I --> J[保存 MySQL 映射]
    J --> K[返回短链与管理链接]
```

- **短码**：从 `a-zA-Z0-9` 中使用 `crypto/rand` 随机取字符，默认 6 位，后台可调整为 4–12 位。查询已有短码和回收冷却记录，避开保留路径与当前管理后缀，最多尝试 10 次。自定义短码默认 4–32 位字母、数字、`_`、`-`，也须通过冲突检查。当前创建路径使用随机短码，仓库中的 Hashids/Snowflake 辅助代码不参与此流程。
- **持久化**：MySQL 保存短码、AES-GCM 加密后的目标 URL、nonce、有效期、密码哈希、一次性状态、风险标记及编辑令牌。
- **密码**：使用 bcrypt 哈希；`visibility=2` 只是元数据，实际密码校验依据 `password` 生成的哈希。
- **编辑令牌与归属隔离**：16 字节随机数编码为 32 位十六进制字符串。任何持有「短码 + 编辑令牌」的用户都可通过 `/api/links/{code}/manage` 管理该单条短链；由 API Key 创建的短链同时会记录 `created_by_api_key_id`，该 API Key 本身也可直接通过 `/api/v1/links/{code}` 读取、修改、查看统计或删除名下短链（无法跨 Key 越权访问）。
- **二维码**：后端返回样式和文字等元数据，公开页在浏览器中编码 `short_url`。当前没有独立二维码图片下载 API，第三方可使用自己的二维码库。

### 2.2 访问：检查状态后返回重定向

```mermaid
flowchart TD
    A[GET /短码] --> B[读取数据库记录及 Redis 缓存]
    B --> C{有效且未过期、未使用?}
    C -->|否| D[404 HTML 页面]
    C -->|是| E{需要密码且尚未验证?}
    E -->|是| F[返回密码页并等待表单提交]
    E -->|否| G{需要风险确认?}
    G -->|是| H[返回确认页并等待用户确认]
    G -->|否或已确认| I{一次性链接?}
    I -->|是| J[数据库条件更新消费链接]
    J -->|成功| K[302 Location: 目标 URL]
    J -->|已被消费| D
    I -->|否| K
```

即使命中 Redis，解析仍查询数据库以检查启用、有效期和使用状态。仅非一次性、无密码且永久有效的链接会缓存解密后的 URL，缓存 24 小时；修改、删除会使缓存失效。Redis 中可能存在明文 URL，应保持内网隔离。

一次性链接在通过密码和风险确认后，通过数据库条件更新写入 `used_at` 并禁用。并发访问中只有更新成功的请求可最终跳转。展示密码页或确认页不会消耗链接；链接在发出跳转响应前被消费，不等待目标网站加载成功。有效期在每次解析时检查，另有每小时执行的过期清理任务。

### 2.3 URL 与风险策略

标准化会给 `example.com/path`、`//example.com/path` 补上 HTTPS，统一域名大小写、国际化域名及默认端口。仅允许 HTTP(S)，拒绝 URL 用户信息、内部空白/控制字符、常见本地域名及私网、回环等 IP 字面量。

随后执行敏感词、可选内容审核和域名风险判断。内置扫描器使用 URL 特征和 DNS IPv4 解析评分，不抓取目标网页；内网解析、高风险分数或阻止列表可导致拒绝创建，中等风险可保存为需确认的链接。该检查属于启发式判断，不能证明网站安全。

API Key 的 `denied_domains` 优先于该 Key 的 `allowed_domains`；全局域名策略则先匹配全局允许列表，再匹配全局阻止列表和风险分数。这是两组独立规则。

### 2.4 返回域名

`short_url` / `manage_url` 取本次请求 Host 和 TLS 状态；启用 `server.trusted_proxy` 时，还采用 `X-Forwarded-Host` 第一个值和 `X-Forwarded-Proto: https`。反向代理应正确设置这些请求头。

后台域名表当前用于维护和展示，不自动按 `is_default` 选择返回域名，也不按 `force_https` 改写协议或限制请求 Host。短码在整个服务中全局唯一。

<a id="conventions"></a>

## 3. 通用约定与鉴权

### 3.1 请求与响应

| 项目 | 约定 |
| --- | --- |
| 基础地址 | 本文统一使用 `BASE_URL`；生产环境使用实际 HTTPS 域名 |
| 普通 / Key API | `/api/...` / `/api/v1/...` |
| 后台 API | `/{suffix}/api/...`，`suffix` 为当前有效管理后缀 |
| 请求格式 | 默认 JSON；单条创建还支持 `multipart/form-data` 和 URL 编码表单 |
| 时间 | `ttl` 单位为秒；绝对时间用带时区的 RFC3339，必须晚于请求时间且满足最大 TTL |
| 请求体上限 | 默认 1 MiB；解析错误通常返回 `400`，不要只依赖 `413` 判断超限 |
| 成功状态 | 创建成功为 `200`；批量部分失败也为 `200`，须读取逐项结果 |
| 跳转响应 | HTML 页面或 `302`/`303`，不是 JSON |

业务处理器通常返回：

```json
{"code": 200, "data": {"message": "saved"}}
```

```json
{"code": 400, "error": "invalid request"}
```

鉴权、限速、验证码等中间件可能没有 `code` 字段：

```json
{"error": "api key required"}
```

客户端应先检查 HTTP 状态，再读取可选的 `error`、`captcha`、`data`。未知路由可能返回非 JSON 内容。

### 3.2 三种凭据

| 场景 | 凭据 | 接口 |
| --- | --- | --- |
| 自动化创建与名下管理 | `X-API-Key: sl_...` 或 `Authorization: Bearer sl_...` | `/api/v1/*` |
| 管理自己的一条短链 | 创建响应中的 `edit_token` | `/api/links/{code}/manage` |
| 管理整个站点 | 登录取得的 `sl_session` Cookie | `/{suffix}/api/...` |

API Key 支持 `X-API-Key: sl_...` 与 `Authorization: Bearer sl_...` 两种请求头（同时传入时优先取 `X-API-Key`），不支持查询参数。把 Key 附加到 `/api/links` 不会启用 Key 鉴权，必须调用 `/api/v1`。Key 不应嵌入公开网页 JavaScript。

管理员 Session 有效期 2 小时，Cookie 设置 `HttpOnly`、`SameSite=Strict`，HTTPS 时还设置 `Secure`。动态管理后缀会轮换，脚本须使用当前值，不能通过内部 `/__admin` 别名调用。

### 3.3 权限、域名与额度

| 权限 | 已实现用途 | 是否扣减创建配额 |
| --- | --- | --- |
| `links:create` | 单条创建（`POST /api/v1/links`）；亦可用于短码/URL 预检 | 创建扣 1 次；预检不扣 |
| `links:batch_create` | 批量创建（`POST /api/v1/links/batch`） | 按 `items` 数量扣减 |
| `links:read_own` | 名下短链列表、单条详情（`GET /api/v1/links`、`GET /api/v1/links/{code}`）及短码/URL 预检 | 不扣减 |
| `links:update_own` | 修改名下短链（`PATCH /api/v1/links/{code}`） | 不扣减 |
| `links:delete_own` | 单条及批量删除名下短链（`DELETE /api/v1/links/{code}`、`POST /api/v1/links/batch-delete`） | 不扣减 |
| `stats:read_own` | 查看名下短链点击统计（`GET /api/v1/links/{code}/stats`） | 不扣减 |
| `*` | 匹配所有已检查权限 | 同各接口规则 |

新 Key 未指定或传入空权限列表时，默认 `links:create`。当前版本对空权限数据也兼容单条创建，因此不能靠空数组禁用 Key，应吊销或删除。`GET /api/v1/me` 对任意有效未过期未吊销的 Key 均可调用，无需额外权限。

`allowed_domains` / `denied_domains` 是逗号或换行分隔的字符串。`example.com` 和 `*.example.com` 当前都会匹配该域名及其子域名。创建时检查；通过编辑令牌修改该 Key 创建的链接目标时，还会读取原 Key 检查域名、是否过期或吊销。

| 额度字段 | 范围 |
| --- | --- |
| `quota_per_minute` | 服务进程本地时间格式化的分钟窗口 |
| `quota_per_day` | 服务进程本地时间格式化的日期窗口 |
| `quota_per_month` | 服务进程本地时间格式化的月份窗口 |

请提交非负整数，`0` 表示不限。当前采用预扣（仅作用于创建与批量创建接口，读取/更新/删除/统计/预检不扣配额）：单条先扣 1 次；批量先扣 1 次，再补扣 `items` 数减 1。失败请求和未继续处理的项目也可能消耗额度；各窗口和批量补扣不具备整体回滚。配额存储错误和额度超限当前都返回 `429`；随时可通过 `GET /api/v1/me` 查询当前各窗口的 `limit`、`used` 与 `remaining`（`remaining: -1` 表示不限）。

另有按 IP 和路径计数的限速，默认创建每分钟 10 次，其他路径每分钟 60 次，可在后台调整；持有 Key 也受该限制。

<a id="public-config"></a>

## 4. 公开配置、状态与验证码

### 4.1 获取公开配置

```http
GET /api/config
```

```bash
curl --fail-with-body -sS "$BASE_URL/api/config"
```

返回 `{"code":200,"data":{...}}`，主要字段如下，值取决于部署和后台设置：

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `version` | string | 显示版本，可由管理员自定义 |
| `release_version` | string | 软件发行版本，当前 `1.5`，不受显示设置覆盖 |
| `require_privacy` / `allow_custom` | bool | 是否要求隐私同意、允许自定义短码 |
| `captcha_enabled` / `captcha_provider` | bool / string | 验证码启用状态及提供方 |
| `captcha_mode` | string | 模式配置，通常 `adaptive` |
| `captcha_normal_provider` / `captcha_escalation_provider` | string | 普通/升级验证提供方 |
| `captcha_failure_threshold` / `captcha_risk_window_seconds` | int | 失败阈值和风险窗口秒数 |
| `cap_site_key` / `cap_api_endpoint` | string | Cap 公开标识及同源 API 路径，如 `/cap/<siteKey>/` |
| `cf_enabled` / `cf_site_key` | bool / string | Turnstile 公开配置 |
| `ttl_default_seconds` / `ttl_max_seconds` | int | 默认/最大有效期秒数；实际创建行为另见第 5 节 |
| `ttl_allow_never` / `ttl_options` | bool / int[] | 是否允许永久、前台候选 TTL；列表会去重、排序、裁剪 |
| `qr_show_direct` / `qr_allow_user_customize` | bool | 是否直接显示二维码、允许自定义 |
| `qr_default_text` / `qr_default_template` | string | 默认文字和模板 |
| `qr_logo_enabled` / `qr_logo_url` | bool / string | Logo 配置；未启用时 URL 为空 |
| `bg_enabled` / `bg_url` / `bg_type` | bool / string / string | 背景配置 |
| `favicon_url` | string | 图标 URL |
| `public_messages` | object[] | 已启用公告，每项含 `title`、`content`、`level` |

该接口不返回 Cap Secret、Turnstile Secret 等服务端凭据。

### 4.2 服务可用性

```http
GET /api/status
```

返回 `data.service`、`data.summary`、`data.periods`。`summary` 含 `available`、`status`、`latency_ms`；`periods` 展示 1h、24h、30d 的采样、可用率、最近检查和状态条。用于健康展示，不是短链调用统计。状态服务不可用时返回 `503`。

### 4.3 公开接口验证码流程

`POST /api/links`、`POST /api/report`、`POST /{suffix}/api/login` 经过验证码中间件。启用时先使用公开页集成的 Cap widget 完成挑战取得 token；异常失败可升级 Turnstile。`/cap/*` 由 Shortlink 代理到内部 Cap 服务。

| 提供方 | 推荐方式 | 兼容输入 |
| --- | --- | --- |
| Cap | `X-CAP-Token` 请求头或 JSON/表单 `cap_token` | `X-Captcha-Token`、`captcha_token`；表单还支持 `cap-token` |
| Turnstile | `X-CF-Turnstile-Token` 请求头或 JSON/表单 `cf_turnstile_response` | JSON/表单 `cf_response`；JSON 还支持 `turnstile_token` |

缺少 token 返回 `428 Precondition Required`，例如：

```json
{
  "error": "captcha_required",
  "captcha": {"required": true, "provider": "cap", "reason": "normal"}
}
```

升级时 `error` 为 `captcha_escalation_required`、`captcha.provider` 为 `turnstile`。验证失败通常返回 `403` 和 `captcha_failed`，达到阈值时也可能直接返回升级验证的 `428`。按响应要求重新完成对应挑战，再提交请求。

公开配置用于初始化 widget，具体要求以响应 `captcha.provider` 为准。客户端无需服务端 Secret；长期自动化应使用 Key 路由。

<a id="create-link"></a>

## 5. 创建短链

| 方式 | 请求 | 凭据 |
| --- | --- | --- |
| 公开 | `POST /api/links` | 视配置提交验证码和隐私确认 |
| API Key | `POST /api/v1/links` | `X-API-Key`，需 `links:create` |

两者共享业务参数，单条创建支持 JSON 和表单：

| 参数 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `url` | string | 是 | 目标 URL，支持省略 scheme |
| `custom_code` | string | 否 | 默认 4–32 位字母、数字、`_`、`-`；不能与保留路径、管理后缀、已有/冷却短码冲突。`allow_custom=false` 时忽略此值并生成随机短码 |
| `password` | string | 否 | 访问密码，保存 bcrypt 哈希 |
| `ttl` | int | 否 | 非负有效期秒数，大于 0 时按服务端当前时间计算，受最大 TTL 限制 |
| `expires_at` | string | 否 | RFC3339、Go duration（如 `24h`、`1h30m`）或 `never`；优先于 `ttl`，但负数 `ttl` 仍报错 |
| `is_once` | bool | 否 | 默认 `false`，最终跳转前消费一次 |
| `visibility` | int | 否 | `0` 私密、`1` 公开、`2` 密码标记；创建默认 `1`，当前模型默认值也会将创建时的 `0` 归为 `1`，需要 `0` 标记可创建后 PATCH。设置密码自动置为 `2`；该字段不限制持有短链者访问 |
| `privacy_agree` | bool | 视配置 | 仅公开创建在 `require_privacy=true` 时必须为 `true` |
| `qr_text` | string | 否 | 最多 120 个 Unicode 字符；须允许二维码自定义，否则非空提交返回 `400` |
| `qr_template` | string | 否 | `classic`、`card`、`compact`；未知值归为 `classic`，非空提交也须允许自定义 |
| `cap_token` / `cf_turnstile_response` | string | 视配置 | 公开接口验证码，也可用第 4 节请求头 |

**当前 TTL 行为：** 未提交 `ttl` 与 `ttl=0` 等价。允许永久链接时两者创建永久链接，即使后台配置了正数默认 TTL；禁止永久时两者使用规范化后的默认 TTL。因此需要确定期限时请提交正数 `ttl`；明确永久时用 `expires_at="never"`（须允许永久）。`expires_at` 非空但格式错误直接返回 `400`，不回退 `ttl`。Go duration 不支持 `1d`，应使用 `24h`。

公开创建示例（先完成 Cap；未启用验证码可省略 token 请求头）：

```bash
export CAP_TOKEN='替换为Cap-widget返回的有效token'

curl --fail-with-body -sS "$BASE_URL/api/links" \
  -H "X-CAP-Token: $CAP_TOKEN" \
  -F 'url=https://example.com/docs' \
  -F 'privacy_agree=true' \
  -F 'ttl=86400'
```

Key 创建带密码和自定义短码的链接：

```bash
curl --fail-with-body -sS "$BASE_URL/api/v1/links" \
  -H "X-API-Key: $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{
    "url":"https://example.com/guide",
    "custom_code":"guide2026",
    "password":"replace-with-your-access-password",
    "ttl":604800,
    "is_once":false
  }'
```

成功字段见 [快速接入](#quickstart)。`short_url` 用于访问，`manage_url` 包含编辑令牌。重复提交相同自定义短码会冲突；未指定短码的重复请求可能生成多条链接。

<a id="batch-create"></a>

## 6. 批量创建

```http
POST /api/v1/links/batch
X-API-Key: sl_...
Content-Type: application/json
```

需 `links:batch_create`。`items` 为 1–50 项，每项支持单条创建的业务参数，不需要验证码和隐私确认。`options.continue_on_error` 默认 `false`。

```bash
curl --fail-with-body -sS "$BASE_URL/api/v1/links/batch" \
  -H "X-API-Key: $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{
    "items":[
      {"url":"https://example.com/a","custom_code":"docs-a","ttl":86400},
      {"url":"https://example.com/b","custom_code":"docs-b","ttl":86400}
    ],
    "options":{"continue_on_error":true}
  }'
```

处理阶段返回 HTTP `200`，包括部分失败。例如第一条成功、第二条短码已存在：

```json
{
  "code":200,
  "data":{
    "total":2,
    "created":1,
    "failed":1,
    "results":[
      {
        "index":0,
        "ok":true,
        "short_code":"docs-a",
        "short_url":"http://127.0.0.1:8080/docs-a",
        "edit_token":"0123456789abcdef0123456789abcdef",
        "manage_url":"http://127.0.0.1:8080/manage?code=docs-a&token=0123456789abcdef0123456789abcdef",
        "expires_at":"2026-12-30T12:00:00Z",
        "has_password":false,
        "is_once":false,
        "qr_show_direct":true,
        "qr_text":"",
        "qr_template":"classic",
        "qr_logo_enabled":false,
        "qr_logo_url":""
      },
      {"index":1,"ok":false,"error":"custom code already exists"}
    ]
  }
}
```

- `index` 是原始 `items` 的从 0 开始索引；分别保存成功项的编辑令牌。
- `continue_on_error=false` 遇首个失败停止，先前成功保留；未处理项不出现在 `results`，因此 `created + failed` 可以小于 `total`。
- `continue_on_error=true` 继续后续项；同批重复自定义短码报 `duplicate custom_code in batch`。
- 批量不是数据库事务，不提供整批回滚或幂等键；不能仅凭 HTTP `200` 判断全部成功，也不应在超时后直接重发整批。
- 额度在逐项处理前按提交数量预扣，限制见 [第 3 节](#conventions)。

<a id="v1-manage"></a>

## 7. API Key 短链管理、统计与预检（`/api/v1` 扩展）

以下接口均接受 `X-API-Key: sl_...` 或 `Authorization: Bearer sl_...`，不消耗创建额度，且所有短链操作严格限制在**当前 API Key 创建的短链**内。

### 7.1 查询当前 Key 信息与实时配额

```http
GET /api/v1/me
```

```bash
curl --fail-with-body -sS "$BASE_URL/api/v1/me" \
  -H "Authorization: Bearer $API_KEY"
```

返回 `id`、`name`、`purpose`、`key_prefix`、`key_fingerprint`、`permissions`、`allowed_domains`、`denied_domains`、`expires_at`、`last_used_at`、`created_at` 以及 `quotas`（`minute`/`day`/`month` 的 `limit`、`used`、`remaining`，不限时 `remaining` 为 `-1`）：

```json
{
  "code": 200,
  "data": {
    "id": 1,
    "name": "automation",
    "purpose": "文档站短链",
    "key_prefix": "sl_a1b2c3d4",
    "key_fingerprint": "9f8e7d6c5b4a",
    "permissions": ["links:create", "links:read_own", "links:update_own", "links:delete_own", "stats:read_own"],
    "allowed_domains": "example.com",
    "denied_domains": "",
    "expires_at": null,
    "quotas": {
      "minute": {"limit": 20, "used": 2, "remaining": 18},
      "day": {"limit": 1000, "used": 15, "remaining": 985},
      "month": {"limit": 0, "used": 0, "remaining": -1}
    }
  }
}
```

### 7.2 分页列表与搜索名下短链

```http
GET /api/v1/links?page=1&size=20&q=example.com&status=active
```

需 `links:read_own`。查询参数：

| 参数 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `page` | int | `1` | 页码（从 1 开始） |
| `size` | int | `20` | 每页数量（`1~100`，超出回退 20） |
| `q` | string | 空 | 模糊搜索 `short_code`、`normalized_host`、`qr_text` |
| `status` | string | 空 | 过滤状态：`active`（启用且未过期）、`disabled`（已禁用）、`expired`（已过期） |

返回 `data.list`、`data.total`、`data.page`、`data.size`。每项包含解密后的 `url`、`short_code`、`short_url`、`normalized_host`、`click_count`、`has_password`、`is_once`、`used_at`、`status`、`visibility`、`expires_at`、`risk_score`、`risk_level`、`requires_confirm`、`qr_text`、`qr_template`、`created_at`、`updated_at`。

### 7.3 获取名下单条短链详情

```http
GET /api/v1/links/{code}
```

需 `links:read_own`。短链不存在或不属于当前 API Key 时返回 `404`。

### 7.4 更新名下短链（支持启停与局部更新）

```http
PATCH /api/v1/links/{code}
Content-Type: application/json
```

需 `links:update_own`。支持全部自助管理字段，额外支持 `status`（`0` 禁用 / `1` 启用）：

```bash
curl --fail-with-body -sS -X PATCH "$BASE_URL/api/v1/links/xk3Ab8" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"url":"https://example.com/v2","status":0,"ttl":604800}'
```

成功返回 `200` 及更新后的完整短链对象（结构同 `GET /api/v1/links/{code}`）。未提交的字段保持原值；更新 `url` 时会重新校验敏感词、域名策略和风险等级。

### 7.5 单条删除与批量删除名下短链

```http
DELETE /api/v1/links/{code}
POST /api/v1/links/batch-delete
```

需 `links:delete_own`。

```bash
# 单条删除
curl --fail-with-body -sS -X DELETE "$BASE_URL/api/v1/links/xk3Ab8" \
  -H "Authorization: Bearer $API_KEY"

# 批量删除（最多 50 条）
curl --fail-with-body -sS "$BASE_URL/api/v1/links/batch-delete" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"codes":["xk3Ab8","docs-a"]}'
```

单条删除返回 `{"code":200,"data":{"message":"deleted","short_code":"xk3Ab8"}}`；批量删除返回 `total`、`deleted`、`failed` 与逐项 `results`（含 `short_code`、`ok`、失败时的 `error`）。删除不属于当前 Key 的短码会返回失败，不会影响他人数据。

### 7.6 查询名下短链点击统计

```http
GET /api/v1/links/{code}/stats?days=30
```

需 `stats:read_own`。`days` 默认 `7`，自动钳制在 `1~90` 天。返回 `short_code`、`total_clicks`、`unique_countries`、`unique_visitors`、`timeline`、`geo`、`referrers`、`devices`、`browsers`、`os`、`hours`。

### 7.7 预检短码可用性与 URL 策略

```http
GET /api/v1/codes/{code}/available
POST /api/v1/urls/check
```

需 `links:create` 或 `links:read_own`（任一即可）。

```bash
# 检查自定义短码是否可用
curl --fail-with-body -sS "$BASE_URL/api/v1/codes/docs2026/available" \
  -H "Authorization: Bearer $API_KEY"
# -> {"code":200,"data":{"code":"docs2026","available":true,"reason":""}}

# 预检目标 URL（标准化 + 敏感词 + 域名策略 + 风险评分）
curl --fail-with-body -sS "$BASE_URL/api/v1/urls/check" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"url":"example.com/docs"}'
# -> {"code":200,"data":{"allowed":true,"normalized_url":"https://example.com/docs","host":"example.com","risk_score":0,"risk_level":"safe","requires_confirm":false,"reasons":[]}}
```

<a id="manage-link"></a>

## 7.8 用户自助管理（编辑令牌）

这些接口使用编辑令牌，不要求 API Key 或管理员 Session。只有创建响应会返回 `edit_token`，管理详情不会再次返回。公开管理页面地址为 `/manage?code=...&token=...`，持有完整管理链接即可操作。

### 7.8.1 读取详情

```http
GET /api/links/{code}/manage?token=<edit_token>
```

```bash
export SHORT_CODE='替换为创建响应的short_code'
export EDIT_TOKEN='替换为创建响应的edit_token'

curl --fail-with-body -sS --get "$BASE_URL/api/links/$SHORT_CODE/manage" \
  --data-urlencode "token=$EDIT_TOKEN"
```

```json
{
  "code":200,
  "data":{
    "short_code":"xk3Ab8",
    "url":"https://example.com/docs",
    "expires_at":null,
    "has_password":false,
    "is_once":false,
    "visibility":1,
    "qr_text":"",
    "qr_template":"classic"
  }
}
```

`expires_at` 为 RFC3339 时间或 `null`。链接不存在或令牌无效返回 `404`。

### 7.8.2 修改

```http
PATCH /api/links/{code}/manage
Content-Type: application/json
```

| 参数 | 类型 | 行为 |
| --- | --- | --- |
| `edit_token` | string | 必填，创建时返回的编辑令牌 |
| `url` | string | 非空时更新目标，重新执行 URL、审核和域名策略 |
| `password` | string | 非空时修改密码；空字符串通常不修改，清除请用下一项 |
| `clear_password` | bool | `true` 时移除密码 |
| `ttl` | int | 正数时重新计算有效期；省略或 `0` 不修改 |
| `expires_at` | string | 非空时更新，优先于 `ttl`；`never` 清除有效期，需允许永久链接 |
| `is_once` | bool | 仅提交时修改，支持显式 `false`；设为 `false` 会清除已使用状态并重新启用记录 |
| `visibility` | int | 仅提交时修改，含义同创建；不替代密码校验 |
| `qr_text` / `qr_template` | string | 非空输入才触发更新，需允许自定义；空白文字不能可靠表示清空，可能恢复后台默认文字 |

```bash
curl --fail-with-body -sS -X PATCH "$BASE_URL/api/links/$SHORT_CODE/manage" \
  -H 'Content-Type: application/json' \
  --data "{\"edit_token\":\"$EDIT_TOKEN\",\"url\":\"https://example.com/updated\",\"ttl\":86400,\"clear_password\":true}"
```

成功返回 `{"code":200,"data":{"message":"saved"}}`。缺失令牌、令牌不匹配或参数错误通常返回 `400`；原 API Key 失效或目标域名不满足其策略时，修改目标可返回 `403`。删除、修改等操作使用前请确认短码对应正确记录。

### 7.8.3 删除

```http
DELETE /api/links/{code}/manage
Content-Type: application/json
```

```bash
curl --fail-with-body -sS -X DELETE "$BASE_URL/api/links/$SHORT_CODE/manage" \
  -H 'Content-Type: application/json' \
  --data "{\"edit_token\":\"$EDIT_TOKEN\"}"
```

成功返回 `{"code":200,"data":{"message":"deleted"}}`。也兼容查询参数 `?token=...`，推荐 JSON 请求体。令牌错误通常返回 `400`。删除会清除缓存并为短码记录回收冷却期，不能假定同一短码可以立即重新创建。

<a id="redirect-report"></a>

## 8. 访问短链与举报

### 8.1 跳转与密码

```http
GET /{code}
POST /{code}
```

| 情况 | 响应 |
| --- | --- |
| 正常访问 | `302 Found`，`Location` 为目标 URL |
| 不存在、禁用、过期或一次性已用 | `404` HTML 错误页 |
| 需要密码 | `200` HTML 密码页 |
| 密码错误 | `200` HTML 密码页并显示错误 |
| 密码表单验证成功 | 设置约 10 分钟的访问 Cookie，`303 See Other` 返回短码地址，再发起 GET 完成跳转 |
| 风险确认 | `200` HTML 确认页，用户确认后访问 `/{code}?confirm=1` |

检查跳转头请使用 GET，而非未注册的 HEAD：

```bash
curl -sS -D - -o /dev/null "$BASE_URL/$SHORT_CODE"
```

该 GET 会正常访问并可能消耗一次性链接。密码链接应在浏览器中输入密码；脚本需提交 URL 编码表单并保留 Cookie：

```bash
# 先安全创建只供本次请求使用的 Cookie 文件，执行后清理。
COOKIE_JAR=$(mktemp)
curl --fail-with-body -sS -D - -o /dev/null \
  -c "$COOKIE_JAR" -b "$COOKIE_JAR" \
  --data-urlencode 'password=替换为访问密码' \
  "$BASE_URL/$SHORT_CODE"

# 密码正确时，上一步返回 303；再 GET 短链。
curl -sS -D - -o /dev/null -b "$COOKIE_JAR" "$BASE_URL/$SHORT_CODE"
rm -f "$COOKIE_JAR"
```

`is_once` 表示服务只允许一次最终跳转，不代表目标资源只能下载一次；资源访问控制仍由目标站点负责。

### 8.2 提交举报

```http
POST /api/report
Content-Type: application/json
```

| 参数 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `short_code` | string | 是 | 被举报短码，必须存在 |
| `reason` | string | 是 | 举报原因，如 `fraud`、`porn`、`spam`、`other`；后端当前按非空字符串接收 |
| `custom_text` | string | 否 | 补充说明；公开页限制 500 字符，后端没有等价独立字数检查，仍受请求体和内容策略限制 |
| 验证码字段或请求头 | string | 视配置 | 与公开创建相同，见第 4 节 |

```bash
curl --fail-with-body -sS "$BASE_URL/api/report" \
  -H 'Content-Type: application/json' \
  -H "X-CAP-Token: $CAP_TOKEN" \
  --data '{"short_code":"xk3Ab8","reason":"fraud","custom_text":"疑似钓鱼，请核查"}'
```

需要本次举报的有效验证码 token；未启用验证码可省略请求头。成功返回 `{"code":200,"data":{"message":"report submitted, thank you"}}`。默认每 IP 每日最多 20 次、间隔至少 5 秒，另有封禁和内容检查；此类举报业务限制当前通常返回 `400`，外围限速为 `429`。

<a id="admin-api"></a>

## 9. 管理后台 API

### 9.1 登录并保存 Session

先取得当前后缀，例如：

```bash
docker compose logs app | grep 'Admin suffix'
export ADMIN_SUFFIX='替换为当前管理后缀'
```

`GET /{suffix}/api/login-state` 返回 `data.totp_required`。`POST /{suffix}/api/login` 接受 JSON：

| 字段 | 必填 | 含义 |
| --- | --- | --- |
| `username` | 是 | 管理员用户名，默认 `admin` |
| `password` | 是 | 部署时设置的管理员密码 |
| `totp` | 已启用时 | 当前 TOTP 验证码 |
| 验证码字段或请求头 | 视配置 | 第 4 节的 Cap/Turnstile token |

登录示例：替换管理员密码和当前 TOTP；未启用 TOTP 时删除 `totp` 字段。

```bash
ADMIN_COOKIE_JAR=$(mktemp)

curl --fail-with-body -sS "$BASE_URL/$ADMIN_SUFFIX/api/login" \
  -c "$ADMIN_COOKIE_JAR" \
  -H 'Content-Type: application/json' \
  -H "X-CAP-Token: $CAP_TOKEN" \
  --data '{"username":"admin","password":"替换为真实管理员密码","totp":"123456"}'

# 后续后台调用均带 Cookie。
curl --fail-with-body -sS -b "$ADMIN_COOKIE_JAR" \
  "$BASE_URL/$ADMIN_SUFFIX/api/apikeys"
```

验证码 token 应为本次登录获取；未启用验证码时省略该请求头。成功返回 `data.message="login success"` 和 `sl_session` Cookie。登录状态、登录、登出、版本接口不要求已登录；其余后台 API 均需 Session。

### 9.2 接口总表

以下路径统一以 `/{suffix}/api` 为前缀。所有 JSON 业务成功结果位于 `data`。

| 方法 | 相对路径 | 请求参数或用途 |
| --- | --- | --- |
| GET | `/login-state` | 返回 `totp_required` |
| POST | `/login` | `username`、`password`、可选 `totp`、验证码 |
| POST | `/logout` | 清除 Session |
| GET | `/version` | 返回 `version`（显示）和 `release_version`（发行版本） |
| GET | `/totp` | 已登录后读取 `uri`、`account`、`issuer`、`verified` |
| POST | `/totp/verify` | `{"code":"123456"}`，启用 TOTP |
| GET | `/dashboard` | `total_links`、`total_clicks`、`pending_reports`、`active_bans` |
| GET | `/links` | 查询 `page`（默认 1）、`size`（默认 20）、`q`（按短码搜索）、`status`（`active`/`disabled`/`expired`）；返回 `list`、`total` |
| PATCH | `/links/{code}/status` | `{"status":0}` 禁用或 `{"status":1}` 启用短链 |
| DELETE | `/links/{code}` | 删除短链 |
| GET | `/apikeys` | 返回 Key 元数据数组，不含明文 Key |
| POST | `/apikeys` | 创建 Key，字段见下节 |
| POST | `/apikeys/{id}/reveal` | 再次查看可解密的 Key，返回 `api_key`、`id`、`key_fingerprint` |
| PATCH | `/apikeys/{id}` | 修改 Key，字段见下节 |
| POST | `/apikeys/{id}/revoke` | 吊销 Key |
| DELETE | `/apikeys/{id}` | 删除 Key |
| GET | `/stats/{code}` | 短链统计，支持 `?days=7`（范围 `1~90` 天） |
| GET | `/settings` | 当前后缀、短码长度、版本、`settings` JSON 字符串 |
| PUT | `/settings` | `shortlink_length` 和/或 `settings` JSON 字符串 |
| POST | `/settings/notification/test` | `{"provider":"webhook"}`，测试已保存通知配置 |
| POST | `/settings/rotate-suffix` | 轮换后缀，返回 `suffix`，后续调用改用新后缀 |
| GET | `/bans` | 当前封禁列表 |
| DELETE | `/bans/{id}` | 解封 |
| POST | `/wordfilter/reload` | 重载敏感词 |
| GET | `/wordfilter/rules` | 分页查询敏感词规则（支持 `page`、`size`、`q`） |
| POST | `/wordfilter/rules` | 添加敏感词规则 `{"word":"...","level":1\|2\|3}` 并自动重载 |
| DELETE | `/wordfilter/rules/{id}` | 删除敏感词规则并自动重载 |
| GET | `/wordfilter/whitelist` | 查看敏感词白名单 |
| POST | `/wordfilter/whitelist` | 添加白名单 `{"pattern":"...","is_regex":false}` 并自动重载 |
| DELETE | `/wordfilter/whitelist/{id}` | 删除白名单规则并自动重载 |
| GET | `/status` | DB、Redis、运行时和资源状态 |
| GET | `/reports` | 查询 `status`，默认 0 待处理，1 已通过，2 已驳回，-1 全部 |
| POST | `/reports/{id}` | `action`：`approve_delete`、`reject`、`ban_reporter` |
| POST | `/reports/auto-process` | 自动处理待处理举报，返回处理计数 |
| GET | `/audit` | 查询 `page`（默认 1）、`size`（默认 50，上限 200）；返回 `list`、`total` |
| GET | `/domains` | 返回域名数组 |
| POST | `/domains` | 创建域名对象，字段见下节 |
| PATCH | `/domains/{id}` | 修改域名对象 |
| DELETE | `/domains/{id}` | 删除域名 |

短链列表每项含 `short_code`、`status`、`is_once`、`risk_level`、`expires_at`、`has_password`、`click_count`、`created_at`，不返回解密后的目标 URL。统计返回 `short_code`、`total_clicks`、`unique_countries`、`unique_visitors`、`timeline`、`geo`、`referrers`、`devices`、`browsers`、`os`、`hours`。统计异步写入，最新访问可能有延迟。另提供轻量探针 `GET /healthz` 返回 `{"status":"ok","version":"..."}`。

### 9.3 API Key 的创建、查看和修改

```bash
curl --fail-with-body -sS "$BASE_URL/$ADMIN_SUFFIX/api/apikeys" \
  -b "$ADMIN_COOKIE_JAR" \
  -H 'Content-Type: application/json' \
  --data '{
    "name":"automation",
    "purpose":"文档站短链",
    "permissions":["links:create","links:batch_create"],
    "quota_per_minute":20,
    "quota_per_day":1000,
    "quota_per_month":20000,
    "allowed_domains":"example.com,example.org",
    "denied_domains":"blocked.example.com"
  }'
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `name` / `purpose` | string | 名称和用途 |
| `permissions` | string[] | 推荐显式指定第 3 节列出的权限 |
| `quota_per_minute` / `quota_per_day` / `quota_per_month` | int | 非负额度，`0` 不限 |
| `allowed_domains` / `denied_domains` | string | 域名策略，逗号或换行分隔 |
| `expires_at` | string | 可选 RFC3339 时间；空字符串为不设期限，不接受 duration/`never` |

创建返回 `api_key`、`id`、`expires_at`、`key_fingerprint`、`key_prefix`。Key 格式为 `sl_` 加 32 字节随机数的十六进制编码。服务用 SHA-256 哈希匹配请求，并保存可加密恢复的副本供管理员查看；普通列表隐藏哈希和加密副本。列表的 `permissions_json` 是 JSON 数组编码成的字符串。

**Key 不属于“创建后永远无法查看”**：已登录管理员可调用 `POST /apikeys/{id}/reveal` 再次取得加密保存的 Key；旧 Key 没有可恢复副本时不能查看，需要重新创建。已吊销 Key 也不能通过该接口查看。

**当前 Key PATCH 行为：** 其他字段按请求整体组装更新，未提交的名称、用途、额度、域名和期限可能被清空/置零；仅权限列表在未提供时保留。脚本应先读取详情列表并回填需要保留的字段，不要当成任意字段的安全局部更新。空权限数组也不能用于禁用 Key，应使用吊销接口。

### 9.4 系统设置、通知与域名

设置接口的 `settings` 是 **JSON 字符串**，不是嵌套对象。提交的内部字段会合并到已有设置：

```bash
curl --fail-with-body -sS -X PUT "$BASE_URL/$ADMIN_SUFFIX/api/settings" \
  -b "$ADMIN_COOKIE_JAR" \
  -H 'Content-Type: application/json' \
  --data '{"settings":"{\"ttl_max_seconds\":2592000,\"qr_show_direct\":true}"}'
```

TTL 相关字段为 `ttl_default_seconds`、`ttl_max_seconds`、`ttl_allow_never`、`ttl_options`；二维码字段为第 4 节的 `qr_*`；域名风险字段为 `domain_allowlist`、`domain_blocklist`、`risk_interstitial_enabled`、`risk_interstitial_threshold`、`risk_block_threshold`。请求和实际策略语义见前文。

修改 `shortlink_length` 可使管理后缀同步变更，保存响应可能包含 `suffix_changed`、`suffix`、`admin_url`；脚本应据此更新路径。

通知测试请求为 `{"provider":"webhook"}`，支持 `feishu`、`telegram`、`dingtalk`、`wecom`、`bark`、`discord`、`email`、`webhook`。当前已提交版本仅测试已保存的配置；未启用或不支持为 `400`，发送失败为 `502`，成功返回 `message`、`provider`。

域名对象可提交 `hostname`、`purpose`（`public` / `admin` / `both`）、`is_default`、`force_https`、`enabled`。创建时域名会转小写并去除首尾空白，用途为空则设为 `public`，并启用记录。修改接口会整体更新这些字段，应回填要保留的值。当前域名表不控制短链输出域名，见第 2 节。

后台操作完成后注销并清理 Cookie：

```bash
curl --fail-with-body -sS -X POST -b "$ADMIN_COOKIE_JAR" \
  "$BASE_URL/$ADMIN_SUFFIX/api/logout"
rm -f "$ADMIN_COOKIE_JAR"
```

<a id="sdk-examples"></a>

## 10. Python 与 JavaScript 示例

示例使用前文设置的 `BASE_URL`、`API_KEY` 环境变量。它们发起真实创建请求，运行后请保存返回的管理链接。

### 10.1 Python 3（仅标准库）

```python
import json
import os
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

base_url = os.environ["BASE_URL"].rstrip("/")
api_key = os.environ["API_KEY"]
payload = {"url": "https://example.com/docs", "ttl": 86400}
request = Request(
    base_url + "/api/v1/links",
    data=json.dumps(payload).encode("utf-8"),
    headers={"Content-Type": "application/json", "X-API-Key": api_key},
    method="POST",
)
try:
    with urlopen(request, timeout=30) as response:
        result = json.load(response)
except HTTPError as exc:
    raw = exc.read().decode("utf-8", errors="replace")
    try:
        message = json.loads(raw).get("error", raw)
    except ValueError:
        message = raw
    raise SystemExit(f"Shortlink HTTP {exc.code}: {message}")
except (URLError, TimeoutError) as exc:
    raise SystemExit(f"网络请求失败，请核对是否已创建，避免重复提交: {exc}")

link = result["data"]
print("访问链接:", link["short_url"])
print("管理链接（请私密保存）:", link["manage_url"])
```

### 10.2 JavaScript（Node.js 18+，服务端）

保存为 `create-shortlink.mjs`，运行 `node create-shortlink.mjs`。不要把含 Key 的代码部署到公开浏览器页面。

```javascript
const baseURL = process.env.BASE_URL?.replace(/\/+$/, '');
const apiKey = process.env.API_KEY;
if (!baseURL || !apiKey) throw new Error('请设置 BASE_URL 和 API_KEY');

const response = await fetch(baseURL + '/api/v1/links', {
  method: 'POST',
  headers: {'Content-Type': 'application/json', 'X-API-Key': apiKey},
  body: JSON.stringify({url: 'https://example.com/docs', ttl: 86400}),
  signal: AbortSignal.timeout(30000),
});
const raw = await response.text();
let result;
try {
  result = JSON.parse(raw);
} catch {
  throw new Error('Shortlink 返回非 JSON 内容，HTTP ' + response.status);
}
if (!response.ok) {
  throw new Error('Shortlink HTTP ' + response.status + ': ' + (result.error || raw));
}
console.log('访问链接:', result.data.short_url);
console.log('管理链接（请私密保存）:', result.data.manage_url);
```

调用批量接口时，需额外逐项检查 `data.results[*].ok`，以及 `data.created`、`data.failed`；HTTP 成功不等于业务全部成功。任何语言在创建请求超时后都应先确认服务端结果，避免盲目重试。

<a id="errors"></a>

## 11. 错误处理与排查

| HTTP 状态 | 常见原因 | 处理方式 |
| --- | --- | --- |
| `400` | 参数错误、隐私未同意、短码冲突、TTL/二维码/URL 策略错误、举报业务限制 | 读取 `error` 修正参数；短码冲突不是 `409` |
| `401` | Key 缺失、无效、过期或吊销；后台登录失败或 Session 失效 | 核对请求头、密钥状态或重新登录 |
| `403` | Key 权限/域名不允许、IP 封禁、验证码失败 | 核对权限和策略；按 `captcha` 指示重新验证 |
| `404` | 短链不存在/失效、管理详情令牌无效、后缀过期或路径错误 | 核对短码、令牌和当前管理后缀 |
| `428` | 缺少验证码或需要升级 Turnstile | 按 `captcha.provider` 完成挑战后重新提交 |
| `429` | IP 限速、Key 额度耗尽或配额存储异常 | 退避并检查后台额度/Redis；当前不返回 `Retry-After` 或剩余额度 |
| `500` | 数据库、加密、设置等内部错误 | 查看服务日志，避免反复提交创建请求 |
| `502` | Cap 代理或通知测试失败 | 检查相关服务、通知配置和网络 |
| `503` | 公开状态服务不可用 | 检查数据库及服务健康 |

调用排查：

1. **公开创建只返回 `428`**：先获取配置并完成验证码；自动化任务改用已授权的 API Key 路由。
2. **Key 有效但返回 `403`**：确认接口所需权限（如批量创建需要 `links:batch_create`，查询/修改/删除/统计名下短链需要 `links:read_own` / `links:update_own` / `links:delete_own` / `stats:read_own`）；同时核对目标域名限制。
3. **二维码请求失败**：默认可能禁止自定义，先读 `qr_allow_user_customize`，不要默认提交非空模板/文字。
4. **返回短链域名/协议不对**：用公网访问域名发请求，并检查可信代理配置及转发头；后台“默认域名”目前不负责改写返回值。
5. **修改或删除链接失败**：通过 `/api/links/{code}/manage` 操作需使用 `edit_token`；通过 `/api/v1/links/{code}` 操作需使用创建该短链的同一把 API Key 且具备 `links:update_own` / `links:delete_own` 权限。若修改目标，还需检查 Key 有效性及域名策略。
6. **请求超时**：当前没有幂等键，重复 POST 可能创建重复链接；自定义短码能发现冲突，但不能保证重试会拿到丢失的编辑令牌。
7. **浏览器跨域失败**：应用未提供通用 CORS 中间件及预检路由。推荐同源调用或通过自己的服务端接入，不把 Key 暴露到前端。

<a id="source-map"></a>

## 12. 实现入口

| 实现 | 文件 |
| --- | --- |
| 路由、后台挂载、Cap 代理、定时任务 | [cmd/server/main.go](./cmd/server/main.go) |
| 创建、批量、自助管理、公开配置和举报处理器 | [internal/api/public.go](./internal/api/public.go) |
| 短码生成、加密、解析、缓存与编辑 | [internal/service/link.go](./internal/service/link.go) |
| 短链持久化、一次性条件更新和回收 | [internal/repository/link.go](./internal/repository/link.go) |
| URL 标准化与限制 | [internal/service/urlpolicy.go](./internal/service/urlpolicy.go) |
| 风险扫描、域名策略 | [safescanner.go](./internal/service/safescanner.go)、[domainpolicy.go](./internal/service/domainpolicy.go) |
| 密钥鉴权、权限与配额 | [middleware/apikey.go](./internal/middleware/apikey.go)、[service/apikey.go](./internal/service/apikey.go) |
| 验证码提取与挑战决策 | [middleware/captcha.go](./internal/middleware/captcha.go)、[service/captcha.go](./internal/service/captcha.go) |
| 密码页、确认页与最终跳转 | [internal/api/redirect.go](./internal/api/redirect.go) |
| 后台 API 与 Session | [internal/api/admin.go](./internal/api/admin.go)、[internal/auth/session.go](./internal/auth/session.go) |
| 页面与客户端二维码生成 | [web/public/dist/index.html](./web/public/dist/index.html) |

返回 [README](./README.md)。
