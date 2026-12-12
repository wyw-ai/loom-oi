# 概念与标识

oi（loom-oi）让 Agent 调用不同机器上的受控能力。当前把受控端的能力包装成 App 和 Action，经 OIC 接入 OIS，由 Service 按固定来源组合和发布，并提供 HTTP API 和 MCP 两种接入方式。本版通过 MCP 验证完整使用流程，未来扩展更多消费方式。下列术语适用于当前 beta；整体关系见[架构](../architecture/system.md)。

## 组成

| 概念 | 定义与职责 | 当前标识或组织方式 |
| --- | --- | --- |
| oi / loom-oi | 项目整体，连接消费者与不同机器上的受控能力 | 当前消费接入为 HTTP API 与 MCP；组件包括 OIS、OIC 与 App |
| OIS | 中心服务，维护 Service、成员的固定绑定和兼容发布配置，处理管理、MCP 与 REST 调用并转交执行 | `ois` CLI 启动的服务进程 |
| OIC | 受控侧通用宿主，加载本地 App 描述，托管 worker，连接 OIS，适配并交付参数 | `oic` CLI 启动的服务进程 |
| Host | 实际承载 OIC 和 App 的宿主机 | 本地显式配置 `host.id`；不是 Agent 的路由参数 |
| 通道 | OIS 配置的固定 OIC 连接入口 | `channel.id`；OIS 配置 `expected_host_id`，一条通道只接受一个活动连接 |
| App / oiapp | 一组相关 Action 的接入单位，包含 YAML 描述和配套业务实现 | 本地 `app.code`，例如 `shell`、`filesystem` |
| Action | App 内可调用的操作，声明本地输入及执行入口 | `actions` 的键，例如 `exec_command`；在通道和 App 范围内定位 |
| runtime / worker | runtime 声明启动方式；worker 是 OIC 按该配置托管的实际进程 | 通过 stdin/stdout 上的 JSON Lines 接受调用 |
| Service | 把一个或多个通道的 Action 按固定来源组合，设置访问规则和 MCP 发布选项 | 例如 `/mcp/workbench` |
| Service 成员 / MCP Tool | 在 Service 内以唯一发布名引用一项 Action | `source.channel/app/action`，例如 `linux_exec_command` 指向 `linux-151/shell/exec_command` |
| vMCP | beta 的兼容发布配置，导入后展开为同 ID 的 Service | 仍在旧管理接口下维护的资源见 [Service 兼容规则](../reference/service.md) |

Host 承载 App，App 组织 Action。Host 和 Action 登记视图来自 OIC。Service 可发布多台 Host 的 Shell 成员，每次调用只派发到该成员的固定通道。

“Node”不作为 Host 的别名。未来若引入逻辑节点或负载池，需要单独定义；当前没有该实体。

### 接入 Core 后的概念（目标）

