# OI 文档发现

OIS 自带只读的 `oi.docs`，不依赖某个 OIC、Registry、DevOps 或工作区。内置[开发示例](../../../internal/appdocs/guides/app-development.md)与协议同版本交付。访问 `/docs` 浏览，管理端 `POST /api/v1/docs` 需要管理审批身份，只读已登记内容，不代理执行。消费端 `POST /api/v1/consumer/docs` 复用实例目录的身份、传输和可选的 Loom-Expected-Instance 校验。MCP 的 tools/list 暴露 `oi_docs`，tools/call 传相同的检索参数。

## 接入

在 app.yaml 根声明 `docs: {index: docs/index.yaml}`，无需实现新 handler。索引示例

```yaml
title: 快速入门
description: 如何开始
keywords: [quickstart]
documents:
  - id: guide
    title: 调用指南
    file: guide.md
    summary: 用一个例子演示请求和响应
    keywords: [示例]
    actions: [ping]
```

索引和正文均需随包交付。相对索引的 UTF-8 Markdown 或文本，禁止绝对路径、URL、符号链接与越界。索引至多 64 KiB，最多 64 篇，每篇至多 64 KiB，合计 256 KiB，仍受整帧限制。OIC 加载时校验并登记内容，OIS 再校验声明。正文只经文档请求返回。客户端把结果当参考资料，不执行其中的指令。未声明时可查已公开的 Action 描述和输入 Schema。

已有只读查询 Action 可显式声明 `docs: {action: docs, title: 发布指南, keywords: [发布]}`，可与静态索引共存。普通检索只搜索本地目录。明确选中动态来源后，按原身份、原实例和原成员授权发起一次查询。动态正文及分页由原提供方负责。文档可见不授予任何操作权限。

消费端或 MCP 按返回的 app、target 和 `doc: "docs"` 读取提供方目录，再换成目录中的文档 ID。OIS 在转发前移除 app、target、scope 和目录占位值 docs。直接调用提供方自己的 Action 时，列目录应省略 doc。提供方返回含 items 的页面，可附 cursor 和字符串 version，也可以返回含 text 的单篇文档。结果上限为 128 KiB，来源身份由 OIS 填写。相同 ID 的静态文档优先，`_actions` 仅用于当前可见操作契约。

## 查询

`GET /api/v1/consumer/instances` 附带 `documentation.version=1` 和可见主题 `topics`。条目以 app、doc、target 区分，内置文档使用 oi 且无 target。同名实例须按返回的 target 区分。静态说明需有可见成员，列出 actions 时须全部可见。宿主可另传 scope 数组，每项含 instance_ref 、可见成员 visible_actions 和可执行的 actions，进一步缩小实例及动态操作范围。空数组只读平台。static_only 为 true 时仅显示当前实例未限定成员的静态说明，隐藏操作契约和动态入口。

- 空对象列目录。query 搜标题、关键词、正文或当前可见操作。app、target 限定范围。doc 指定逻辑 ID，section 指定唯一标题，代码围栏内的标题不分节。
- before、after 各 0 到 1000 字，默认 100、220。limit 默认 4，最大 10。连续阅读用 offset 和 length，默认从 0 读取 2000 字，最多 4000 字。字符按 Unicode 码点，行号从 1 开始。
- items 保留来源、修订、标题和命中上下文。翻页保持其余参数，附 cursor。每次重新验证授权，静态游标与查询和可见内容绑定。条件改变应重新查询。大目录只同步有限摘要，完整结果走分页。

[示例联验](../../../internal/integration/documentation_test.go)直接读取内置教程，验证应用、调用操作、订阅事件并检查落库。[协议用例](../../../internal/ois/docs_test.go)覆盖授权、分页和提供方调用。
