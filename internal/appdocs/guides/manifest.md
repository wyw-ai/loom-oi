# 应用清单

version 是整数。普通 Action 使用 1，事件和主动请求使用 2。app.code 为稳定标识。runtime.command 为非空字符串数组，不经 shell，不插值，工作目录为清单目录。根 runtime 可被 Action 覆盖。

## Action
actions 下以操作名为键，description 说明用途，input_schema 的根必须是 object，每个属性显式写 type，required 列出必填字段。input_mapping 按本地目标字段到外部参数名映射。handler 默认与操作同名，必须在 ready.handlers 中出现。业务约束由 worker 验证。完整文件见 app-development。

## 扩展
docs 是可选的随包说明或原有文档操作声明。events 声明应用产生的事实，payload_schema 描述内容。订阅来源不写死在包内。