| 概念 | 在 OI 中的含义 |
| --- | --- |
| Event 与 Event 成员 | App 声明能够上报的事实类型。OIS 将获准的来源按发布名纳入 Service，消费者按可见范围订阅。[发布边界](../reference/service.md#event-members) |
| Subscription | 持续有效的逻辑消费关系，包含来源范围、消费身份、修订和处理位置。目的地可为支持事件的 App、受权外部接收者或已有 Action。 |
| Action 绑定 | 一种订阅投递方式。OIS 用获准的事实正文生成正常调用，旧 worker 仍只接收原有协议。 |
| Ownership | 某个运行中的 OIS 进程暂时持有一项资源的关系。Channel 是 OI 定义的资源，Core 按域、逻辑端点和稳定资源键管理归属及代次。 |
| 事实、命令、回执 | 一项已发生的变化、一次要求目标处理的请求、推进该请求的结果或进度。来源事实 ID、命令请求 ID 和设备调用 ID 各自独立。 |

同一个 App 可以提供 Action、发布 Event，或者只主动订阅和调用。接入方式见[目标架构](../architecture/host-events.md)和[清单扩展](../reference/app-events.md)。

### 工作区目标中的身份

[工作区管理与执行契约](../reference/ra-workspaces.md)扩展以上模型。一个 Host 上的管理 App 持有多个工作区定义。一个工作区以稳定 ID 标识，选择执行环境与 App 包。包可复用，每个项目中的实际实例独立登记。管理 Service 面向这些定义，执行 Service 每个工作区一份，发布该项目可用的实例成员。工作区名称、工具别名与磁盘路径均不承担身份识别。

## 两侧 Schema

OIS 的 Tool 输入 Schema 用于消费侧说明，本地 App 的 Action Schema 用于执行参数适配。二者由各自负责的一侧维护，登记不会自动覆盖中心定义，加载也不要求两份 Schema 相等。

`handler` 表示 worker 中处理操作的入口名，省略时取 Action 名；它不是可由消费者传入的任意命令。调用的 `arguments` / `input` 是业务参数，不能覆盖可信身份、固定通道或 runtime。具体规则见 [App 描述与运行协议](../reference/app-runtime.md)。

## 调用、执行和协议会话

| 标识 | 含义与范围 |
| --- | --- |
| `call_id` | 一次调用的关联标识；每次 `exec_command` 或 `write_stdin` 请求各自获得调用 ID。有限周期去重不等于跨重启恰好执行一次。 |
| `session_id` | 终端 App 管理的一次持续命令执行，绑定原 App worker 和可信访问范围；用于后续输入或读取。 |
| `Mcp-Session-Id` | MCP 初始化及后续 HTTP 请求使用的协议会话标识；不是终端执行句柄。 |
| `context.access_identity` / `context.vmcp_id` | OIS 建立并传递的消费身份及 vMCP 范围，不能从业务参数中声明。 |

匿名消费者在同一 vMCP 内共享 `anonymous:<vmcp_id>` 身份，随意附加 Bearer 内容不会产生独立用户。共享凭据也不自动把多个 Agent 分成不同用户。`session_id` 本身不是凭据。

新 `exec_command` 创建独立执行，不自动继承此前命令的工作目录和环境变量；持续交互通过原句柄接续同一执行。执行结果和期限见[终端 Action](../reference/terminal-actions.md)。

### Filesystem 与 Browser 扩展中的标识

下列语义已封板，随新 App 实现。消费端应按提供该标识的 App、实例和可信身份使用它。

| 标识 | 含义 |
| --- | --- |
| Filesystem 的 `revision`、`cursor` | revision 描述完整文件原始字节的版本，供条件写入核对。游标由实例签发，在原调用范围续读文本或目录页。 |
| Browser 的 `session_id`、`tab_id` | Browser worker 拥有会话及其标签。会话属于可信身份与 vMCP，调用一个页面需同时给出两个 ID。终端中的同名字段指向命令执行。 |
| Browser 的 `document_id`、`snapshot_id`、`ref` | 标识标签中的文档、一次语义观察以及该次观察捕获的特定元素。导航或页面更新会影响引用的有效性。 |
| Browser 的 `operation_id` | 查询已经发起的页面操作，例如用独立调用处理弹窗后查回原点击结果。一次 OI 调用仍由 `call_id` 标识。 |

权限及失效条件见 [Filesystem 契约](../reference/oiapps/filesystem.md)和 [Browser 契约](../reference/oiapps/browser.md)。

## 就绪与可用

- 本地 ready 表示相关 worker 已完成初始化并支持对应 handler。
- registered 表示当前能力快照已获得 OIS 的登记确认；本地加载成功时，中心登记可以仍为 pending。
- available 需要固定通道在线、完成当前登记且相应 App/Action 当前就绪。断线后保留的登记是旧快照，不能证明当前可执行。

状态查询仅代表查询时刻；真正调用仍需检查对应绑定和依赖。完整查询字段见 [OIS API](../reference/ois-api.md)。
