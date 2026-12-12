# 系统结构与交互

oi 当前通过 OIS、OIC 和独立终端 App 连接消费者与受控能力，采用固定调用关系。消费侧已支持 HTTP API 和 MCP，本版以 MCP 验证完整使用流程，未来可扩展更多消费方式。术语见[概念模型](../concepts/model.md)，本版交付边界见[目标](../goals/beta.md)。

## 调用链与进程边界

```mermaid
flowchart LR
    A[Agent / 消费者] --> M
    A --> H
    subgraph OIS[OIS 进程]
        M[MCP 接入] --> V
        H[HTTP API 接入] --> V
        V[Service 访问范围] --> T[发布成员]
        T --> B[固定绑定: channel / app / action]
    end
    B --> C[OIC 进程]
    C --> W[App worker 进程]
    W --> S[Bash / PowerShell 及其子进程]
```

Service 及其固定来源的成员由 OIS 管理。OIC 主动向 OIS 建立 WS/WSS 长连接，并通过 JSON Lines 与 App 的 worker 通信。业务结果沿原链返回。[Service 发布与调用](../reference/service.md)

接入 Core 后，OIS 把调用处理与持有实际连接的进程分开。原客户端保留 HTTP 和 MCP，外部订阅者可接入 SSE。RA 原生路径直连所选 OIS 的 Redis。OIC 复用 WS/WSS 传递应用上报、订阅、主动调用及回执。已有 worker 仍可只处理 Action。[目标架构图与交互](host-events.md) · [事件触发已有 Action](host-events.md#action-binding) · [兼容性验收](../goals/host-events.md)

| 模块 | 承担的状态与责任 | 实现位置 |
| --- | --- | --- |
| OIS | 持久通道、Service 与兼容配置，在线连接和登记快照、单次调用关联、消费访问检查 | `cmd/ois`、`internal/ois` |
| OIC | 本机配置、App 加载记录、有效 runtime、worker、参数适配和中心登记 | `cmd/oic`、`internal/oic` |
| 主工程协议 | OIS/OIC 的业务无关消息封装、错误、可信 context | `internal/protocol` |
| Shell App | Linux Bash 和 Windows PowerShell 7、平台终端、输入输出、执行句柄与子进程 | `apps/shell` 独立模块 |
| OIC 进程托管 | worker 进程组、后代监督与生命周期清理兜底 | `internal/procgroup` |
| CLI 运行管理 | 后台启动、本地回环控制、PID、状态与停止 | `internal/servicecmd` |

同一份 Shell 工程按目标平台构建。Linux 和 Windows 的 OIC 均登记 `shell.exec_command` 与 `shell.write_stdin`，Service 通过通道区分两台 Host。两个 Action 在各自 Host 共用同一 worker，以便用原执行句柄接续输入和输出。解释器和终端实现在平台包内，执行配置来自本机 `app_config.shell`。

`apps/` 是本仓库收录独立 App 的位置，不是 OIC 插件编译目录；第三方 App 可从任意目录加载，无须修改 OIC。当前各 App 自有少量协议类型与进程管理实现，未来是否提供公共 SDK 另行决定。开发与交付入口见 [apps](../../../apps/README.md)。

### 工作区管理与执行（已确认目标）

现行按 Host 组合的流程见[兼容说明](../reference/ra-workspaces.md#legacy)。下图描述目标机制。RA 通过同一份消费目录发现入口。现行管理和执行使用 HTTP，接入 Core 后，RA 由原生命令和回执完成同一操作。管理操作先保存期望状态，执行请求按当前获授权的实际绑定派发。

```mermaid
sequenceDiagram
    participant R as RA
    participant S as OIS
    participant C as Host 上的 OIC
    participant M as workspace 管理 App
    participant A as 工作区 App 实例
    C->>S: 登记管理 App
    R->>S: 读取消费目录，发现管理 Service
    R->>S: 经管理 Service 创建或修改工作区
    S->>C: 核验管理权限，转交固定来源
    C->>M: 调用管理 Action
    M->>C: 按定义请求所选包的实例
    C->>A: 在获准环境内配置、启动、核对
    A-->>C: 实际能力与状态
    C->>S: 登记实例、工作区归属和成员
    S->>S: 按工作区维护聚合执行 Service
    R->>S: 刷新同一目录，选择工作区并调用成员
    S->>C: 复核授权、来源和绑定后派发
    C->>A: 在原实例执行
    A-->>C: 结果
    C-->>S: 回执
    S-->>R: 可关联的调用结果
```

管理入口独立于项目的启停状态。工作区实例只接受对应执行范围内的调用。停止、重试、部分可用及撤权规则见[管理与执行契约](../reference/ra-workspaces.md)，跨仓验证见[Mac 双项目验收](../goals/ra-workspaces.md#mac-ws-01)。

### 已封板的 Filesystem 与 Browser 扩展

HTTP 与 MCP 均通过 Service 中的固定成员调用 OIC 上的本地 worker。Filesystem 的 Go worker 持有根句柄和写入锁。Browser 的 Node.js worker 启动随包 Chromium，维护页面、会话、事件和 profile。两者可独立安装，普通业务结果沿用现有 JSON 通道。[扩展目标](../goals/oiapp-expansion.md) · [两个 App 的技术参考](../reference/oiapps/README.md)

对于两项图像 Action，扩展版 worker 在受控端编码预览，OIC 在 worker 握手和 OIS 连接两处核对结果能力，OIS 负责将同一有界结果映射到 HTTP 或 MCP。图像字节在调用响应中通过 OIS，文件和浏览器持久状态由受控机管理。Windows 的正常调用及混合版本测试见[开发验证](../../reports/oiapp-expansion/verification.md)。[宿主协议](../reference/app-runtime.md) · [消费端映射](../reference/ois-api.md)

## 启动、加载和发现

1. `ois start` 首次运行从 YAML 导入通道、Service 或旧格式的 Tool/vMCP 定义，以后从持久配置加载发布关系。
2. `oic start` 读取 Host/通道/连接配置，恢复已保存的 App 加载记录，并主动连接 OIS。OIS 核对通道与 Host 绑定；该通道启用 Token 时同时校验凭据。
3. `oic load app.yaml` 解析 Action、Schema 和有效 runtime，启动所需 worker，发送 `start` 并等待 `ready`。所有本地入口成功后才发布完整 App；部分初始化失败回收本次资源。
4. OIC 上报 Host、App、Action 和就绪状态。OIS 更新来源目录，已登记的描述和输入 Schema 可用于发布成员。本地 ready 与中心 registered 分别显示。
5. 管理者在 Service 中用发布名引用固定的 `channel/app/action`。消费者可在 `/mcp/{service_id}` 发现工具并调用，也可通过 HTTP API 指定 Service 和成员的发布名调用。

准确的 CLI 与字段分别见 [CLI](../reference/cli.md)、[配置](../reference/configuration.md)和 [App runtime](../reference/app-runtime.md)。

## 一次命令与持续执行

现行 OIS 校验 Service 的访问规则与成员关系，取得当次固定来源并生成 `call_id`，通过在线通道发送 `invoke`。OIC 按本地定义适配输入并转给 worker，可信身份随 context 传递。

worker 执行 `exec_command`，在本次等待窗口结束时返回输出。命令已结束时返回退出码；仍在执行时返回 `session_id`。消费者继续调用同组 `write_stdin`，每轮是新的调用，但操作同一个命令执行。空 `chars` 用于读取后续输出，非空输入需要原执行具有交互终端。

终端输出由 App 持续采集并分批交付，不使用专用 stdout 订阅或 MCP Tasks。结果载荷对 OIS/OIC 保持业务透明；终端结果字段和取消语义见[终端参考](../reference/terminal-actions.md)。

## 断连、卸载和重启

| 事件 | 责任与边界 |
| --- | --- |
| 通道断开 | OIS 停止向其投递新调用；交付后未获结果的调用可能返回 `CALL_RESULT_UNKNOWN`。不缓存离线命令等待执行。 |
| OIC 重连 | 使用原通道配置重连并重新登记；旧连接的迟到消息不能覆盖新状态。若原 worker 仍活着，已知执行句柄可按原身份范围接续。 |
| 重复 load | 相同有效定义不重复启动；定义变化须先卸载。无文件监听热更新。 |
| unload | 拒绝新调用、撤登记、回收 App 执行并移除加载记录。 |
| OIC stop / worker 退出 | 回收其托管资源；stop 保留加载记录，worker 崩溃不自动重启。 |
| OIC 再次 start | 重新加载已保存记录；新的 worker 不恢复旧执行句柄。 |
| OIS 重启 | 加载持久配置，在线视图由重新连接与登记恢复；不承诺旧在途调用恢复。 |

Linux 使用 PTY 和私有 subreaper 监督普通后代，Windows 使用 ConPTY 和 Job Object。它们负责当前托管范围内的资源回收；不是对恶意程序的隔离沙箱。

## 管理、消费与本地控制

OIS 管理 API 修改中心定义并查询登记；MCP/REST 消费入口使用 vMCP 绑定和访问规则；OIC CLI 的 load/unload 管理本地接入。当前没有从 OIS 远程上传 App 或替用户执行 `oic load` 的管理接口。

OIS/OIC CLI 使用独立的本地回环管理接口，其自动生成的控制凭据与公开 OIS 的可选 Token 分开。默认关闭公开 Token 并不关闭内部回环控制认证。

业务参数不能更改固定来源或 runtime；同 Tool 不原位换绑，配置变更仅影响后续请求。配置、登记、命令状态的持久化边界各自独立，不能把“配置可恢复”理解成“执行可恢复”。
