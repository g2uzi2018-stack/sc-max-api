# SC-Max-API

面向个人自托管的 **SCNet（国家超算互联网 4.5.1）** 多协议 API 网关：纯 Go 标准库零依赖实现，原生支持 **OpenAI Chat Completions / OpenAI Responses / Anthropic Messages** 三种协议，内置 **每日 3000 万 Token 福利自动签到领取**、**免费 Token 额度统计与「仅使用免费额度」防扣费保护**、多账号池轮询与 **Linux Docker** 开箱即用部署。

> [!IMPORTANT]
> **合规与使用边界说明**：本项目仅供个人在受控环境中管理**自己的** SCNet 账号与自用开发工具接入。平台服务协议保留对自动化/非官方客户端调用的限制权利，请勿用于批量小号注册、共享号池分发或商业转售。
>
> **每日签到与福利识别**：周期分类与免费直领分开判断。后台对非每日福利仅在明确有资格、文案明确免费直领（如“免费直接领取”）、无附加条件信号且实时查到未领时尝试。每账号每活动每北京时间自然日最多提交一次，先保存尝试记录，失败或结果未知不重复提交。复查已领才计入新领，不代替每日签到。仅有“福利”或“未领取”不够。手动全领行为不变。
>
> 若本人已确认某期可免费直领，可在数据目录的 `free-direct.sha256` 存放单条授权：本地账号 ID、活动编码、名称和截止时间按顺序用 NUL 分隔后计算 SHA-256（小写十六进制）。仅补充缺失的资格和直领说明，不覆盖明确不符合、风险提示、状态检查或防重限制。删除文件即可撤销，不要将文件提交至仓库。
>
> 没有生效活动时状态为 `no_activity`；发现福利但全部跳过时为 `review`，两种情况均按小时复查，北京时间跨日重新检查。其余周期未知且没有风险提示的活动仅轮换观察（每轮最多 3 项，共用 5 秒），跨日变化不代表有资格或每日重置。
>
> 领取前仅接受明确状态：布尔值或 `status` 为 `0`（未领）、`20`（已领），未知值或查询失败不尝试领取。提交后须回查确认；领取状态不等于额度到账。手动只领非每日福利不计入每日签到。

---

## 一、核心能力

| 模块 | 说明 |
| --- | --- |
| **三协议原生兼容** | OpenAI `/v1/chat/completions`、`/v1/responses`；Anthropic `/v1/messages`、`/v1/messages/count_tokens`；`/v1/models`（`SCNet-Max`、`GLM-5.3-Flash` 等 20+ 主力模型均原生支持三协议） |
| **每日 3000w Token 自动签到** | 动态枚举客户端 `clientActivity` 活动（不硬编码活动 ID，自动适应跨月/跨年轮换），按 `redeem-status == 20` 精确校验领取状态；北京时间跨日自动签到、失败自动补签、控制台一键手动签到 |
| **免费额度治理与防扣费** | 实时分页汇总 `/charge/account/llmapi/resource/list/statistics` 按模型免费 Token 剩余量；支持一键/自动开启上游 **「仅使用免费额度」** 保护（免费额度用尽返回 HTTP `434`，绝不误扣钱包现金余额） |
| **SCNet 4.5.1 完整对齐** | 适配 4.5.1 请求指纹（`version=4.5.1`、Stainless `7.59.0`）、统一计费账户解析（支持 `Leader` 与 `Member` 账号）、`createActivityApiKey({accountId})`，并支持解密 4.5.1 桌面端 `local:` AES-256-GCM `config.json` |
| **号池与智能容错** | 0 现金余额但有免费 Token 的账号优先正常调度；HTTP `434` 按 `(账号, 模型)` 细粒度短期冷却并自动换号（不影响同账号其他有免费额度的模型）；HTTP `429` 遵循 `Retry-After` 冷却换号；`401/403` 自动重建凭据重试 |
| **Linux Docker 生产就绪** | 纯静态二进制多阶段 Alpine 镜像（含 `ca-certificates`、`tzdata`、UID `10001` 非 root 运行、内置 `-healthcheck` 探针、优雅退出与 AES-256-GCM 状态加密） |
| **内嵌管理控制台** | 零前端构建依赖的 Apple HIG 浅色风单页控制台（总览 / 账号与福利 / 网关密钥 / 模型目录 / 请求日志 / 系统设置），支持分段登录、毛玻璃确认弹窗、模型与日志即时搜索、移动端胶囊导航、`HttpOnly` 会话 Cookie 与同源写保护 |

