# cliproxyapi-codex-aeon-provider

[CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（CPA）的原生 Go 插件，供已获授权的 Codex 账号使用 Codex Cloud 的 `aeon_child` 线程。客户端仍然调用 CPA 的标准 API。**不需要 Magpie、Node.js、额外监听端口或插件数据库。**

验证基线：**CPA v8.1.19**、Linux/amd64。已用真实 CPA 进程和本地模拟云端验证；未使用生产账号验证云端准入或模型可用性。

## 安装

**Linux/amd64 推荐使用 CPA 插件商店。** 在现有的 `plugins.store-sources` 列表追加下面一项，刷新商店并安装 **Codex Aeon Provider**。无需本地 Go 工具链；安装后按第 3–6 步启用插件、绑定账号并查询模型。

```yaml
- "https://raw.githubusercontent.com/fengwk/cliproxyapi-codex-aeon-provider/main/registry.json"
```

手动从源码构建：

1. 准备 CPA v8.1.19（原生插件 ABI 1、RPC schema 12）、Go 1.26.10+、C 编译器和 Make。**更新 CPA 源码不会自动更新正在运行的二进制。**
2. 在本仓库运行 `make build`。以 Linux/amd64 为例，将生成的动态库放入 CPA 配置的插件目录：

   ```sh
   # 首次安装；把目录改为 CPA 实际使用的 plugins.dir
   CPA_PLUGIN_DIR=/path/to/cpa/plugins
   id=cliproxyapi-codex-aeon-provider
   install -Dm755 "dist/linux/amd64/$id.so" "$CPA_PLUGIN_DIR/linux/amd64/$id.so"
   ```

3. 将 [config.example.yaml](config.example.yaml) 的设置合并进现有配置，启用全局插件及本插件。使用现有的 `plugins.dir`，不要覆盖其他插件设置。
4. **复用 CPA 已有的 Codex 登录**。如果还没有，先用 CPA 的 `--codex-login` 或 `--codex-device-login` 登录。在 CPA 凭据管理中找到该原生 Codex 账号的 `auth_index`；管理 API 也可查询：

   ```sh
   curl -fsS 'http://127.0.0.1:8317/v8/management/credentials' \
     -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" |
     jq -r '.files[] | select(.type == "codex") | [.name, .auth_index] | @tsv'
   ```

5. 在同一 CPA 的 `oauth.auth-dir` 中**新建绑定文件**（例如 `aeon-work.json`，权限 `0600`）。保留原 Codex 文件不动。将下面的示例索引替换为上一步的实际值：

   ```json
   {"type":"codex-aeon","codex_auth_index":"0123456789abcdef"}
   ```

   绑定只表达“准许此账号走 Aeon”，**不含任何 token**。一个账号建一个绑定即可。不要复制 `auth.json`，不要把 refresh token 放入 YAML 或绑定文件。使用多个绑定时，可开启 CPA 的 `routing.session-affinity`，减少同一对话被切到另一账号的机会。

6. 启动或重载 CPA，用**客户端 key**（不是管理 key 或 Codex token）查询可用模型，再发起请求：

   ```sh
   CPA=http://127.0.0.1:8317
   MODEL=$(curl -fsS "$CPA/v1/models" -H "Authorization: Bearer $CPA_CLIENT_KEY" |
     jq -r '[.data[].id | select(startswith("codex-aeon/"))][0] // empty')
   test -n "$MODEL" && curl -fsSN "$CPA/v1/responses" \
     -H "Authorization: Bearer $CPA_CLIENT_KEY" -H 'Content-Type: application/json' \
     -H 'Session-Id: my-first-conversation' \
     --data "$(jq -nc --arg m "$MODEL" '{model:$m,input:"你好",stream:true}')"
   ```

模型按绑定账号从 `DiscoveryService/ListModels` 发现，没有账号或发现失败时，插件不编造静态模型。确认绑定使用的是本机 CPA 的索引，而不是另一实例或旧路径的索引。

## 架构：CPA 管公共能力，插件只适配 Aeon

![CPA 与 Aeon 插件的职责边界](docs/architecture.svg)

| 能力 | 实际负责方 |
|---|---|
| 对外 HTTP、客户端鉴权、模型路由、选凭据、亲和、冷却、用量统计 | CPA。插件没有第二个网关、调度器或用量数据库。 |
| Codex 登录、原始凭据存储及 OAuth 轮换 | CPA。插件注册的是独立的 **Aeon 绑定**，不会覆盖内置 Codex 执行器，也不会刷新原账号。 |
| Chat Completions / Anthropic Messages 与 Codex 格式互转、请求规则、下游流式封装 | CPA 自带转换器。原生 Responses 直接进入插件以保留 `previous_response_id`。两条路径共享一个 Responses 事件编码器；插件不链接整套 CPA 转换器。 |
| 云端请求、服务端工具请求与事件 | 插件把 CPA 的最终载荷映射为云端线程 RPC；需要时核对原请求中的工具失败标志等不可丢失的信息。所有上游 HTTP 通过 CPA 的宿主回调。 |
| 客户端工具执行 | 调用方（例如 Pi）。插件返回工具请求；收到结果后调用 `RespondServerRequest`。插件本身不读写工作区、不执行命令。 |

可直接核对：[插件能力注册](internal/provider/manager.go)、[宿主选择格式并转换](https://github.com/router-for-me/CLIProxyAPI/blob/v8.1.19/internal/pluginhost/adapters_executors.go)、[凭据按索引读取](internal/accounts/reference.go)、[上游线程逻辑](internal/aeon/engine.go)。

普通文本回合是 **`Prewarm`（新线程）或 `Resume`（原线程）→ `Attach`（先订阅 NDJSON）→ `AddUserMessage`**。回答从 `Attach` 返回。工具结果则重新 `Attach`，按原线程和原云端请求 ID 回答，不再把结果冒充新的用户提问。没有后台预热线程池。

**同名工具如何区分：**五字符前缀由绑定的原生 Codex `auth_index` 派生（带用途标记的 SHA-256，取小写 Base32 前五位），不用 token，也不用存储前缀。例如索引 `0123456789abcdef` 的 `shell` 在云端注册为 `kkskn__shell`。索引不变时，续期、切换客户端会话和重启不会改变前缀；这并不会恢复重启前的线程映射。短前缀可能碰撞，也可被上游关联，不用于鉴权。描述和参数 schema 不因映射而改写。仅接受本线程已注册的完整别名且 namespace 为空的动态调用；回给客户端时还原为 `shell`，工具结果仍按调用 ID 回填。裸名、未声明别名或其他 namespace 不会触发本地工具。为保持云端名字不超过 64 字符，过长或撞名的别名会缩短或追加编号。本机制不禁用云端内置工具，也不改变客户端的执行权限。

**凭据复用的边界：**标准单机 CPA 选中的是 Aeon 绑定，而不是把内置 Codex 执行器换掉。插件只对绑定指定的索引调用 `host.auth.get_runtime` 和 `host.auth.get`，核对其类型、状态、文件身份和有效期。CPA 的后一个回调返回选中记录的完整 JSON；插件只用 access token 和账号标识访问云端，不转发 refresh token，不另存凭据，不枚举其他账号。两次读取不是原子租约。原账号和绑定的模型路由、计数也不是同一条记录。此版只支持普通、有效的本机文件型 Codex OAuth；专用出站代理、SIWC 嵌套身份、自定义源策略或不可用的账号会被拒绝，而不是忽略这些限制继续请求。

## Pi 历史、内存和重启

**客户端的结构化历史、插件的线程映射、云端的真实回合是三件不同的东西。** 插件不打开 `~/.pi/agent/`。Pi 从自己的会话文件构建当前分支的上下文，并通过所选 API 发送消息；发来的可能是完整历史、压缩后的上下文或增量，而不一定是本地文件的全部内容。

| 插件收到什么 | 实际发送给云端的内容 |
|---|---|
| 有效的 `previous_response_id` + 新用户输入 | 恢复原云端线程，只提交新输入。原来的 assistant 回合留在云端。 |
| Pi 式的全量**纯文本**历史 + 新问题，且命中唯一可复用线程 | 检查账号、调用方、CPA 会话、模型、线程设置及角色/文本摘要。通过后只追加新问题。**不会把整份历史再贴一次。** 自动匹配要求明确的会话信号（例如稳定的 `Session-Id`），不只凭内容相同选线程。 |
| 本地旧会话、分支或压缩后的历史，没有匹配线程 | 默认 `history-mode: auto`：新建线程，把支持的已完成历史作为一个带角色标签的**用户文本**发送。**不是**把原来的 assistant/tool 回合写入了云端历史。系统和开发者指令分开处理。 |
| 仍在等待的函数工具结果 | 必须命中同账号、同会话、同模型的待答映射，向原云端请求结构化回填。未知调用、过期句柄或缺少结果会报错，不用文本伪造一次成功的工具调用。 |

例如 Pi 发送三条独立消息 `user:A`、`assistant:B`、`user:C`。原线程命中时，`AddUserMessage` 的文本只有 `C`。冷启动重放时，它收到一个文本：

```text
User:
A

Assistant:
B

User:
C
```

如果业务要求**宁可报错也不接受这种近似**，在插件设置中使用 `history-mode: native-only`。没有匹配线程、又需要把带历史角色的对话重放为文本时，返回 HTTP 409，不创建新线程。有显式但无效的旧 `previous_response_id` 或工具调用 ID 时，两种模式都会拒绝；`auto` 不会只拿最后一句偷偷另起对话。应用若决定重放，需要去掉失效句柄并提交可独立理解、没有悬空工具结果的历史。

**插件不需要数据库。** 正文和凭据不作为会话缓存写盘。内存只保留续接必需的线程/回合 ID、待答工具 ID、所有者与历史/配置摘要等；最多 1024 条，空闲 30 分钟后不能复用，容量不足时可能更早淘汰。CPA 或插件重启、切换模式、请求落到另一实例，都可能失去映射。只重启 Pi 则不必然失效：取决于 CPA 实例、账号、会话身份和历史前缀是否仍匹配。云端是否仍保留临时线程由上游决定。完整正文仍可能由 Pi、云端或显式开启的 CPA 请求日志保存。

**空闲很久后出现 `Attach: HTTP 400 … unknown thread` 是另一种失效。** 此时插件可能还记得 ID，但上游在当前身份下已经找不到线程。本地 30 分钟不是上游的保留承诺；该错误不能证明具体回收时间。插件会丢弃失效映射。只有在 `Resume` / `Attach` 明确报线程不存在、尚未提交本轮、`auto` 模式且客户端提供了可重放的完整文本历史时，才会用**同一凭据**新建线程并提交一次完整历史。`native-only`、仅增量及待答工具结果都不会这样重试。普通 400、权限和限流错误也不会触发这条恢复路径。

如果必须**跨进程恢复同一个云端回合**，仅有本地聊天文本不够；还需要持久化受凭据与调用方隔离的续接映射，并且云端线程仍有效。此版不实现这个保证，也不直接写 CPA 的内部 KV 文件。

### Pi 客户端建议

把 CPA 配为 `openai-responses` 的自定义端点，使用 `/v1/models` 实际列出的 ID 和 CPA 客户端 key。对于当前支持相应字段的 Pi 版本，以下为模型配置片段，合并到 `~/.pi/agent/models.json` 中，不要覆盖已有 providers：

```json
{
  "providers": {
    "cpa-aeon": {
      "baseUrl": "http://127.0.0.1:8317/v1",
      "api": "openai-responses",
      "apiKey": "$CPA_CLIENT_KEY",
      "models": [{
        "id": "REPLACE_WITH_FULL_ID_FROM_CPA",
        "input": ["text"],
        "reasoning": true,
        "thinkingLevelMap": {"off": null},
        "compat": {
          "sessionAffinityFormat": "openai",
          "supportsStrictMode": false,
          "supportsMaxOutputTokens": false,
          "supportsLongCacheRetention": false,
          "supportsOpenAIGrammarTools": false,
          "supportsAdditionalTools": false,
          "supportsToolSearch": false
        }
      }]
    }
  }
}
```

支持文本、使用内联对象 schema 的 function 工具、公开推理摘要及上游报告的 token 用量。每份输入 JSON 限制为 4 MiB；过大的旧会话需要先在客户端压缩。不支持图片/文件、内置云工具、自定义 grammar、强制工具选择、严格结构化输出或服务端 `/responses/compact`。不接收或重放私有推理内容。OpenAI 硬性输出上限不支持；Claude 的必填 `max_tokens` 仅作为兼容提示，**不会限制实际上游输出**。不要依赖它控制成本。

## 构建与验证

```sh
make test
make smoke CPA_BINARY=/absolute/path/to/cpa-v8.1.19
make package
```

`make smoke` 使用独立临时 HOME、真实 CPA 二进制、合成原生 Codex 凭据和回环模拟上游。它验证凭据引用、三种 API、工具成功/失败回填、跨会话拒绝，以及**实际重启宿主**前后云端收到的输入。严格模式、上游错误和内存隔离另有定向测试。未访问真实云服务，未读取操作者的 Pi 会话或登录文件。

`make package` 在 `dist/pkg/` 生成当前平台的 ZIP 及 SHA-256。版本号来自当前提交的正式标签；无标签时为 `0.0.0-dev`。

### 发布新版本

在要发布的提交上创建并推送新标签（例如 `git tag -a v0.1.1 -m v0.1.1 && git push origin v0.1.1`）。[Release 工作流](.github/workflows/release.yml) 使用标签版本编译 Linux/amd64 动态库、运行测试和固定 SDK 版本的 CPA 联调，然后把 ZIP 与 `checksums.txt` 上传到草稿并正式发布。不要移动已经发布的标签。普通 push 不发布；在 Actions 页面手动运行只验证构建和打包，不发布。

许可证：MIT。原始 Magpie 适配与 native ABI 示例见 [NOTICE](NOTICE)。
