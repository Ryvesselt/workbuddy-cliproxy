# workbuddy-cliproxy

把**腾讯 CodeBuddy**（`copilot.tencent.com`）封装成 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)(CPA)插件,任何支持 OpenAI / Anthropic 协议的客户端(Claude Code、Cursor、Cline、SDK……)都能直接调用 CodeBuddy 背后的模型。

对 [Sliverkiss/cpa-plugin](https://github.com/Sliverkiss/cpa-plugin) 公开 `workbuddy.so` 的 clean-room 逆向重写,补齐了源码与 x86_64 支持;workbuddy 的原始设计归属 Sliverkiss。

## 工作原理

在 CPA 里注册为 `workbuddy` provider:负责 CodeBuddy 扫码登录、token 刷新,并把请求转发到 `copilot.tencent.com/v2/chat/completions`。登录后凭据存为 `workbuddy.json`。

## 模型

`glm-5.2` · `glm-5.1` · `glm-5v-turbo` · `kimi-k2.7` · `minimax-m3-pay` · `hy3` · `hy3-preview` · `hy3-preview-agent` · `deepseek-v4-pro` · `deepseek-v4-flash`

具体可用性以 CodeBuddy 账号权限为准。

## 安装

**前置**:运行中的 CLIProxyAPI v7.2.x(带 CGO / 插件支持)、CodeBuddy 账号、Go 1.26+ 与 gcc;编译架构需与 CPA 实例一致(amd64 / arm64)。

```bash
git clone https://github.com/lovingfish/workbuddy-cliproxy.git
cd workbuddy-cliproxy
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
  go build -buildmode=c-shared -o workbuddy.so .
```

产物:`.so`(Linux)/ `.dylib`(macOS)/ `.dll`(Windows)。放到 CPA 的 `plugins/` 目录,在 `config.yaml` 启用:

```yaml
plugins:
  enabled: true
  dir: "plugins"
  configs:
    workbuddy: { enabled: true, priority: 100 }
```

重启 CPA,日志出现 `plugin loaded ... plugin_id=workbuddy` 即成功,`GET /v1/models` 也能看到上面的模型。然后到 CPA 面板添加 workbuddy 凭据,扫码登录 CodeBuddy。

## 使用

CPA 默认端口 `8317`,API key 见 `config.yaml` 的 `api-keys`。

| 协议 | Base URL |
|------|----------|
| OpenAI | `http://<host>:8317/v1` |
| Anthropic | `http://<host>:8317`(不带 `/v1`,走 `x-api-key`) |

```bash
# Claude Code
export ANTHROPIC_BASE_URL=http://localhost:8317
export ANTHROPIC_API_KEY=<api-key>
export ANTHROPIC_MODEL=hy3-preview-agent
claude
```

```bash
# curl / OpenAI
curl http://localhost:8317/v1/chat/completions \
  -H "Authorization: Bearer <api-key>" -H "Content-Type: application/json" \
  -d '{"model":"hy3-preview-agent","messages":[{"role":"user","content":"你好"}],"stream":true}'
```

流式 / 非流式都支持;非流式请求会被内部转成流式再聚合(CodeBuddy 上游 `code 11101` 拒绝非流式)。

## Claude Code 兼容性

腾讯 CodeBuddy 的内容审核把 Claude Code 的两句固定 system 模板逐字加进了黑名单,命中即回"敏感内容"拒答:

- `You are Claude Code, Anthropic's official CLI for Claude.`(身份句)
- `Main branch (you will usually use this for PRs)`(git 注入句)

任何一字改动都绕过(精确匹配,非语义审核)。workbuddy 转发前会自动把这两句做最小改写(`CLI`→`CLI tool`、`Main branch`→`Default branch`),语义不变,Claude Code 照常工作。

属于 cat-and-mouse:腾讯哪天多加模板句,得跟着改 `sanitizeBlockedTemplates`。

## 思考模式

hy3 系列(`hy3` / `hy3-preview` / `hy3-preview-agent`)自动开最大思考:workbuddy 转发前强制 `reasoning_effort=high`,覆盖客户端任何设置。CodeBuddy 只对 `high` 真正开深度思考(`medium` / `max` / `xhigh` 等档位它直接忽略),所以这已是 hy3 能用的最高档。思考内容走 SSE 的 `delta.reasoning_content`,客户端要支持渲染思考块才看得到。

## 流式

真流式(async):转发上游时边读边通过 `host.stream.emit` 把每个 chunk 实时推给 CPA,客户端逐字收到(不是等收齐了一股脑)。hy3 几千字的思考过程也是实时流出的,不是憋半天再刷出来。

## License

MIT。

## Fork improvements: dynamic models and tool-call assembly

The `feature/dynamic-models-toolcalls` branch adds optional **per-account model discovery**.
It queries CodeBuddy's `/v3/config` with two client user agents and the enterprise
model catalog. Results are merged and cached for 30 minutes; network/API failures
fall back to the built-in model catalog. Models are filtered to exclude image,
completion, disabled, and pseudo-model identifiers. The static fallback includes
GLM-5.3, HY4, Kimi K3, and DeepSeek V4.1 Flash candidate IDs. Being listed **does
not guarantee your account is authorized to invoke a model**.

It also assembles streaming `tool_calls` deltas by call index when a client makes
non-streaming chat completion requests, rather than treating fragments as separate
function calls. Unit tests cover both behaviors.

Build with Go 1.26+ and CGO enabled, e.g. `CGO_ENABLED=1 go build -buildmode=c-shared -o workbuddy.so .`.
The changes target the existing CPA v8 plugin host without changing its OAuth
storage format. Keep a backup of the previously working `.so` before replacement.

## WorkBuddy 视频生成

### 普通 API Key

安装 WorkBuddy 插件后，单独运行 v0.3.1 的 `workbuddy-video-gateway`。
Linux 与 Windows 的可执行文件在 Release 的网关压缩包里，也可以用
`docker build -f Dockerfile.gateway -t workbuddy-video-gateway .` 构建容器镜像。
网关通过只读的 CPA 配置读取 `api-keys` 或 `access.api-keys`。
CPA 动态插件宿主负责提供网关内部使用的视频管理接口。

| 环境变量 | 用途 |
| --- | --- |
| `CPA_BASE_URL` | CPA 的内部地址，例如 `http://127.0.0.1:8317` |
| `CPA_CONFIG_FILE` | 网关可读的 CPA 配置路径，例如 `/cpa/config.yaml` |
| `CPA_MANAGEMENT_KEY` | 网关内部使用的 CPA 管理密钥原文 |
| `CPA_MANAGEMENT_KEY_FILE` | 可用文件提供管理密钥，与上一项二选一 |
| `WORKBUDDY_VIDEO_LISTEN` | 默认 `127.0.0.1:8320`。容器内监听容器端口时设为 `0.0.0.0:8320` |

客户端使用普通 CPA Key，并通过 `Authorization: Bearer <API Key>` 或
`X-API-Key` 传入。地址前缀为 `http://127.0.0.1:8320/v1/workbuddy/videos`。

| 方法 | 后缀 | 用途 |
| --- | --- | --- |
| GET | `/models` | 查看账号可用的视频模型和参数 |
| POST | `/generations` 或空后缀 | 提交视频任务，返回 `id` |
| GET | `/tasks?task_id=<id>` | 用提交任务时的同一把普通 Key 查询状态、下载地址和实扣积分 |

提交参数与下方管理接口一致。启用多个 WorkBuddy 凭据时，提交和目录请求用
`auth_index` 选择账号。网关签发的任务 ID 已绑定该凭据和提交者的普通 Key。
更换管理密钥后，原网关签发的任务 ID 会失效。

在 Windows PowerShell 中把 CPA 地址、配置路径和管理密钥设为环境变量，
运行 `.\workbuddy-video-gateway.exe`。容器部署时把 CPA 配置挂为只读，
并让网关容器通过内部网络访问 CPA。

### CPA 管理接口

视频接口复用 CPA 已启用的 WorkBuddy 国内版凭据。接口位于管理 API 下，使用
CPA 管理密钥。视频接口需要支持插件 JSON 响应原样透传的 CPA 宿主
（插件协议第 6 版，已在 CPA 8.0.77 验证）。

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/v0/management/workbuddy/videos/models` | 查看账号可用的模型与参数 |
| POST | `/v0/management/workbuddy/videos/generations` | 提交任务，返回 `id`、`auth_index` |
| GET | `/v0/management/workbuddy/videos/tasks` | 带 `task_id` 和 `auth_index` 查询任务 |

启用多个 WorkBuddy 凭据时，在模型查询和提交请求的查询参数中指定 `auth_index`。
可以从 CPA 的凭据列表读取这个值。查询任务时使用提交响应返回的同一个
`auth_index`。轮询间隔可设为 5 秒。任务完成后从 `videos[].url` 下载，
上游给出实际扣费时可读取 `credit`。

```bash
VIDEO_API=http://localhost:8317/v0/management/workbuddy/videos
curl -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" "$VIDEO_API/models"

curl -X POST "$VIDEO_API/generations" \
  -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"kling-video-v3","prompt":"晨光照在一杯热茶上，蒸汽缓慢升起","seconds":5,"extra_parameters":{"resolution":"720P","aspect_ratio":"16:9"}}'

curl -G "$VIDEO_API/tasks" \
  -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" \
  --data-urlencode "task_id=$WORKBUDDY_TASK_ID" \
  --data-urlencode "auth_index=$WORKBUDDY_AUTH_INDEX"
```

图生视频可以传 `image_url`，支持的模型还可使用 `last_image_url` 或
`reference_images`、`reference_videos`、`reference_audios`。
参考素材数组的每项使用对应键，例如 `{"image_url":"https://..."}`。
各模型支持的素材组合、分辨率与时长以模型目录为准。提交请求可能消耗积分。