---

## 二、Linux Docker 快速部署（推荐）

### 1. 准备 `.env`

```bash
git clone https://github.com/g2uzi2018-stack/sc-max-api.git
cd sc-max-api
cp .env.example .env
```

编辑 `.env`，填入管理密码、加密主密钥和你的 SCNet 账号密码（无需在 Linux 上安装桌面客户端，网关启动后自动通过内置 RSA 加密无头登录、换取长效令牌、签发模型 Key 并自动领取今日 3000 万 Token）：

```dotenv
SCNET2API_BIND_ADDR=127.0.0.1
SCNET2API_PORT=10088
SCNET2API_ADMIN_PASSWORD=请替换为强管理密码
SCNET2API_MASTER_KEY=请用_openssl_rand_-hex_32_生成64位十六进制主密钥
SCNET2API_API_KEY=sk-scnet-自定义或留空进控制台签发

SCNET_USERNAME=你的SCNet登录用户名
SCNET_PASSWORD=你的SCNet登录密码
SCNET_AUTO_CHECKIN=true
SCNET_ENFORCE_ONLY_FREE=true
```

> **安全提示**：
> - `docker-compose.yml` 默认将端口绑定在宿主机 `127.0.0.1:10088`（推荐通过 SSH 端口转发或 Nginx/Caddy HTTPS 反向代理访问控制台）。如需局域网直连，可将 `SCNET2API_BIND_ADDR` 设为 `0.0.0.0`，但请务必开启 HTTPS 或仅在受信任内网使用。
> - 请勿在 `network_mode: host` 且未签发任何网关密钥的状态下将同机反向代理直接暴露至公网（Docker 默认 bridge 网络下 `SCNET2API_HOST=0.0.0.0` 已严格关闭无密钥回环自举，未签发密钥前 `/v1/*` 统一返回 `503 setup_required`）。
> - 默认使用 Docker 命名卷 `sc_max_api_data` 挂载 `/app/data`。若改为宿主机目录 bind mount（如通过 `compose.override.yaml` 配置 `./data:/app/data` 与宿主机 `user: "1000:1000"`），请先确保 `./data` 目录归属与运行 UID 一致（状态文件采用同目录 `.tmp` + `rename` 原子落盘，不支持单文件挂载）。
- 国内网络环境下，`docker-compose.yml` 默认通过 `GO_IMAGE` / `ALPINE_IMAGE` 构建参数使用 `mirror.gcr.io/library/*` 基础镜像，避免直连 Docker Hub 超时。

### 2. 启动与验证

```bash
docker compose up -d --build
docker compose logs -f
```

- 打开控制台：`http://127.0.0.1:10088/admin`（输入 `SCNET2API_ADMIN_PASSWORD` 登录）
- 健康检查：`curl http://127.0.0.1:10088/healthz`

---

## 三、客户端接入指南

在控制台「网关密钥」页签发密钥（或使用 `.env` 中的 `SCNET2API_API_KEY`）：

### 1. OpenAI SDK / Cherry Studio / Chatbox / Cline / Cursor

- **Base URL**: `http://127.0.0.1:10088/v1`
- **API Key**: `sk-scnet-...`
- **Model**: `SCNet-Max`（或 `GLM-5.3-Flash` 等 `/v1/models` 中的任意模型；网关内置 `gpt-4o`、`claude-sonnet-4`、`deepseek-chat` 等常用别名映射至默认模型）

```bash
curl http://127.0.0.1:10088/v1/chat/completions \
  -H "Authorization: Bearer sk-scnet-..." \
  -H "Content-Type: application/json" \
  -d '{"model":"SCNet-Max","messages":[{"role":"user","content":"你好，请自我介绍"}]}'
```

### 2. Claude Code（原生 `/v1/messages`）

```bash
export ANTHROPIC_BASE_URL=http://127.0.0.1:10088
export ANTHROPIC_API_KEY=sk-scnet-...
export ANTHROPIC_MODEL=SCNet-Max
```

### 3. OpenAI Codex CLI（原生 `/v1/responses`）

将 provider 的 `base_url` 指向 `http://127.0.0.1:10088/v1`，`wire_api = "responses"`，模型设为 `SCNet-Max`。

### 4. Hermes Agent / Hermes Server（Custom Endpoint 直连）

