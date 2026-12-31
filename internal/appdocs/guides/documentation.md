# 给应用添加使用说明

在 app.yaml 根增加一项

```yaml
docs:
  index: docs/index.yaml
```

创建 docs/index.yaml 文件

```yaml
title: 工具入门
keywords: [问候, 示例]
documents:
  - id: guide
    title: 如何发送问候
    summary: 一次完整调用
    keywords: [ping]
    file: guide.md
    actions: [ping]
```

docs/guide.md 写清用途、何时使用、必需输入、一个可运行的最小调用及预期回执、常见错误和后续操作。actions 列出查看此篇所需的已声明成员，省略则具有可见操作的实例可读。不可写凭据、任意外部路径或链接到包外的文件。正文用 UTF-8 的 .md 或 .txt，单篇至多 64 KiB，正文合计 256 KiB。

索引和正文一并装包，运行 oic validate app.yaml，重新加载后在 OI 目录核对可见性，按 app、target、doc 读回。不要求新增 handler。已有只读 docs 查询操作可以显式增加 docs.action 为 docs，原 Action 的授权继续生效。
