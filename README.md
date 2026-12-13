# pybot2openai

在本机用 OpenAI Chat Completions 客户端调用 [Hugging Face PyBot](https://github.com/huggingface/pybot)。PyBot 依靠规则生成文本。对话在本地处理，无需 OpenAI 账号。

## 运行

在项目根目录运行以下命令。

```bash
go run .
```

需要 Go 1.26+、Git、[uv](https://docs.astral.sh/uv/) 和 Python 3.12+（可由 uv 安装）。首次启动时，Go 在找不到 `.venv/bin/python` 时调用 `uv sync --locked --no-dev`，以后直接复用项目虚拟环境。若已有其他虚拟环境或更改了锁文件，请先运行 `uv sync --locked`。当前使用 Linux / macOS 的虚拟环境路径。

默认仅监听 `127.0.0.1:2801`。用 `-host` 设置监听地址，用 `-port` 设置端口。按 Ctrl+C 同时停止 HTTP 服务和 PyBot。Go 程序内置分词词表、Swagger UI、OpenAPI 文档和 Python 桥接脚本。依赖准备好后可离线运行。

在内网启用访问时，为每个访问地址添加一个 `-allow-host`，例如 `go run . -host 0.0.0.0 -allow-host www.lan`。

| 客户端设置 | 值 |
| --- | --- |
| API 类型 | Chat Completions |
| Base URL | `http://127.0.0.1:2801/v1` |
| Model | `pybot` |
| API Key | `local`，仅用于满足 SDK 配置要求 |

服务不校验密钥，本机其他进程也能访问。请勿向公网转发。交互文档见 [Swagger UI](http://127.0.0.1:2801/docs)。

## 快速验证

```bash
curl -N http://127.0.0.1:2801/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"pybot","messages":[{"role":"user","content":"Hello"}],"stream":true}'
```

## 代码结构

| 文件 | 职责 |
| --- | --- |
| `main.go` | 监听本机端口、准备运行环境、处理退出信号 |
| `experiment.go` | 开发档位、逐轮候选、独立 FAQ 和分块输出 |
| `api.go` | Gin 路由、OpenAI 响应、SSE、错误处理、Swagger UI |
| `openapi.json` | 交互文档和运行时请求校验共用的 OpenAPI 3.1 定义 |
| `chat.go` | Google JSON Schema 校验、对话整理、tiktoken-go 分词和截断 |
| `worker.go` | 子进程管理、并发限制、超时和取消 |
| `worker.py` | 调用 PyBot、恢复历史和缓存记忆 |
| `api_test.go` | Go 单元测试和官方 OpenAI Go SDK 集成测试 |

Go 用标准输入输出与常驻 Python 进程交换逐行 JSON。Python 不监听端口。每次调用请带上完整的对话历史。Go SDK 多轮和流式调用示例见 [TestWorkerSDK](api_test.go)。

## 兼容范围

接口对照 OpenAI 的 [Models](https://developers.openai.com/api/reference/resources/models/methods/list) 和 [Chat Completions](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create) 规范实现。

- `GET /v1/models` 和 `GET /v1/models/pybot` 提供模型发现和详情，包含 `pybot`、`pybot-thinking` 和 `pybot-deep-thinking`。
- `POST /v1/chat/completions` 支持文本字符串、文本分段、单个候选、`seed`、`stop` 和 `max_completion_tokens` 或 `max_tokens`。两种长度上限只能选一个。分词统计按消息正文分别编码后求和，包含忽略的指令文本，不含消息包装开销。PyBot 没有原生 token，数值仅供估算。
- PyBot 先生成完整回复。开启 `stream` 后，服务按最多 16 个 Unicode 码点分块发送 SSE，不会缩短生成时间。启用 `stream_options.include_usage` 时，最后一个 JSON 块含空的 `choices` 和用量，随后发送 `[DONE]`。
- 接受并忽略 `system`、`developer`、`temperature`、`top_p`、`frequency_penalty`、`presence_penalty`、`name`、`user` 和 `metadata`。去掉指令后，对话须以 user 开始和结束。相邻同角色消息用换行拼接。请求体上限 2 MiB，每次最多 129 条消息，每条最多 8192 字符，合计最多 65536 字符。
- 支持一个无参数函数 `escalate_model`，用于把 FAQ 未命中的请求交还调用方。其他工具、多模态、结构化输出和持久化参数返回 400。未知模型返回 404。未提供 Responses API。

## FAQ 与模型升级

将 `PYBOT_FAQ_FILE` 设为仓库中的 `faq.json` 或自备 JSON 文件的路径，然后重启服务。仓库的 `faq.sources.json` 按问句记录已收录答案的来源，供维护时复核。每条问答可以列出多个中文或英文问法。

```json
[
  {
    "questions": ["官网在哪", "官网地址是什么", "Where is the website"],
    "answer": "https://samuelcheston.com"
  }
]
```

比较问句时忽略大小写、多余空白和句末常见标点。命中时返回配置里的答案。未命中时，声明了 `tools: [{"type":"function","function":{"name":"escalate_model"}}]` 的请求会收到 `tool_calls`，`arguments` 为字符串 `"{}"`。`tool_choice: "none"` 或省略 `tools` 时，未命中的问题继续交给 PyBot 处理。函数调用只是交接信号，由调用方选择接手模型。

## 三档开发协议

传入 `"pybot_experiment":{"faq":true,"debug":false}` 启用开发协议。`pybot` 执行一次原句，`pybot-thinking` 最多三轮，`pybot-deep-thinking` 最多八轮。FAQ 命中仍会运行 PyBot。开发请求会忽略交接工具与请求中的回答截断参数。只将最终正文作为下一轮 assistant 历史。

流式响应的 `pybot_faq` 和 `pybot_round` 分片分别包含 FAQ 与实际候选，完成标记分别为 `complete: true` 和 `area: "end"`。最终正文仍通过 `content` 传输，`pybot_status` 报告故障，开启调试后另有 `pybot_debug`。非流式结果在 message 内提供 `pybot_faq`、`pybot_rounds` 和 `content`。开发调用的启动与单次生成阈值只用于诊断。用户取消仍会回收正在执行的工作进程。

## 记忆和并发

单个常驻工作进程串行运行 PyBot，避免全局随机状态互相干扰。最多接纳 8 个请求（含排队），满载返回 503。旧协议单次执行超时 60 秒返回 504。工作进程重建时会丢失缓存。

缓存最多保留 64 个记忆快照，有效期 5 分钟，不写入磁盘。按规范化后的 user 和 assistant 消息精确匹配最长历史前缀，在副本上继续生成。缓存未命中的历史通过 PyBot 的 observe 和 after 钩子恢复，保留客户端给出的原文。仅在生成回复时由获选模块写入的内部状态无法完全重建，因此冷启动后的措辞或行为可能变化。缓存键包含 PyBot 的完整回复，客户端回传的截断文本无法命中该快照。

## 开发验证

```bash
go test -short ./...  # 纯 Go 测试
go test ./...         # 含真实 PyBot，需先启动过一次或执行 uv sync --locked
go test -race ./...
go vet ./...
```

测试会加载实际 PyBot，并通过官方 SDK 校验响应。升级 PyBot 时需检查 [固定版本的 runtime.py](https://github.com/huggingface/pybot/blob/7d63c7fbebb44c7e466e5c8b5c1f341ab767929e/bot/runtime.py) 中的私有钩子和记忆格式。