所有模型 ID 均无 `:` 前缀，Hermes 可直接接入无需额外模型名转换 shim。在 Hermes Webapp「Settings → Custom Endpoints」中添加（或写入 `providers.scnet`）：

- **Name / ID**: `SCNet` / `scnet`
- **Base URL**: `http://127.0.0.1:10088/v1`（同机部署）或内网/Tailscale `http://<host>:10088/v1`
- **API Mode**: `chat_completions`
- **Default Model**: `SCNet-Max`（`context_length: 262144`；开启 `discover_models: true` 自动发现 `GLM-5.3-Flash` 等全部模型）
- **API Key**: `sk-scnet-...`（自动存入 `.env` 并以 `key_env` 引用）

---

## 四、本机编译与离线诊断工具

```bash
# 编译当前平台二进制
go build -o bin/sc-max-api .

# 离线诊断：自动解密本机 SCNet 4.5.1 config.json（或传 -user/-pass）、执行签到并打印免费额度
go run ./cmd/probe -checkin -usage

# 实测三协议推理
go run ./cmd/probe -prompt "1+1等于几？" -proto chat
go run ./cmd/probe -prompt "1+1等于几？" -proto responses
go run ./cmd/probe -prompt "1+1等于几？" -proto anthropic

# 运行完整单元测试与竞态检测
go test -race -count=1 ./...
```

---

## 五、接口速查

- **OpenAI 兼容**：`GET /v1/models`、`POST /v1/chat/completions`、`POST /v1/responses`
- **Anthropic 兼容**：`POST /v1/messages`、`POST /v1/messages/count_tokens`
- **SCNet 扩展**（需网关密钥，按密钥绑定分组过滤）：
  - `GET /v1/scnet/quota`（别名 `/v1/quota`）：免费 Token 剩余额度与每日签到状态
  - `GET /v1/scnet/balance`（别名 `/v1/balance`）：钱包现金余额与模型服务状态
  - `GET /v1/scnet/usage`（别名 `/v1/usage`）：账号、免费额度、签到与脱敏凭据汇总
  - `POST /v1/scnet/web_search`（别名 `/v1/web_search`）：上游 bocha 联网搜索
- **管理接口**（需管理口令或管理员会话 Cookie）：
  - `POST /admin/api/login`、`POST /admin/api/logout`
  - `GET /admin/api/state`、`GET /admin/api/overview`
  - `GET/POST /admin/api/accounts`、`POST /admin/api/accounts/probe`、`POST /admin/api/import`
  - `POST /admin/api/checkin`（`{"id":"可选单账号","claim_all":false}`）
  - `POST /admin/api/quota/policy`（`{"id":"账号ID","models":["SCNet-Max"],"enabled":true}`）
  - `GET/POST /admin/api/keys`、`GET /admin/api/logs`、`GET/POST /admin/api/stats`、`GET/POST /admin/api/settings`、`GET/POST /admin/api/models`

---

## 六、开源调研、致谢与许可说明

### 现有相关开源项目对比

1. [`2951461586/SCNet2API`](https://github.com/2951461586/SCNet2API)（及 [`yeda266/SCNet2API`](https://github.com/yeda266/SCNet2API) 分支）：纯 Go 1.24 标准库实现，具备三协议路由、RSA 密码登录与状态加密，但面向旧版 4.1.0/4.2.1 客户端，不含每日 3000w Token 自动签到、免费额度统计、HTTP `434` 模型级换号与 SCNet 4.5.1 `local:` 配置解密。
2. [`bjtintin1986/scnet2api-hub`](https://github.com/bjtintin1986/scnet2api-hub)：Python 标准库实现，包含签到与免费额度面板，但仅支持 `/v1/chat/completions` 单协议，且不支持无头 RSA 账号密码自动登录续期与状态文件加密。
3. `workbuddy2api` 系列：提供了多协议兼容、自动签到任务与抗限流号池治理的设计参照。

### 来源与许可说明

本项目以 [`2951461586/SCNet2API`](https://github.com/2951461586/SCNet2API)（及 [`yeda266/SCNet2API`](https://github.com/yeda266/SCNet2API) 的管理员会话补丁）为代码基线进行 SCNet 4.5.1 协议升级、每日福利自动化与容器化改造，特此致谢原作者。

由于上游 `2951461586/SCNet2API` 仓库当前未附带明确的开源许可证文件（GitHub `license: null`），本项目不擅自替上游代码附加第三方开源许可证；建议仅作为个人私有部署或私有仓库使用，若需公开再分发请先取得上游作者授权。
