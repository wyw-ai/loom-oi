# OI 接入 Loom Core 的目标架构

**已确认，待实现。** OIS 通过 Service 发布能力并核定使用范围。Core 负责消息传递、路由和恢复。OIC 托管本机实例，OIApp 决定何时发布事实、如何消费或调用其他能力。普通客户端、RA 和 App 可以独立使用 OI。

[目标与验收](../goals/host-events.md) · [Service 发布边界](../reference/service.md#event-members) · [OIApp v2 清单与运行契约](../reference/app-events.md)

## 改造前后

两图从左到右依次是 Agent 和其他客户端、OIS、包含 OIC 与 OIApp 的 Host。图中的应用仅用于说明数据流。

**当前实现**。Remote Agent 使用 OIS 的 HTTP 目录与调用接口，MCP 客户端可从 MCP 调用同一 Service 成员。OIS 校验权限和成员绑定，再向目标通道发送 `invoke`，按连接和 `call_id` 收回结果。Host 原本就能经 WS/WSS 上报登记、心跳和回执。worker 尚无通用的主动调用或事件发布入口。代码入口为 [OIS 调用](../../../internal/ois/invoke.go)、[OIS 连接](../../../internal/ois/connection.go)和 [OIC worker](../../../internal/oic/worker.go)。

![改造前，Agent 经 HTTP 或 MCP 调用 OIS，OIS 将请求发往固定 Host，结果沿原调用返回](assets/host-events-before.svg)

**目标设计。** OIS 在进程内使用 Core，多个实例可以共同组成一个逻辑端点。通道管理登记自己持有的连接，消费发往该资源的下行命令和投递。上行由通道管理核实来源后进入同一套事件机制。OIC 与 OIApp 无需直接连接 Redis。无需独立的 Core 服务，也不要求另装一个事件 Service。

![接入 Core 后的 Agent、OIS 与 Host。微信发布事实，Today Use 通过已有 Action 消费，规则 App 独立订阅](assets/host-events-after.svg)

本规范采用 [Loom Core](https://github.com/wyw-ai/loom-core) 的统一事件协议与路由契约（`docs/spec/protocol.md` 和 `docs/spec/routing.md`）。消息语义、订阅进度、归属代次和重投规则由 Core 定义。通道、App、Service、工作区及执行身份由 OI 解释。两侧各自部署，跨部署信封携带获准的正文或可读取的引用，不能只传对端私库中的事件 ID。

## 模块与状态

| 模块 | 负责的决定和记录 |
| --- | --- |
| 协议接入 | HTTP API 和 MCP 保持原有发现、调用、结果及错误格式。SSE 向外部客户端推送获准内容。Core 原生端点直接收发消息。OIC 接入继续使用 WS/WSS。 |
| 资源与目录 | 维护逻辑 OIS 身份、授权、通道与预期 Host、有效登记、App 实例、工作区和 Service。目录展示获准的 Action 与 Event 成员，保留固定来源和适用修订。 |
| 调用管理 | 核实调用主体和目标成员，冻结调用身份、来源、结果格式、执行尝试、期限与回程。关联受理、派发、取消、核对与终态。 |
| 事件与订阅管理 | OIS 解释发布和消费权限、成员选择、正文可见范围及投递目标。内嵌 Core 提供事实分发、定向命令、回执关联、独立进度和恢复。 |
| 通道管理 | 维护本进程实际 WS 连接，登记和续期资源归属，交接时隔离旧代次。只向固定通道上的目标实例发送已核准的内容。核验上行登记、事实、请求和执行结果。 |
| 持久化 | 同一逻辑部署共享权威配置、授权、有效登记、绑定修订、订阅、请求、去重及待发记录。允许重建本地缓存。各进程仅在本机持有实际连接和等待对象。 |

Core 在宿主事务内登记事实和待发记录。接收方先把收件、处理结果或可恢复待办持久提交，再确认传输。允许进程内直接调用校验函数，无需逐层发送 Redis 消息。高频媒体走独立通路，事实可携带时间范围与获准读取的引用。数据库产品、Redis 键布局、具体 SDK 签名和帧名留给实现设计。

## 接入与运行

1. **启动与配对。** OIS 加载同一部署的发布配置和授权，注册 Core 处理器。配对确定通信域、逻辑端点与受限身份。HTTP 保留发现和配对能力。RA 内嵌 Core 直连所选 OIS 的 Redis Streams，原生命令、回执和反向入口调用不经 HTTP POST 加 SSE 中转。未接入 Core 的客户端保留原有入口。
2. **设备上线。** OIC 与 worker、OIC 与 OIS 两段分别协商扩展能力。OIS 核验通道和 Host，收到有效登记后才将能力置为可用。登记包含实际 App 实例、Action、可发布的 Event 及适用的工作区归属。未协商新能力时只走双方支持的旧协议。
3. **发现与授权。** OIS 按登记和发布规则维护 Service 与工作区目录。一次配对、连接成功或知道资源键均不自动获得读事件、调用 Action 或管理工作区的权限。原生路径需满足对应的身份与传输保护要求，不得伪造 HTTP 鉴权上下文。
4. **收发。** `event` 表示已发生的事实，可匹配零到多个订阅。`command` 要求一个逻辑目标接手一次请求。`receipt` 只按原调用的可信反向路径返回。事实可以产生新的命令，二者分别保留身份和因果关系。普通订阅不能取得私有回执。

<a id="ownership"></a>

## 通道归属与多实例

**固定来源回答要用哪项能力，Subscription 回答哪个逻辑处理器要接手，Ownership 回答哪个实例现在能动用这项资源。** 三者都不能代替授权。

- Action 的固定来源是 `(channel, app, action)`。事件来源按通道、实际发布实例与事件名核实。App 接收者由订阅目标决定。允许同一 Host 绑定多个 Channel，不能按主机名或 App 名猜测通道。
- OIS 对外提供稳定资源键。以 `(office, ois-office, channel:windows)` 为例，前两项是通信域与逻辑端点，第三项由 OIS 解释。Core 只按键处理临时归属。OIS 持久 `instance_id` 标识部署，各进程另有独立运行身份。RA 适配器从获准的工具绑定取得键并带上预期来源和适用的工作区修订，模型无需选择进程或代次。
- 两个 OIS 实例可以注册相同订阅。普通消费组能分摊收件。定向下发还要求持有匹配资源的有效代次。缺键、错绑或无法确认归属时禁止派发。不得让所有 Host 先收全量消息再丢弃，也不需要给每条连接手工配置路由。
- 通道可用后取得归属，断线释放，崩溃后到期回收。接管须使用更高代次。续租、释放、登记更新、投递确认与执行准入都核验当前实例和代次。若旧连接可能继续发送，须在最终接收处隔离旧代次，或先保证旧连接失效。
- OIS-A 回答目录查询时应看到 B 或 C 的有效登记。工作区管理、自动发布、撤权与改绑也依据部署级状态。同一绑定从 B 切到 C 不改变工作区身份、工具来源或订阅位置。若实际实例、工作区或能力契约被替换，按原绑定和修订复核，不能静默换目标。

[现行 Server](../../../internal/ois/server.go) 的连接、登记和等待记录在进程内，[工作区发布](../../../internal/ois/workspace_publication.go)也读取本地连接。多实例实现须补足共享状态、持久收件与接管。HTTP 分页游标、配对中的请求和 MCP 会话也须能由正确实例接续，不能把临时进程身份当作逻辑部署身份。

### RA 读取 Windows 文件

RA 在本地事务中保存 ToolCall 与待发命令，向 `ois-office` 提交 `request_id`、固定工具绑定、资源键和参数。OIS 按可信调用身份、授权与绑定校验。通道管理可直接注册为定向命令处理器，只有持有者能向该 OIC 发出 `invoke`。结果经实际执行连接和 `call_id` 核实，OIS 一起保存执行结果和待发回执。RA 按请求归回原 ToolCall，由 RA 决定 Run 续跑。

Windows OIC 从 B 重连到 C 后，B 释放或失效，C 重新登记并取得下一代归属。同一 Session 的下一次读取沿用原目录绑定，分配新请求 ID。迟到的旧结果只能核对旧请求。旧请求恢复规则见下文。跨部署调用方和 OIS 分别持有自己的数据，无需读取对端私有事件库。

<a id="action-binding"></a>

## 一条订阅直接调用已有 Action

一份授权订阅可以把已发布的事件绑定到已发布的 Action。由 OIS 管理这份绑定，并代指定的消费身份发起普通调用。目标 App 不需订阅、接收事件帧、接入 SDK 或修改清单。这里的 YAML 描述 OIS 侧的关系，字段名用于说明语义，当前版本尚不能加载该配置。

```yaml
id: wechat-to-today
source:
  service: wechat
  event: message_received
target:
  service: today-use
  action: record_message
```

示例中获准的正文为 `{"sender":"alice","content":"测试消息 817"}`。如果已有 Action 就接收这两个字段，原样传入正文。假设目标改用 `text` 接收内容，可在绑定上声明 `input_mapping: {sender: sender, text: content}`，左边是目标参数，右边是正文中的来源字段。目标只收到映射选出的值。这一步生成 Service 调用参数，和 OIC 按目标 App 清单进行的本地参数适配分开。不得传入整份事件信封、私有上下文或调用凭据。

```mermaid
sequenceDiagram
    participant W as 微信 OIApp
    participant A as Host A 的 OIC
    participant S as OIS 与内嵌 Core
    participant B as Host B 的 OIC
    participant T as 原版 Today Use
    W->>A: 上报 message_received 和稳定来源标识
    A->>S: WS/WSS 传递来源实例与事实
    S->>S: 核实登记和发布权限，提交事实
    S-->>A: 确认已收件
    S->>S: 匹配订阅，按获准正文准备调用
    S->>S: 登记唯一请求，复核双方权限和固定目标
    S->>B: 当前持有者下发原协议 invoke
    B->>T: 调用已有 record_message
    T-->>B: result 或 error
    B-->>S: 原连接和 call_id 返回结果
    S->>S: 保存本订阅的调用结果与处理位置
```

1. **谁能建立。** OIS 在建立绑定时核验操作者的管理范围，并保存可核实的执行主体、授权依据、源及目标成员、映射、修订和生效位置。执行主体必须同时有权读取来源事件并调用目标 Action。发布者身份、管理者凭据和事件正文不得自动成为执行身份。
2. **谁来匹配。** 微信只报告自身事实。OIS 按受信通道和实际实例校验发布范围，重传同一次上报应认回同一事实。Core 按逻辑订阅独立分发。源端收件确认不表示目标已完成，接收者不存在时事实仍可成立。
3. **怎样产生参数。** 先按授权裁剪，兼容时直接用正文，否则限于明确的顶层取值、选择和改名。配置时检查已知冲突，消费时检查实际字段及可适配性。缺少必填值或类型不兼容时记录失败，禁止派发。正常调用仍走 OIC 的现有参数适配。脚本、条件分支、模型推理和多步编排交给独立 App。
4. **怎样避免重复。** 在部署范围内按 `(订阅 ID, event_ref)` 登记一次消费，原子保存命中的修订、参数、固定目标、稳定请求 ID 与可靠待办，再确认该次传输。换进程、传输重投或修改修订不能重建同一请求。两个独立订阅分别处理，同文不同事实也分别处理。
5. **如何派发。** 通过正常 Service 调用路径重新检查订阅状态、来源可见范围、目标调用权、实际来源与适用修订。已撤权、停用、来源换绑或超期均不得开始新动作。当前通道持有者只交付既有 `invoke`。无需向旧 Host 下发事件帧。
6. **如何收尾。** 回执仅完成该订阅派生的调用。分别记录事实收件位置、待办和执行结论，结果可按事实 ID、订阅 ID、请求 ID、调用 ID 查询。只有目标确认成功才标记执行成功。失败或未知不能阻断其他订阅，也不把结果广播给原事件订阅者。

[微信与 Today Use 的验收步骤](../goals/host-events.md#wechat-today-use)用实际目录中的已有成员核验此路径。

## App 主动订阅与主动调用

支持扩展协议的 App 可以在运行中经 OIC 建立、修改、取消订阅。OIC 从真实 worker 关联本机实例与工作区。OIS 核权后绑定接收者，返回有效范围、修订与覆盖起点。收到事实时，接收方可以是原生 App、绑定到 Action 的处理器或获权的外部客户端，各自独立确认。订阅变更按来源位置交接，断线从已确认进度恢复，不可补读的范围明示缺口。取消一份订阅不影响其他接收者。

规则引擎作为 Host 上的普通 OIApp 独立接收微信事实，执行自己的 watch。命中后可经 OIC 请求已授权的逻辑入口，OIS 向 RA 发出关联原事实的 `call_agent` 命令。RA 决定如何建立 Delivery、选择 Agent 和 Session。收件确认与 Run 结束分别由各自契约定义。OI 无需理解规则条件或会话语义。

### App 调用另一台主机上的 OCR

假设 Host A 的规则 OIApp 收到一张图，需要 Host B 上的 OCR。图中表示职责之间的数据流，内部步骤可以在同一进程完成。

从规则作者看，一次调用可以写作 `await oi.call("vision", "recognize", {image_ref})`。这里的 `recognize` 是 Service 发布给消费者的成员名。SDK 将请求交给本机 OIC，无需让规则作者自行建立 WS 连接、订阅回执或配对 ID。

```mermaid
sequenceDiagram
    autonumber
    participant A as Host A · 规则 OIApp
    participant CA as Host A · OIC
    participant I as OIS · OIC 接入与通道管理
    participant E as OIS 内嵌 Core
    participant S as OIS · Service 调用处理
    participant CB as Host B · OIC
    participant B as Host B · OCR OIApp
    A->>CA: 本机请求 r，调用 vision 服务的 recognize 成员
    CA->>I: 沿 A 的 WS/WSS 上报请求与来源实例
    I->>E: 核对通道绑定后发布来自 A 的调用请求
    E->>S: 交给调用处理
    S->>S: 校验授权和固定绑定，关联 r 与 call_id
    S->>E: 发布定向命令，目标为 B 的已绑定成员
    E->>I: B 的通道消费自己的命令
    I->>CB: 沿 B 的 WS/WSS 下发 invoke
    CB->>B: 在固定的本机实例上执行
    B-->>CB: 返回结果或执行错误
    CB-->>I: 沿 B 的原连接上报回执和 call_id
    I->>E: 发布带有可信连接来源的回执
    E->>S: 交给原调用，核对 call_id 和预期执行方
    S->>E: 为 A 的原调用实例生成定向回执
    E-->>I: A 的通道消费自己的回执
    I-->>CA: 沿 A 的 WS/WSS 返回
    CA-->>A: 完成本机请求 r
```

| 参与方 | 决定或保存什么 |
| --- | --- |
| 发起 App | 根据业务需要选择公开 Service 成员。部署时可以绑定 Service 标识，业务代码无需知道对端 IP、Host、通道或私有 handler |
| 来源 OIC | 从实际 worker 连接识别本机实例及所属工作区（如有），把请求交给 OIS，并保存本机请求与发起实例的关联。App 自报的身份不能覆盖宿主识别结果 |
| OIS | 将来源关联到获准的消费身份，校验 Service 和工作区边界（如有），按成员的固定 `channel / app / action` 决定目的地。为每次调用分配独立 `call_id`，记录可信发起方及预期执行连接 |
| 目标 OIC 与 App | OIC 按已发布绑定选择本机 worker，交付参数。目标 App 完成业务动作并沿原调用返回结果 |

若 OCR 也在 Host A，仍经过同一套 OIS 校验和定向派发。OIC 不做本地跨 App 搜索或绕过 Service 执行。若 A 是在处理另一条 Action 时发起调用，子调用有自己的 ID，父调用 ID 只用于关联追踪。它不会授予父调用方、Host 或管理员的权限。事件触发的调用也不要求有父调用。

## 故障与兼容边界

- **尚未派发。** 能证明未送出时可按契约明确报告不可用，或在原请求期限内等待下一持有者并再次核权。已过期且未派发的命令必须拒绝。
- **可能已派发。** 失联、取消超时或回执丢失时先核对原执行。已保存结果可以补回执。无法确认时保留 `unknown`，不能自动重做。旧 worker 不具备执行对账时，Core 的收件去重无法保证外部动作恰好一次。
- **身份隔离。** 同一 App 的不同工作区、逻辑实例和 worker 启动代次分别核实。重连后只向可验证的原请求交付结果，不靠复用本地编号完成另一调用。插件、App 和模型无需获得 Redis 凭据。
- **嵌套调用不能占住收包循环。** 发起 App 的业务处理可以等待 OCR，但 worker 或其 SDK 必须继续从 stdin 读取并分派回执，OIC 也必须继续读取 worker 和 WS。若子调用需要的串行 worker 或并发槽已被父调用占住，应明确报告繁忙或在期限内结束等待。OIS 调用处理负责关联与超时，通道管理继续收发其他消息。
- **混合版本。** 原有 `start/ready`、`invoke/result/error/cancel` 和结果格式继续适用。动态订阅、新事件帧和 App 发起的请求需要两段都支持，详见[清单与运行契约](../reference/app-events.md)。
