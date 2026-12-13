# pybot2openai 工作规则

- [openapi.json](openapi.json) 同时供交互文档和运行时校验使用。变更请求、响应或流式事件时，同步检查契约、处理代码、[SDK 测试](api_test.go)以及 Go 门户的调用方式。
- Go 与常驻 Python worker 按行交换 JSON。变更 worker 协议或状态时，检查多轮历史、并发限制、超时和取消路径。升级 PyBot 时，核对 [README](README.md#开发验证)所列的固定上游版本和私有钩子。
- 编辑 [faq.json](faq.json) 时同步核对 [faq.sources.json](faq.sources.json) 的来源，保留中英文问法的原意。涉及 FAQ 路由时验证命中、未命中与升级交接。
- 先用 `go test -short ./...` 做纯 Go 验证。涉及 Python 或真实 PyBot 的改动按 README 准备锁定的虚拟环境，再运行 `go test ./...`。并发相关改动运行 `go test -race ./...`。
