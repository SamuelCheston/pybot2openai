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
| `experiment.go` | 开发档位、逐轮候选和分块输出 |
| `api.go` | Gin 路由、OpenAI 响应、SSE、错误处理、Swagger UI |
| `openapi.json` | 交互文档和运行时请求校验共用的 OpenAPI 3.1 定义 |
| `chat.go` | Google JSON Schema 校验、对话整理、tiktoken-go 分词和截断 |
| `worker.go` | 子进程管理、并发限制、超时和取消 |
| `worker.py` | 调用 PyBot、恢复历史和缓存记忆 |
| `faq.py` | 检索 FAQ 资料并组织 PyBot 回答候选 |
| `hybrid.go` | 混合模式的选档、轮次、FAQ 约束与交接 |
| `api_test.go` | Go 单元测试和官方 OpenAI Go SDK 集成测试 |

Go 用标准输入输出与常驻 Python 进程交换逐行 JSON。Python 不监听端口。每次调用请带上完整的对话历史。Go SDK 多轮和流式调用示例见 [TestWorkerSDK](api_test.go)。

## 兼容范围

接口对照 OpenAI 的 [Models](https://developers.openai.com/api/reference/resources/models/methods/list) 和 [Chat Completions](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create) 规范实现。

- `GET /v1/models` 和 `GET /v1/models/pybot` 提供模型发现和详情，包含 `pybot`、`pybot-thinking` 和 `pybot-deep-thinking`。
- `POST /v1/chat/completions` 支持文本字符串、文本分段、单个候选、`seed`、`stop` 和 `max_completion_tokens` 或 `max_tokens`。两种长度上限只能选一个。分词统计按消息正文分别编码后求和，包含忽略的指令文本，不含消息包装开销。PyBot 没有原生 token，数值仅供估算。
- PyBot 先生成完整回复。开启 `stream` 后，服务按最多 16 个 Unicode 码点分块发送 SSE，不会缩短生成时间。启用 `stream_options.include_usage` 时，最后一个 JSON 块含空的 `choices` 和用量，随后发送 `[DONE]`。
- 接受并忽略 `system`、`developer`、`temperature`、`top_p`、`frequency_penalty`、`presence_penalty`、`name`、`user` 和 `metadata`。去掉指令后，对话须以 user 开始和结束。相邻同角色消息用换行拼接。请求体上限 2 MiB，每次最多 129 条消息，每条最多 8192 字符，合计最多 65536 字符。
- 支持一个无参数函数 `escalate_model`，用于把 FAQ 未命中的请求交还调用方。其他工具、多模态、结构化输出和持久化参数返回 400。未知模型返回 404。未提供 Responses API。
- 可选对象 `pybot_translation` 只能与 `pybot_mode: "faq"` 一起使用。`target` 指定最终回答语言（`zh` 或 `en`），由调用方据此决定返回正文是否还需翻译；`source_question` 是工作问句经翻译时对应的未翻译任务，只用于核对 FAQ 条目，不写入对话、记忆或候选；`faq` 是调用方预热的 FAQ 英文副本，只用于给工作问句形成候选，原资料始终是核对依据并继续服务其他客户端。旧客户端省略整个对象时保持原行为。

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

FAQ 在启动时加载进 Python。PyBot 的 `portal_faq` 模块用中英文常见改述和相关词查找条目。问某一个地址时，它可以从多链接条目中提取相关链接。多个独立子问都有资料支撑时，它按提问顺序组织回答。匹配证据不足或条目难以区分时，继续由 PyBot 的其他规则处理。

普通请求如果声明了 `escalate_model` 且允许工具调用，未采用 FAQ 候选时会收到无参数的 `tool_calls`。交接由调用方执行。省略工具或指定 `tool_choice: "none"` 时，会收到 PyBot 的回复。

## 混合模式

传入 `"pybot_mode":"chat"` 或 `"pybot_mode":"faq"` 启用混合模式。三档模型共用该字段，与 `pybot_experiment` 互斥；省略该字段的请求保持原有行为。

- `chat` 关闭 FAQ 模块并忽略工具，只返回 PyBot 的规则回复。多轮时按分句分别回答并按提问顺序合并。
- `faq` 启用 FAQ 模块。只有 `portal_faq` 采用的答案覆盖整个请求时才返回正文；未加载、无命中、覆盖不足和多轮答案冲突都返回唯一的无参 `escalate_model`，正文为空。尝试只使用保留原意的同义问法，不拆分条件。
- 带 `pybot_translation` 时，原问与译问在同一次调用内核对同一份 FAQ 数据。`source_question` 省略时，工作问句本身就是原问。
- `pybot_translation.faq` 的每个条目用 `index` 关联原资料条目，并要求英文答案与原答逐行链接一致；无法对应的条目不进入副本，该条目沿用原资料。机器译出的问法与其他条目的人工问法同名时一律丢弃，不覆盖人工条目。副本只替换候选形成所用的数据，原资料不改动。
- 只有来源条目、行号和实际采纳范围都能精确对应时才复用人工原答；指向不同条目或不同链接、仅译问命中而原问无法核实覆盖范围时都不采用；原问完整命中而译问无结果时保留原问的人工原答。正文实际语言由调用方判断是否回译。
- 轮数按模型取 `pybot` 一次、`pybot-thinking` 最多三轮、`pybot-deep-thinking` 最多八轮，不为跑满次数重复相同输入。每轮沿用 60 秒单次超时。

流式响应由 `pybot_round` 发送每轮结果与候选，由 `content` 发送最终正文，交接时发送 `tool_calls`。非流式响应在 message 内提供 `pybot_rounds`。交接工具与最终答案互斥。

FAQ 匹配会保留问题对象：问题里出现的专有名词既不在命中的问法里、也不在答案里时，视为跨对象替换，不采用该条目。

## 三档开发协议

传入 `"pybot_experiment":{"faq":true,"debug":false}` 启用开发协议。`pybot` 执行一次原句，`pybot-thinking` 最多三轮，`pybot-deep-thinking` 最多八轮。`faq: true` 为各轮启用 FAQ 规则。获选的 FAQ 回复进入该轮及最终正文。开发请求会忽略交接工具与请求中的回答截断参数。只将最终正文作为下一轮 assistant 历史。

流式响应由 `pybot_round` 发送每轮实际候选，由 `content` 发送最终正文，`pybot_status` 报告故障。调试开启时，`pybot_debug` 包含额外信息，FAQ 候选的模块名为 `portal_faq`。非流式响应在 message 内提供 `pybot_rounds` 和 `content`。开发调用的启动与单次生成阈值只用于诊断。用户取消仍会回收正在执行的工作进程。

## 记忆和并发

单个常驻工作进程串行运行 PyBot，避免全局随机状态互相干扰。最多接纳 8 个请求（含排队），满载返回 503。旧协议单次执行超时 60 秒返回 504。工作进程重建时会丢失缓存。

缓存最多保留 64 个记忆快照，有效期 5 分钟，不写入磁盘。按规范化后的 user 和 assistant 消息精确匹配最长历史前缀，在副本上继续生成。缓存未命中的历史通过 PyBot 的 observe 和 after 钩子恢复，保留客户端给出的原文。仅在生成回复时由获选模块写入的内部状态无法完全重建，因此冷启动后的措辞或行为可能变化。缓存键包含 PyBot 的完整回复，客户端回传的截断文本无法命中该快照。工作进程在结果里附带命中快照的历史长度与重放轮数，只用于 Go 与 Python 之间的诊断，不进入 HTTP 契约。

## 开发验证

```bash
go test -short ./...  # 纯 Go 测试
go test ./...         # 含真实 PyBot，需先启动过一次或执行 uv sync --locked
go test -race ./...
go vet ./...
```

测试会加载实际 PyBot，并通过官方 SDK 校验响应。升级 PyBot 时需检查 [固定版本的 runtime.py](https://github.com/huggingface/pybot/blob/7d63c7fbebb44c7e466e5c8b5c1f341ab767929e/bot/runtime.py) 中的私有钩子和记忆格式。
