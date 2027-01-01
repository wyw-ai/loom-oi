# OIApp 分发、Bundle 与包管理

## 应用商店与设备安装

[loom-app-center](https://github.com/wyw-ai/loom-app-center) 中的软件源提供可选项，Registry 提供 OIApp 和 Bundle 制品。套件描述一起安装的应用或工具包。Bundle 保留自身版本、成员锁定与设备安装回执。

由 DevOps 按环境和节点选择获准的适配器。涉及 OIApp 时仍按既有流程校验目标 OIC、来源、平台、版本和本机委托，安装后回读运行状态与实例发布结果。仅连接 OIS、目录中可见或成功下载均不能证明能力已就绪。

验收覆盖 Windows 构建机新增 build-use、已有实例复用及未授权时阻塞。确认同步和移除软件源后，已安装的应用、设备委托和既有连接保持原状。

**目标变更，待实现。** 按[实例发布契约](service.md#instance-publication)，启动并登记实例后自动发布。安装计划展示实际成员、来源、作用范围与权限差额。只装包不启动、只配对不授权，管理权和使用权分开。目标移除 `service` 声明、安装参数与托管申请，Registry 发现改用受信只读实例及获准查询操作，不通过 Service ID 选源。

**现行实现。** 以下安装参数和命令按当前版本核对。[设备管理接口](../../../internal/oic/management.go) · [安装器](../../../internal/oic/install.go) · [CLI](cli.md) · [目标时序](../architecture/system.md#distribution) · [新版联验](../goals/packages.md)

<a id="mixed-install"></a>
### 混合安装中的本机 OIApp

[标准环境](application-deployment.md#standard)中的本机执行器使用站点登记的 OIC 程序和配置文件。DevOps 负责解析容器和应用之间的依赖。OIC 只接收已选定的来源、安装参数和实例配置，按普通 App 或 Bundle 处理。商店套件无需转换成 OIC Bundle。标准消费身份仍然只有三项只读设备管理操作。

1. 核对 OIS 实例、Host 和通道。用 `oic inspect <包名>` 和 `oic app inspect <实例>` 查已有安装，核对包来源、版本、摘要、实例归属和修订。已停用或由其他主体管理的实例须先核实使用意图。
2. 通过[本机 CLI](cli.md#包分发与实例)预览。普通 App 使用 `install <source> --run --name <实例> --input - --dry-run`，标准输入为实例配置对象。OIC 启动时以实例字段覆盖宿主 `app_config.<包名>` 中的同名字段。Bundle 去掉 `--run` 和 `--name`，改传清单声明的输入。预览可能包含本机路径和配置，向商店只返回经核对的安装范围和标识，敏感设置使用引用。
3. 确认后由 OIC 安装并管理 worker。本机 CLI 可以通过 `--sha256` 和 `--plan-id` 分别核对制品与安装计划。核对安装回执，再用 `app inspect` 比对包和实例修订。普通实例还可按[指定连接检查发布](cli.md#local-publication)，核对 `instance_id` 指向预期的 OIS，`host`、`channel`、`instance_ref` 匹配，且 `connected`、`ready`、`registered` 为真。需要消费时再检查 `published` 及实际消费者的目录和获准调用。重复提交已完成的计划不会重新启动已停实例。

本机安装不发放消费授权。[受邀设备管理接口](#device-operator)的 `grant` 只适用于受托的设备安装流程。对其他连接按原有实例成员策略检查权限。

<a id="device-join"></a>
## 受托设备邀请

独立部署默认不配置 `device_invites`。显式启用时，`issuer_env` 指向专用签发凭据，`consumer_env` 指向预先指定的消费凭据，`managed_app` 与 `capability` 限定可发布的管理实例与可消费的聚合服务。签发者不能自选消费凭据、管理 Action 或通配范围。

`POST /api/v1/host/invitations` 使用签发凭据，正文只接受 `subject` 这一不透明标记。返回实例、Host、配对标识、短期兑换信息和到期时间。安装方补充设备可访问的 `url`。本机确认后走标准 Host 兑换与通道，发布首个符合限定的聚合服务时绑定来源与成员。目录中的 `metadata.enrollment_subject` 由 OIS 标注，App 自报无效。管理服务和将来新增的工作区不自动分享。

在 OIS 根配置中可选加入以下策略。两个环境变量分别保存独立签发凭据与既有消费凭据。仅向受托签发方提供前者。关闭此功能时，标准配对、Bundle 安装、发布和消费仍可单独使用。

```yaml
device_invites:
  issuer_env: OI_JOIN
  consumer_env: OI_ACCESS
  managed_app: workspace-manager
  capability: loom.workspace.v1
```

发布者可从 OI 仓库根目录构建供 Windows x64 设备使用的独立客户端包。

```sh
python scripts/build-workspace.py --os windows --arch amd64 --device-archive --out oic-windows-amd64.zip
```

接入包也可引用设备自动发现的 Registry。此时 ZIP 只携带客户端和安装清单，设备不需要预先填写 Registry 地址。

```sh
python scripts/build-workspace.py --os windows --arch amd64 --device-archive --registry-publisher polaris-b --offer-code-mode --out oic-windows-amd64.zip
```

安装清单只指定发布者和是否提供 Code Mode 选项。接入时必须匹配邀请中的站点与实例身份。安装器选择该发布者适配本机的最新非弃用版本，锁定摘要再安装，记录来源供后续 `oic upgrade bundle:workspace --version latest --restart` 和 `oic upgrade code-mode --version latest --restart` 使用。Code Mode 默认不勾选，选择后仅在本机启动。工作区的读写、Shell 和 Skills 独立确认。升级增加固定设置时需在设备上先预览，按 CLI 文档明确授权。如受邀设备的服务绑定修订发生变化，管理员需复核工作区的授权范围。

接入包不包含邀请和服务器配置。同一制品可供多台设备使用，每台设备单独申请邀请、确认目录并生成自己的身份。命令见 [OIC 接入](cli.md)。

<a id="device-operator"></a>
### 受邀设备的管理接口

只有启用了设备邀请的站点提供该入口。使用签发方专用凭据和 `Loom-Expected-Instance` 请求头。消费凭据、工作区执行授权和普通 Agent 不能管理设备。每次检查邀请绑定、Host 身份和当前通道，跨副本通过 Core 路由到持有连接的 OIS，持有方再次验证权限。设备须通过安全通道且已[在本机授权](cli.md#app-management)。内置管理 App 不对受邀通道发布为普通 Service。

| 请求 | 正文与结果 |
| --- | --- |
| `POST /api/v1/host/devices` | 仅传 `subject`。列出该受托对象的设备、在线状态、平台、架构、管理状态和获准操作。离线时仍能识别设备。 |
| `POST /api/v1/host/devices/{channel}/actions/{action}` | 传 `subject` 和 `arguments`。目标固定为该通道的内置 `oic`。返回站点身份、调用 ID 和操作结果。 |

管理范围只包含 `get_host`、`list_apps`、`list_instances`、`list_registries`、`search_packages`、`plan_install`、`install_app`、`upgrade_app`、`uninstall_app`、`start_instance`、`stop_instance`、`remove_instance`。可为已委托安装设置更新策略，不能写入新来源、任意 Service 声明或改变设备管理授权范围。目录按[当前连接的来源规则](#device-bootstrap)及设备平台与架构搜索，`publisher_allowed` 由设备核对。安装来源写作 `app/发布者/包名` 或 `bundle/发布者/包名`。提交时复查计划、来源和权限。

只允许管理该连接安装的包，或本机按名称委托的同源同发布者包。升级绑定原来源和核对过的摘要。成员变化或扩大委托须转回本机评审。启动和停止不移除实例。管理实例停止后，`list_instances` 返回受管的直接子实例 `owned_instances` 及其 `cleanup_revision`。确认移除时须提交当前修订，执行前再次检查归属、运行状态和嵌套依赖。移除只删除已确认范围内的实例记录，保留文件。其他引用仍会阻止卸载。卸载 Bundle 后以 `retained_packages` 列出保留的包。

<a id="device-updates"></a>
### 设备更新与 Agent 代管

OIC 按安装记录管理独立 App 和 `bundle:<id>`。同一 Bundle 的成员随组合更新。列表不把成员、未托管的本地目录或直接下载的 URL 当作独立订阅。普通消费方不能通过这组设备请求安装软件。可代管的对象沿用原连接、发布者和设备委托。更换来源、删除后重装均不继承原安装的自动更新授权。

| 操作 | 请求与结果 |
| --- | --- |
| 查看 | `list_apps {}` 只读快照。可管理项的 `update` 显示 `policy`、`status`，以及可用时的 `checked_at`（UTC RFC3339）、`latest`、`previous` 和 `reason`。两个版本字段仅返回 `version` 和 `sha256`，不传递目录、凭据、下载链接或原配置 |
| 立即检查 | `list_apps {"check_updates":true,"name":"bundle:tools"}`。省略名称时检查已授权的全部安装。按原 Registry 身份、类型、发布者、名称、OS 及架构分页检索未废弃的三段数字版本，按数值比较。检查不下载制品、不改变安装 |
| 改策略 | `upgrade_app {"name":"bundle:tools","policy":"notify"}`。仅限设备管理员或本机，不能混入版本、摘要或重启等参数。`manual` 仅手动检查。`notify` 自动检查，等待手动确认。`idle` 明确授权空闲时自动应用。既有记录缺省为 `notify`，不产生新授权 |
| 预览与执行 | `upgrade_app` 传 `name`、目标 `version`、`sha256` 和 `dry_run:true`，核对 `instances`、`requires_stop` 和 `busy`。忙时等待后重新预览。提交相同目标和摘要，去掉 `dry_run`，需要停启时传 `restart:true`。管理台与 Agent 都必须回读安装版本、实例就绪和实际发布状态，结果不明先查询 |
| 回退 | 用 `previous` 的版本与摘要走同一预览、确认、提交和核验流程。设备保留同源上一次的制品树，仍须通过原 Registry 和当前委托重新核验。回退后 `previous` 可能高于当前版本，此时属于可再次升级的目标。恢复软件不会回退业务数据、目录或消费授权 |

已有设备保留原安装、目录和管理委托，更新 OIC 后由首次检查建立记录。此前版本没有可验证回执时不推测 `previous`。仅更新 OIS 时，旧设备仍可按原协议查询和显式升退。仅更新 OIC 时，本机可设策略，远端可用空参数 `list_apps` 读取缓存。远端即时检查和写策略需要 OIS、OIC 都支持对应字段。旧端会拒绝未知参数，调用方不得删掉 `policy` 重试。

首次自动检查在启动约 30 秒后，随后每分钟扫描到期项。正常间隔 30 分钟，来源不可达时隔 5 分钟复查。`unchecked` 尚未检查，`current` 表示版本和摘要都一致，`available` 表示发现更高版本，`blocked` 包括同版摘要变化、已安装版本更高、版本不可比较或缺少原委托。`unavailable` 表示无法确认来源或候选。`failed` 表示该摘要的自动换版未成功，等待人工复核或新制品。

空闲更新重新检查原授权、成员与导出范围，不接管副本池。受影响实例和管理器的子实例最近一分钟有调用，或仍有在途请求、事件、执行租约、子进程时延后。提交前在分发锁内复查占用，新到的请求不会被当作已完成。替换前校验旧制品，保留已安装实例、启动意图与用户设置，启动失败尝试恢复原进程。回滚和失败阻止相同摘要的自动重试，手动操作仍须重新确认。其他版本可继续按原策略检查。缓存清理保留当前安装、上一个制品及有效预览，卸载后释放不再被引用的缓存。

空闲更新严格核对成员名称集、Actions、导出以及能力契约，工作区契约的纯版本字段除外。受托升级和回退不使用已废弃或已下架的制品。设备离线、来源不可达时不能用本机缓存跳过来源核验。切换前启动新实例使用待验证的安装信息，启动通过后才将安装、回执和上一版本一起写盘。关机中断可从磁盘上最后一次提交恢复。

管理器的握手早于子实例的恢复。原先就绪的托管子实例由管理器自行恢复，OIC 在释放生命周期锁后最多等 10 秒核对相同子实例和原聚合发布。`recovery.status=ready` 表示核对通过，`verified_children` 为已核对数。`pending` 表示仍有项目未确认，需要回读 `list_instances` 的 `owned_instances` 与子项就绪情况，再验证业务入口。未确认时不自动重启或删除子项。自动更新等待超时记为 `recovery_pending`。

本机可运行 `go test ./internal/oic ./internal/procgroup -run 'Test(AppManagementLifecycle|Upgrade|PolicyAndSuppression|Idle|RecoveryNeeds|CloseReclaims)'`。覆盖受托连接、真实进程、忙时保护、失败恢复、回退后不重装及缓存复用。另见[本机命令](cli.md#包分发与实例)和[设备验收目标](../goals/packages.md#device-updates)。

<a id="device-bootstrap"></a>
### 未提供 Registry 时的基础源

`search_packages` 和 `plan_install` 首选当前连接自动发现的 Registry。没有该来源时，OIC 可使用本机已批准的清单快照，搜索结果含 `source: bootstrap`。已发现 Registry 但查询失败、结果为空或目标不获准时，不自动换源。不同来源独立固定，升级沿用原来源。管理调用方不能传入路径、任意 URL 或注册新源。

设备所有者使用[本机命令](cli.md#bootstrap)导入以下格式的 UTF-8 JSON。示例摘要和字节数须替换成实际值。导入器校验清单原始字节的 SHA-256、版本、发布者、重复项与字段。清单最大 1 MiB，最多 256 项，版本采用 `x.y.z` 三段数字。每项指定设备上的绝对 ZIP 路径或 HTTPS 地址，以及制品字节数和小写 SHA-256。下载不携带 OIS 凭据。检索、预览和安装回执均不向远端返回设备文件路径或宿主实例配置。

```json
{
  "version": 1,
  "publisher": "example",
  "packages": [{
    "kind": "bundle",
    "name": "ops-base",
    "entry_app": "ops",
    "capabilities": ["deployment", "部署"],
    "version": "1.0.0",
    "platform": "linux",
    "arch": "amd64",
    "url": "https://dist.example/ops-base.zip",
    "size_bytes": 1024,
    "sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  }]
}
```

`kind` 支持 `app` 和 `bundle`。`keyword` 可匹配包名、入口名或能力标签。多词查询优先完整短语，然后按命中的不同词数排序，命中数量相同时优先名称与入口。按空格、逗号等分隔，最多取 12 个不同词。拆词只用于发现，平台、发布者、类型、版本和安装摘要的验证保持不变。`capabilities` 仅供检索，最多 32 项，每项不超过 128 字节。Registry 上架的 Bundle 要参与入口发现，应在分发清单中声明 `entry_app`，且只引用该发布者的一个固定子包，名称与入口相同。入口标记不授予权限。

### 设备应用的发布和资源生命周期

- 在受邀设备的管理接口调用 `plan_install`，可以同时传 `instance` 和 `grant: true`。OIC 按获准发布者的静态 Action 契约和导出范围生成预览。OIS 把受托对象、设备、计划和授权范围绑定到返回的 `plan_id`。仅在同一范围确认安装后才允许消费。设备自己声明元数据不能替代该确认。管理接口和工作区保留各自的授权流程。
- 单入口 Bundle 的计划须指定 `source: bundle/发布者/组合名`、明确的组合版本和 ZIP 摘要，`instance` 只含 `name`，且与 `entry_app`、子包名称和清单中唯一的自启动实例 ID 相同。此路径不接受 `inputs`、实例配置或工作区委托。宿主需要的端口、调用者和授权文件引用由本机持有者在 `app_config.<入口应用名>` 预置。多成员组合仍可按原声明安装，不能通过这条路径自动授权。
- 返回的 `packages[0].registry` 包含组合的名称、类型、发布者、组合版本及 `entry_app`。`packages[0].name` 和 `version` 对应实际子包，摘要对应完整交付 ZIP。OIS 持有消费授权决定，签发方用封装后的 `plan_id` 提交 `install_app`。再次读取消费目录确认实例就绪、修订有效且获准成员可调用。已运行且尚未授权的同一安装允许重新预览并批准消费。OIC 校验原来源、实例和成员后，只向此次受托连接重新登记，不重新启动或安装。实例已停用或发生变化时停止，先核对现状。参见[受托设备真实调用测试](../../../internal/integration/device_bootstrap_test.go)、[安装与升级测试](../../../internal/oic/bootstrap_test.go)和[发布范围测试](../../../internal/ois/device_bundle_test.go)。
- OIS 在受邀站点的认证消费目录中返回 `metadata.device_app`、`enrollment_subject`、`publisher`、`package` 和 `instance`。消费方必须按受托对象隔离授权。服务关联具体 Host 和实例，停用后不可调用，重新启动恢复原范围。升级不得自行增加授权成员。移除后撤下发布。
- 消费方调用时把目录中的 `revision` 作为 `expected_revision` 传入。OIS 与 OIC 都核对修订。只停启或重连不会更改修订。更换制品、变更配置、升级已授权的 Action 或删除后重装会生成新修订。收到 `BINDING_CHANGED` 时应重新发现服务并核对授权。
- 应用在 app.yaml 的 `metadata.state_dir` 声明布尔值 `true`，或在包内 `contract/schemas.json` 的 `$defs.config.required` 声明需要 `state_dir`。显式配置优先。不接受发布端指定任意本机路径。预览不建目录，启动时按归属、包与实例隔离。Windows 创建受保护的私有 DACL，Linux 使用 0700。升级和卸载保留用户数据。
- 预览及提交均复查来源、当前权限和摘要。复用已验证的同一制品前重新核对文件树。升级预览的临时记录不构成安装授权。替换或卸载完成后仅回收没有其他安装、有效预览、共享成员或运行实例引用的制品。回滚完成前不删除旧版本。

### 升级后重新确认受邀工作区

受邀设备升级 Workspace Bundle 后，如果目录绑定修订或成员改变，原消费授权不会自动转移。管理员须先确认设备上的项目目录、只读设置和实例，随后使用已配置的 OIS 管理员身份，经 HTTPS 或服务器回环地址完成以下操作。邀请签发者、设备和消费者均不能批准。

1. 请求 `GET /api/v1/channels/{channel}/workspace-binding`，核对部署、通道、Host、原 Service、声明、项目 ID、包、目录策略及 `old_members`、`new_members`。服务端不提供本机真实目录路径。仅当 `active` 为 `false` 且 `confirmable` 为 `true` 时可以确认。
2. 向同一路径发送 `POST`，JSON 正文仅包含本次已核对结果的 `instance_ref`、`old_revision`、`new_revision` 和 `review_id`。四项必填。设备必须在线，当前登记必须与预览一致。若返回 409，请重新核对，不能自动改用新结果提交。
3. 再次请求 `GET` 核对 `active`，并用原消费身份检查服务目录。响应丢失时也应先核对当前状态。

此操作只恢复原邀请的消费身份和同一个项目。允许保留或删除已授予的成员，唯一可新增的是原工作区管理器的同名执行辅助动作 `directory_info`。不能增加子实例、重新加入已删除的写权限、改绑成员来源或开放管理动作。更改后以新修订和成员为准，回滚安装包不会自动恢复旧权限。

## 一套宿主管理能力，两个入口

| 模块 | 职责 |
| --- | --- |
| 独立 OIC | 持有本机配置、安装记录、包内容、实例、启动意图和实际运行状态。统一执行来源解析、预览、校验、安装、初始化、升级、卸载与实例管理 |
| 本机 CLI | 依本机权限调用宿主实现，可离线从完整本地包安装或修复。无需先连接 OIS 或发布管理 Service |
| 内置 `oic` 管理 App | 将同一实现按管理 Action 登记给获准的 OIS，无须安装额外包或启动独立 worker。关停远程入口不影响本机管理 |
| OIS | 按受信通道、真实来源和授权托管 Service，按成员核验访问并投递。不解析安装清单、不下载或执行安装包 |
| 可选 Registry OIApp | 由普通 OIC 托管，经 Service 发布官方或私有源的包与 Bundle 索引，记录发布者、版本、平台和产物引用 |
| [File Store](oiapps/file-store.md) | 可供发布者保存产物，向 Registry 提供可核对的引用、长度和摘要 |

**远程入口。** [设备配对](cli.md#target)时展示该机申请开放的管理成员、调用主体及限制。已有预授权覆盖或有权者确认后，OIC 以宿主内置身份登记并自动申请该机私有管理 Service。OIS 仅发布并授权核准的范围。只批准设备上线时不开放远程管理，可事后补授。其他应用不能凭同名清单取得内置身份。嵌入 [OIC SDK](ois-access.md) 不会自动暴露所在机器的管理能力。

**首次安装。** [手动脚本和自动 Compose](../architecture/system.md#deployment)都能在没有 Registry、远程管理入口或 Agent 时调用本机管理能力。启动脚本属于发行部署工具，包和 Bundle 不执行安装脚本。重启复用已确认的安装和初始化记录。

<a id="distribution"></a>

## 包从哪里来

1. **本地路径。** 提供 `app.yaml` 与完整运行文件，或包含 `bundle.yaml` 和所引用子包的交付目录。安装记录要能定位持久可用的包内容。开发时直接从源码加载仍用 `oic load`。
2. **发布地址。** 可从受信的 HTTP(S) 地址取清单和产物，或在本地检出 Git 仓库后按路径安装。Git 分支名、重定向后的地址和同名文件都不能代替确认过的内容版本。
3. **可选 Registry。** OIC 可从已连接的 OIS 自动发现获准的只读源，也可以手工添加独立的源。按源、类型、名称和版本解析。App 和 Bundle 重名、同名源或版本不唯一时，返回带来源和类型的候选，要求明确选择。保留官方源和私有源各自的身份与访问配置，不因一个源失败转向另一个同名包。

[当前安装器](../../../internal/oic/artifact.go)要求远程请求的最终来源与目标机批准的 SHA-256 匹配，含从 Registry 解析出的地址。可由本机管理员预先执行 `oic trust <source> --sha256 <digest>`。在请求中填入摘要或拥有查包权限均不能自行批准该来源。新来源须重新核实。

<a id="registry-delivery"></a>
### 发布包与重组 Bundle

[标准 OI](application-deployment.md#registry) 同时支持 DevOps 按软件源配方自主构建和 CI 交付候选。按包查询构建选项，选定仓库提交、版本和平台后通过独立的构建计划生成候选。构建记录应可核对实际制品。上架由另一个计划批准，预览应列出所有受影响的 Bundle。平台不完整、来源变化或锁定成员无法验证时，保留原推荐并提示缺项。首次上架 Bundle 需先准备全部成员。发布服务核对发布身份，设备另用读取授权，不相互借用凭据。

[Registry 工作流](../../../.github/workflows/registry.yml) 直接从 OI 提交快照打包，构建作业无发布权限。独立上传作业核对整批清单、路径、长度和摘要后，通过 GitHub OIDC 向 `LOOM_SERVER_HOST` 交付。站点只信任本仓库 main 上的 Registry 工作流，托管候选须另行批准分发。工作流在 main 推送时比对本次推送前后的完整差异。如果包输入只有[独立托管清单](../../../ci/registry_scope.py)中的应用发生变化，CI 仅构建这些应用的 Linux 和 Windows 候选。当前托管的 filesystem 由 DevOps 在批准分发后重组 Workspace Bundle。仅调整打包、上传流程时，以托管候选验证交付，不给其他应用发布新版本。涉及共享输入、其他应用、Bundle 声明、无法确定差异或手动触发时，走完整构建矩阵。版本取提交的 UTC+08 日期，末段按 `1000 + 100 × 工作流运行序号` 分配，为派生 Bundle 预留空间。

1. 发行方按平台和架构构建独立 ZIP。通过 File Store 或站点获准的制品存储提供可核验的下载地址与文件引用。包的构建记录由发行方保管，Registry 维护分发索引。使用 DevOps 时，发布预览应显示确定的候选、目标仓库与依赖变化，提交时重新核对。构建完成不等于已经上架。
2. 重组由发行方根据已发布组合的成员关系发起。只替换本次获准更新的子包，其他成员复用原版本和摘要。保留组合的输入、管理实例与委托设置，生成新的 Bundle 版本。发行方须核对归档内的成员内容和清单，不能仅改索引或在设备安装时重新解析最新子包。
3. 先用 `publish_package` 登记目标 Registry 尚缺的应用，再用 `publish_bundle` 提交新组合。每个 `manifest.packages[]` 固定 `publisher`、`name`、`version`、`sha256`。平台、架构取自组合清单。各子包可用不同版本。成员必须在同一 Registry 有匹配记录且包名唯一。缺失或不匹配时，Registry 拒绝本次组合发布。已完成的单包发布仍可查询。
4. [Registry 实现](../../../apps/registry/cmd/worker/main.go)逐项核验发布身份、下载来源、长度和摘要。源、发布者、类型、名称、版本、平台与架构共同确定记录。重交相同的清单和制品引用返回既有记录，冲突时另发新版本。多项发布分别确认，响应丢失时先按原坐标查回执。发行方还须以获准读取的身份核对可见性和可下载性。
5. [OIC 安装器](../../../internal/oic/install.go)校验实际 Bundle 归档及各子包清单，预览使用固定版本。预览中的包摘要可能是外层 Bundle 的摘要，核对子包独立 ZIP 请读取 Registry 的组合清单。上架和废弃都不改变已有实例。显式升级须检查共享成员、实例占用和原委托范围，见[升级实现](../../../internal/oic/upgrade.go)。

离线复核可运行 [OIC 测试](../../../internal/oic/distribution_test.go)。设置 `OIC_TEST_DISTRIBUTION_ARCHIVE` 为本机平台 Workspace Bundle ZIP 绝对路径，`OIC_TEST_DISTRIBUTION_SHA256` 为独立取得的 SHA-256，在仓库根目录运行 `go test ./internal/oic -run 'Test(MixedVersionBundleUpgrade|WorkspaceDistributionPreview)$' -count=1 -v`。前者验证升级时共享成员保持不变，后者只在隔离状态目录生成计划，未提供制品时跳过。将日志中的组合与成员版本同目标仓库记录核对。

跨环境推荐将发行源作为独立的只读连接。目标 Host 按已核验的源 OIS 身份、Registry Service 和凭据引用通过 HTTPS 查包，无需把本机管理入口注册到源 OIS、让业务 OIS 共享 Redis 或给消费者安装权。隔离网可选本地镜像或离线交付。源不可用只影响依赖它的查询和下载，不中断已装实例。

安装时由**目标 Host** 取得匹配的产物并核实长度和摘要。复用现行 File Store 时，上传和取件须满足同一存储域、Service 与消费身份的访问约束。仅有 `file_ref` 不足以跨身份下载。面向其他身份分发时，由发布方提供受控读取入口或限定产物和期限的下载凭证。缺少合法取件路径时，预览标明阻塞，不能把发布者凭据转交给 Agent。包体不进入模型消息或 Core 事件正文。

<a id="device-registry"></a>

### 从已连接的 OIS 发现 Registry

OIS 管理员可在根配置中用 `device_registry` 指定**一个**受凭据保护的静态只读 Service。此设置向通过 WSS 完成身份验证并登记的设备开放查包。省略时不授予这项权限。已有 OIS 使用持久目录中的 Service，修改启动配置中的 `services` 不会覆盖持久目录。以下示例假定已配置 HTTPS 监听及获准的 `store` 通道。

```yaml
device_registry: registry
services:
  registry:
    access: {require_https: true, credential_env: REGISTRY_READ}
    actions:
      - source: {channel: store, app: registry, action: search_packages}
      - source: {channel: store, app: registry, action: resolve_package}
```

来源和设备通道都需凭据。Service 至少包含以上两项，可增加下表中其余四个查询成员。成员必须来自同一通道的 `registry` 实例，名称与原 Action 一致。混入写操作、别名或事件的 Service 不参与发现。另行授权发布者。服务端保留读取凭据，登记回执只携带部署、Service 与来源绑定。OIC 使用此连接查询，每次请求都核对绑定和权限。此授权不扩展通用 Service 目录、发布、订阅或设备管理权限。

设备用 `oic registries` 检查源。自动源以连接名命名，断开后消失，重连时重新核实。远程管理只能使用本连接对应的自动源。手工源重名时优先，原默认项保持不变。短名按显式默认项、唯一手工源、无手工源时的唯一自动源依次选择。多个源无法唯一选择时请指定源。显式默认项离线时查询失败，已装实例继续运行。

当 `plan_install` 或 `upgrade_app` 显式传入 `version: latest` 时，OIC 按[版本选择规则](cli.md#包分发与实例)查询此源的全部匹配页，最多 100 页。遇到重复版本、无有效候选、游标异常或超过页数上限时终止。选中后用确切类型、发布者、包名和版本重新解析，核对摘要和废弃状态。安装计划固定解析结果，提交不会重新选择版本。

OIS 还可以在根配置加入 `registry_artifacts`，为内部产物提供按通道限制的 HTTPS 下载。将只读目录中的 ZIP 命名为 `<小写 SHA-256>.zip`。`access.json` 是从完整摘要到通道名数组的映射，`["*"]` 向所有获准设备开放，`["laptop"]` 只向指定通道开放。未列出的摘要不供发现和下载。只读目录和权限文件由部署方维护。

```yaml
registry_artifacts:
  directory: /srv/oi/releases
  origin: http://127.0.0.1:8851
```

上例要求原始产物地址精确匹配 `http://127.0.0.1:8851/<摘要>.zip`。OIS 返回其公开 HTTPS 地址下的 `/api/v1/registry/artifacts/<摘要>.zip`。设备连接地址须与该 HTTPS 地址一致。只有通过自动源解析到此同源路径的请求才附带设备通道凭据。手工输入的 URL 和第三方地址不会收到设备凭据，下载拒绝重定向。未配置 `registry_artifacts` 时保留 Registry 返回的原始地址。远程管理发起的安装仍需目标机按地址和摘要批准。

<a id="bundle"></a>

## Bundle 只描述如何安装和初始化

一个 App 可独立安装，出现在多份 Bundle 中。Bundle 没有 worker、Action、Event 或运行时身份，不向 OIS 注册。安装与升级由目标 OIC 读取清单。

| 谁使用 | 从哪里取，在哪里保存 |
| --- | --- |
| 组合的作者 | 把 `bundle.yaml` 与版本一起保存在源码仓库或发行目录。可以随包离线交付，也可以把该版本发布到 Registry |
| 本机用户、部署工具或获准的 Agent | 从目标 Host 的本地交付目录、指定地址或应用源取得清单。Agent 指定的本地路径归目标 Host 解释 |
| 目标 Host | 在项目目录之外持久保存来源、清单版本和摘要、已解析的包版本、初始化实例标识及操作结果。正式安装后持有可用的包内容，不要求原始交付目录一直存在 |
| 运行中的应用 | 持久保存项目定义及后续变更。运行时不从 Bundle 回读业务状态 |

[官方 Workspace 清单](../../../scripts/workspace/bundle.yaml)与 `apps/{workspace,filesystem,shell,skills}/` 同包交付。默认仅启用只读文件。应用列表使用 `string_list`，命令行以逗号分隔。布尔输入 `read_only` 和 `require_all_apps` 分别控制文件权限及是否等全部选中应用就绪后才首次发布。`delegation.settings` 固定子实例设置，写入权在文件应用中执行，工作区的聚合成员也按同一范围过滤。终端权限另行确认。

下例显式授予文件写入和当前账户的终端能力，并读取项目内的 Skills。直接使用 OI 时，无需安装 RA 或启用邀请签发。

```powershell
oic install ./workspace-bundle/bundle.yaml --set root=F:/Loom --set name=canfuu-windows --set apps=filesystem,shell,skills --set read_only=false
```

- 安装器读取通用字段，按清单位置解析包路径，收集并校验输入，展示实例、配置及申请范围。变量仅引用声明输入和获准的宿主信息。禁止执行自定义安装脚本。交互时只追问缺失的必要参数和确认事项。非交互模式缺参数或缺权限就返回可处理的错误。
- 上例准备四个包，只直接初始化一个 `workspace-manager`。`config` 的业务字段原样交付给 `workspace`。工作区管理 App 根据首次配置保存默认项目，向 OIC 申请三个实例，选择获准成员并申请[托管发布](service.md#managed-publication)。官方组合之外也能单独安装 `workspace`，在没有项目时提供管理入口。
- 第二个项目通过管理 Service 的 `create_workspace` 创建。即使删除原始交付目录或停用远程包管理入口，已正式安装的包仍能运行。停用或删除项目也不会因重启、重装或升级自动复活。详见[项目与实例](ra-workspaces.md)。

<a id="actions"></a>

## Registry OIApp 的 Action

下表中 `?` 表示可省略。[Registry 清单](../../../apps/registry/app.yaml)默认仅申请发布六个查询成员。`publish_package`、`publish_bundle` 和 `deprecate_package` 需单独发布和授权。搜索只返回摘要。

| Action | 参数 | 结果和作用 |
| --- | --- | --- |
| `search_packages` | `keyword, platform?, arch?, capability?` | 搜索包，列出来源、名称、版本和兼容范围。能力声明仅用于发现 |
| `get_package` | `name, version?` | 查看发布者、清单、输入、能力和所需权限 |
| `list_versions` | `name` | 列出版本、平台与废弃状态 |
| `resolve_package` | `name, version?, platform, arch` | 确定具体版本、产物引用、大小、摘要和可用取件方式 |
| `publish_package` | `manifest, artifact_ref` | 登记核验过的版本和平台产物，返回可追溯的发布记录 |
| `deprecate_package` | `name, version` | 标记指定版本废弃，保留历史身份 |
| `search_bundles` | `keyword` | 搜索可用安装组合 |
| `get_bundle` | `name, version?` | 获取清单、输入、包列表和初始化声明 |
| `publish_bundle` | `manifest, artifact_ref?` | 组合制品引用可放在清单内或顶层。子包须已在同源同平台上架 |

<a id="oic-management"></a>

## 内置 `oic` 管理 App 的 Action

管理 Service 固定目标 Host。实际开放的 Action 取已登记成员、目标机策略、发布和调用授权的交集。不同 OIS 的配对分别核准，同一台机器的安装记录只有一份。输入不能切换 Host、代填审批人或提取凭据。配置、来源、安装和实例管理可分别授权。

| Action | 参数 | 结果和作用 |
| --- | --- | --- |
| `get_host` | 无 | 核对目标 Host、平台、架构和管理能力 |
| `get_config` | `section?` | 读取可见的脱敏配置与修订 |
| `update_config` | `patch, expected_revision` | 仅按可写字段和修订更新，说明是否需重启。不能借此放宽授权、改信任源或绕过实例归属 |
| `list_apps` | `name?, check_updates?` | 列出已安装的包、版本和状态。可按名称筛选，本机和受托设备管理员可主动[检查更新](#device-updates) |
| `inspect_app` | `name` | 查看安装来源、契约、配置要求、共享引用与故障 |
| `plan_install` | `source, sha256?, version?, inputs?, instance?, service?` | `inputs` 供 Bundle 使用，`instance` 供单包或[受邀设备单入口组合](#device-bootstrap)使用。预览变更、必要输入和权限差额，返回可核对的计划，未提交不启动实例 |
| `install_app` | `plan_id` | 复核原计划，在获准范围内安装、初始化并申请发布，返回分项状态和稳定引用 |
| `upgrade_app` | `name, source?, version?, sha256?, dry_run?, restart?` 或 `name, policy` | `dry_run=true` 时可在原实例运行中[预览升级](cli.md#包分发与实例)，返回版本、摘要、宿主校验结果和需停止的实例。一般调用须先停止受影响的实例。本机或明确获准的设备管理员可用 `restart=true` 请求停机、升级和恢复运行。管理员须指定已核对的摘要。更新策略须单独设置 |
| `uninstall_app` | `name` | 核对共享引用，仅卸载不再使用的内容 |
| `list_instances` | `package?` | 查看获准实例、管理主体、修订、就绪和登记状态 |
| `create_instance` | `package, name, config?` | 从已安装包创建独立实例，返回稳定身份 |
| `update_instance` | `instance_id, patch, expected_revision` | 校验归属及配置修订，报告变更和重启要求 |
| `start_instance` | `instance_id` | 启动已有实例，核对实际就绪、登记和发布状态 |
| `stop_instance` | `instance_id` | 停止实例，保留定义并报告登记失效 |
| `remove_instance` | `instance_id, cleanup_revision?` | 核对引用、移除已停止的实例，保留业务文件。设备管理员同时移除关联的直接子实例时须提交清单修订 |
| `list_registries` | 无 | 列出可见源、默认项和可用状态，空列表有效 |
| `add_registry` | `name, endpoint, credential_ref?` | 按源管理授权核实并配置源，凭据由宿主解析 |
| `remove_registry` | `name` | 解除源配置，保留已安装包及历史来源 |
| `search_packages` | `keyword, registry?, limit?, cursor?` | 在已配置的源搜索 App 与 Bundle。未配源时提示可选来源，本地或可信 URL 安装无须此步 |

## 谁确认，怎样重试

- **预览和提交。** 计划绑定目标 Host、可信来源、解析后的版本与摘要、输入、实例和授权范围。CLI 和远程入口都核对原计划。已有授权覆盖全部变更时可以直接提交，发生变化时返回差异，不能拿旧的确认执行新内容。请求关联和批准凭据由受信上下文携带。
- **安装和发布。** 只要求安装包时不自动启动。要求装好即用时，把创建或复用实例、启动、[私有托管发布](service.md#managed-publication)和指定主体可调用的成员纳入同一计划。`install_app(plan_id)` 按批准计划在宿主内按需执行 `create_instance`、`start_instance` 并代申请发布，调用方不必重复发起这些步骤。授权足够就自动办理，否则有权者可一次确认列出的差额。各方仍按实际身份和范围逐项核验，不能借安装权读取任意路径、改信任源、接管其他管理者的实例或给自己授权。
- **状态核对。** 安装、启动、登记、发布和调用授权分别记录结果。发布或授权待批时返回已完成项、待办和原因。补齐后从原记录继续，不重复安装或启动。实际登记、来源或所需范围偏离计划时暂停对应步骤，返回差异。
- **恢复和升级。** 按逻辑请求核对原进度，记录已确认的包与初始化实例。相同内容重复提交复用已完成项。同键异参拒绝，执行结果未知先查原记录。新版本先验证，再替换可用内容。升级不覆盖用户改过的业务配置。部分失败只清理本次新建且确认未被使用的内容。
- **移除。** 先说明仍在引用的实例和其他 Bundle。共享包保留，不能连带移除项目数据、用户创建的实例或其他发布者的 Service。停用某个源不等同于停止从该源安装的应用。

<a id="browser"></a>

## 现行联验示例 · Agent 在 Windows 安装 Browser

以下步骤只用于复查当前版本。目标按[新版安装验收](../goals/packages.md#windows)执行。

1. `canfuu-windows` 初始没有外部应用、工作区或 Registry。RA 已有获准的 Code Mode 执行器和该机的内置 `oic` 管理 Service。RA 在已选工具中用 `search_tools` 查找管理成员，经获准的 `code_exec` 用 `oic_get_host`、`oic_list_apps`、`oic_list_instances` 调用对应管理 Action，核对平台、安装和实例状态。直接用受信 HTTPS 来源和已确认的产物摘要调用 `plan_install`。验收使用带 Chromium 的 Windows [Browser 发行包](oiapps/browser.md)，在[现有清单](../../../apps/browser/app.yaml)基础上增加[可选 Service 声明](service.md#service-declaration)。目标机为 `app_config.browser.state_dir` 提供获准、已创建且服务账户可读写的专用绝对目录。
2. 计划包括安装、启动一个 Browser 实例、申请私有 Service 和仅向指定调用身份开放 `create_session`、`open_tab`。RA 在同次确认中列出当前 Agent 和 Session 的接入范围与别名 `browser`。预授权覆盖或有权者一次合并确认后执行 `install_app(plan_id)`。OIC 核实就绪并代申请，OIS 核准发布与访问，RA 更新该 Agent 的获准范围并只选入发起 Session，保留默认选择及其他 Session。无需手建 Service，不放开其他 Browser 成员。
3. RA 调用内置 `refresh_context({"scopes":["tools"]})` 后，在同一 Run 的下一次 ModelCall 用 `search_tools` 查到 `browser_create_session`、`browser_open_tab`。若有多个 Browser，按[目标规则](ra-workspaces.md#ra-selection)为两次调用指定同一个 `target`。经 Code Mode 调用前者取得临时浏览器的 `session_id`，交给后者并传 `url=https://github.com/`。核对实际目标 Host、实例、标签、最终 URL 和导航结果。浏览器会话与 RA Session 各自独立。未授权、刷新失败或结果未知均不能报告已打开。[Windows 联验](../goals/packages.md#windows)

<a id="registry-receipts"></a>
## 发布回执与推荐

Registry 接受同一坐标的同一发布内容重复提交，拒绝覆盖。单项发布回执包含 source、kind、publisher、name、version、platform、arch、sha256、size_bytes 和 deprecated。消费端按精确坐标取件，验证制品摘要和大小。组合发布还要逐项核验本平台已发布的成员及其锁定摘要。

DevOps 负责按目标记录推荐与分发操作，只在整批目标回执可核实时切换推荐。撤回推荐保留原版本及已有消费者的读取路径，禁止借此调用停用、删除和设备安装。Registry 仍独立提供按坐标查询的不可变版本，版本号最大不代表发行方当前推荐。见[分发与设备运行的边界](../architecture/system.md#registry-delivery)。
