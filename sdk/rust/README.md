# 嵌入式 OIC SDK · Rust

适合已经有 Core、数据库和任务循环的服务。Rust SDK 与宿主链接同一份相邻的 `loom-core`。源码使用 `sdk/rust` 目录，也可将该目录原样放到同级仓库的 `vendor/loom-oic-sdk`。两种布局中的相对路径都指向同一个 Core。

## 对接方式

1. 从已经确认的 OIS 配对记录取得 realm、双方稳定端点和凭据。宿主使用 `Peer::new` 和 `native::Client::new` 创建客户端。按 OIS 实例隔离不同连接。使用 HTTPS 或本机 HTTP 读取发现、配对与授权目录。只将本次生效、来源可信的成员交给业务层。
2. 实现 [native::Host](src/native.rs)。应用自行决定是否接收调用、要写入的领域对象以及回执内容。收件时先核对发布成员和调用者，再在同一事务保存去重、业务结果和待发回执。存储故障返回错误，保留未确认帧。无效帧先隔离再确认。
3. 调用 `Client::poll` 并在临时传输失败时退避。只消费 Service 时传 `None`。反向提供能力时传 `registration` 生成的清单。SDK 续登记、从发件箱取出待发消息、接收并验签、在宿主提交后确认。重新连接仍用原逻辑身份，进程消费身份由 Core 分配。
4. `native::invoke` 产生普通调用，`native::control` 使用新的控制请求号查询或取消原调用，`native::publish` 上报已授权的事件。保存和重投原始信封，以免重新计算时限。`Publication::matches` 校验 Service、成员和来源，实际执行还应再次校验宿主授权和修订。
5. OIS 将已配置的订阅映射成 Action 时，处理器仍收到普通调用。对外 SSE 只提供授权事件。工具的私有回执始终与原调用关联。

[双向联验](../../scripts/e2e/sdk_ra.py) 使用真实 OIS、Redis 和嵌入此库的 Rust 宿主。`--failover` 验证提交与确认之间中断后的接手。`--events <oic>` 验证事件经独立 OIC 和规则应用触发已发布的入口。
