# OI 的部署归属与共享身份

<a id="standard"></a>
## 标准 OI 与默认 DevOps 模块

标准 Docker Compose 以同一持久化环境为身份边界。OI 发布工具和工作区，DevOps 管理应用的来源、Release、运行及安装回执。RA 等应用通过已绑定的 OI 消费身份请求 DevOps。仅客户端接入和独立工作区发行仍有自己的安装范围。

首装时准备独立数据库和私有凭据。OIS、OIC 在本机先发布 DevOps OIApp，核对实际 OIS 实例、Host、通道和允许的动作后再向 RA 提供连接。工具进程只访问同一网络命名空间的管理回环地址。管理台凭据与消费者凭据分开。OIC 实例就绪后仍要通过 Manager 的实际响应判断调用是否可用。

重启时复用既有 OIS 与 OIC 状态、数据库、工作区和授权，避免自动重新发放已撤销的凭据。已有设备通过设备接入流程连接现有 OIS，已有独立部署由管理员核对关联，不能因在同一宿主而直接绑定。

[默认 Compose](../../../compose.yaml) 使用 `loom-seed` 项目。`prepare` 在无网络的容器中初始化私有卷和独立数据库账号。数据库与 Redis 通过健康检查后，`oi` 启动 OIS 和 OIC，验证本地工作区、Code Mode 的 `execute` 和 DevOps 的全部九项操作。DevOps 与 OI 共享网络命名空间，管理台和 RA 只映射宿主回环端口。默认不映射 OIS、数据库或 Redis。未选择 RA 时预留其端口，安装成功后才会响应。

标准入口给本机 OIC 与对应 OIS 通道同时配置三项只读管理操作。启动时经受管消费身份调用 `oic.get_host`，确认目标 Host 和授权范围。再通过 `list_apps` 核对 Workspace Bundle，通过 `list_instances` 核对工作区管理器、Code Mode 和 DevOps OIApp 的注册与运行状态。目录可见但缺少所需成员，或者管理权限超出这三项时，停止交付连接。其他设备保留自己的配对结果。

只有本次安装自己的 `<OI 状态目录>/workspace` 可作为默认项目根目录。标准安装显式选择 `filesystem,shell,skills`，指定 `read_only=false` 与 `require_all_apps=true`。不修改[通用 Bundle](../../../scripts/workspace/bundle.yaml)的默认只读设置，不将外部目录改为可写。Shell 在部署账号的权限下运行，工作区是起始目录，不提供系统级隔离。因此标准部署面向可信的本机使用者。

本机项目使用本次安装的私有持久卷，已获授权的使用者共享同一目录。允许在三个必需成员之外增加可选成员。Shell 与 Skills 暂不支持[按主体分目录](workspace-directories.md#setup)。

新建的私有 `ra-connection.json` 用可选字段 `workspace_id` 记录该项目的实际标识。RA 只能在当前消费者的目录内匹配此标识，核对主机、通道和绑定修订后按需使用。该标识不授予权限，不应自动绑定到其他用户，已有连接未选择项目时继续保持原样。

首次启动和重启时按项目标识、发布修订与子实例来源调用工作区。检查三个子实例已注册、就绪，实际列举 Skills，在独立临时子目录中通过 `write_file` 创建探测文件，用 `read_file` 及 Shell 分别读回，并核对宿主目录中的内容。回收本次创建的探测文件。重启沿用首次记录的项目 ID，缺失时停止，不用其他同名项目代替。持续健康检查通过目录和已记录的项目 ID 查看发布情况，不反复写入文件或运行终端命令。

启动参数 `LOOM_SEED_INSTALL` 接收单个应用 ID 或 `软件源/条目ID`。简写 `ra` 与 `loom/ra` 相同。两个 Compose 入口共享同一安装流程，OI 默认留空，RA 默认填入 `ra`，其他业务仓库可以指定其对应的软件源条目。已就绪的基础环境与可选条目的安装结果分别记录。可选条目缺制品、依赖或授权时保留可用的管理台，用户在商店核对条件后重试。

用 DevOps 的回执和实际调用分别验收。RA 使用 `ra-connection.json` 中固定的 OIS 实例、通道和成员来源，通过 [Code Mode 委托](ois-access.md#delegation) 调用获准操作。直接验证时按 [实例调用协议](service.md#instance-publication) 使用 `instance_ref` 和 `expected_source` 调用 `inspect`，传入 `{"view":"manager"}`，核对管理器和目标环境。工具目录可见不能替代这一步。

同一 Compose 项目沿用原来的持久化卷、数据库、消费身份与工作区。重启后保留已安装的 RA。请勿删除数据卷、并行启动两个引导过程，或用一套安装的凭据配另一套安装的数据。若已部署其他 OIS 或 DevOps，先核对现有身份、软件源和操作范围，已有的独立工作区使用下文的设备接入方式，不能只靠地址相同认定可复用。

<a id="registry"></a>
## 本机 Registry 和分发通道

标准安装在本机执行器就绪后，先由 DevOps 复用或安装 Registry，再处理 `LOOM_SEED_INSTALL`。Registry 自身从随镜像提供的固定来源部署，首次安装无需访问运行中的 Registry。独立 OIS、只接入设备和自管交付不强制启动该服务。

- [OI 引导](../../../scripts/seed.py)在私有卷为本次安装建立独立的发布身份和回环 HTTPS 连接。OIC 校验本地证书和原 OIS 实例号。应用原有连接与消费凭据不变。发布身份仅可向本机 Registry 调用 `publish_package` 和 `publish_bundle`，原消费身份保留查询权限。OIS 按已授权通道提供设备发现与制品下载。
- DevOps 将发行方、目标实例、通道、制品目录和发布凭据引用固定到本地发布服务。管理台和获准使用 DevOps 的 Agent 通过同一接口预览、构建和分发。软件源中可见的包还须有受信配方和相应授权。原始发布凭据不进入 Agent、设备或构建任务。
- `registry-builder` 使用独立网络和临时构建目录，只有与 DevOps 通信的本地套接字卷。它不挂载站点、数据库或项目卷。只有预览确认的构建会生成候选。构建器暂不可用时，已运行的应用、已上架的包和已有候选继续可用。
- 升级已有标准环境时先比对原站点登记、挂载来源、实例归属及版本回执。保留原 Registry 源码快照、已安装制品、索引和工作区。仅为匹配的旧只读实例补入发行方和允许的制品来源，保留变更前配置。已有管理适配器仅在确认是本安装所有且导出兼容时更新。中断后按迁移回执继续。遇到自管交付、未知绑定、修改过的来源或丢失的密钥时不得改写或重新签发。

验收须分别核对构建记录、[Registry 发布回执](packages.md#registry-delivery)、有权通道实际读回的包和设备上原先安装的版本。发布流程不向已有设备下发包。

<a id="delivery"></a>
## 本机管理员提供的交付目录

可选配置 `LOOM_DELIVERY` 指向本机管理员审核过的绝对目录。Compose 将它只读挂载至 `/opt/loom-delivery`。如需具名卷，可在 Compose 覆盖文件中将默认的 `delivery` 卷指向已有外部卷。未配置时默认为空卷，无额外授权。首次启动前确定交付内容，复用时须提供同一目录及同一版本。控制台和 Agent 只使用已登记的应用与操作，无权上传适配器或改写路径。

`packages.json` 以应用标识为键，每项提供源码包目录、部署清单、受信的本地可执行适配器及输入名称。以下示例中的文件须由发行方实际提供，DevOps 在启动时按普通应用核对清单并登记版本。

```json
{
  "example": {
    "path": "packages/example",
    "manifest": "deployment.yaml",
    "argv": ["bin/example-adapter", "example"],
    "inputs": []
  }
}
```

标准环境也可在启动后订阅带有本机配方的软件源。管理者确认可信仓库与固定版本后，Agent 从同一软件源发起安装预览。DevOps 按需准备并核对构建输入、运行驱动和共享依赖，确认安装才登记新的本机位置。无需重建种子，也无需挂载交付目录。停用源不改变部署数据与消费身份。

在官方软件源之外，本机交付包会出现在只读的「本机交付包」来源。上例可用 `LOOM_SEED_INSTALL=delivery/example` 选择。标准环境仍默认完整安装。其余同一来源的包由 DevOps 在首次安装时根据部署清单递归查找，已有服务优先复用，只有依赖缺失且有唯一可交付的提供方时才一并安装。缺包、候选不唯一或循环依赖时保留管理台并报告缺口。附带的可选包不会因为出现在目录中就自动启动。

`path` 和 `argv[0]` 相对交付根目录，`manifest` 相对应用包。适配器须在 Linux 容器内可执行，遵循 DevOps 的本机适配器约定。只接收普通名称参数。跨目录路径、符号链接、外部命令和覆盖基础应用均会失败。适配器以容器内账号运行，操作者需要像审核本机安装脚本一样审核其内容。

可选 `extra.json` 指定 OIC 的 `app_config` 及 OIS 的 `grants`。授权必须列出实际操作，使用当前种子的 `OI_ACCESS` 消费身份。例如 `{"app_config":{},"grants":[{"app":"example","actions":["read_status"]}]}`。授权本身不会安装应用。工作区、Code Mode 和 DevOps 的默认绑定由引导过程管理。

[生成工具](../../../scripts/render-seed.py) 供维护者使用。两个入口使用同一组固定源码提交、依赖锁、构建路径和镜像标签。首次发布前仅收录明确列出的跨仓改动，在相邻开发仓库运行 `python scripts/render-seed.py --check` 检查一致性。远端正式发布后更新源码提交并重新生成。单仓用户无需预先准备其他仓库。

## 本机原生验证

[原生启动入口](../../../scripts/seed.py)同样使用固定的 OIS 和 OIC 身份。先在隔离目录准备平台匹配的 `ois`、`oic`、`workspace-bundle` 及 `code-mode`。Code Mode 按[应用构建说明](../../../apps/code-mode/README.md)提供可执行文件和清单。Windows 版文件名含 `.exe`。验证目录须独立于已有设备。

[原生回归测试](../../../tests/test_seed.py)使用 `LOOM_SEED_TEST_BUNDLE` 指向上述目录，`LOOM_SEED_TEST_REDIS` 指向可独立启动的 Redis 可执行文件，`LOOM_SEED_TEST_APP` 指向 DevOps OIApp 的 `app.yaml`，默认读取相邻的 `loom-devops-use/app/app.yaml`。运行 `python -m unittest -v tests.test_seed`。测试启动独立 Redis、OIS、OIC 与实际工作区，检查只读主机管理、工作区文件读写、Shell 和 Skills、Lua 执行、OIApp 向隔离回环端点转发认证请求、重启复用及凭据撤销。发布验收还需要对实际 Manager 和 RA 分别调用。

## 其他安装方式

[OIS](../../../deploy/ois/deployment.yaml)、[OIC](../../../deploy/oic/deployment.yaml) 和 [Redis](../../../deploy/redis/deployment.yaml) 引用[独立安装组合](../../../scripts/standalone/compose.yaml)中的各自服务。prepare 是首次初始化，不能接管已有设备。交付前须提供平台二进制和 Workspace Bundle。Compose 的独立模式保留原有数据配置，接入 Loom 组合时还要核实 OIS 的 PG 配置已生效，默认本地数据库不满足共享部署。

`loom.events/store` 绑定 PostgreSQL 集群，OIS 单独分库。同一逻辑 OIS 的副本共用该库和稳定的 realm/endpoint。`loom.events/bus` 绑定同一套事件基础设施，配对通信使用另行授权的方向流。`loom.oi/server` 由消费者引用。OIS 提供这一能力，无需依赖自身。OIC、Registry 和宿主上的应用须核对同一 OIS 的身份。裸地址、同名设备和能力名均不足以继承授权。已有 OIS 由其他仓库提供时，核对并沿用已确认的部署。

[Registry](../../../deploy/registry/deployment.yaml) 由已配对的 OIC 托管，须有对应平台的运行制品、索引目录和分别核准的读写身份。更新服务时不重装设备端包。Code Mode、File Store、Filesystem、Shell、Skills 和 [Workspace Bundle](../../../deploy/workspace/deployment.yaml) 保留各自独立的离线交付入口。包构建按 [DevOps 交付](../../devops.md)进行。工作区内受委托的进程不作为新部署。

验收时从同一提交选两个部署目标，单独回滚 Registry。核对 OIS 身份、OIC 连接、已安装包版本和工作区文件不变。已有设备指向另一套 OIS 时先报告差异，不自动重新配对。

## 本机执行器与运行隔离

标准 Compose 使用当前站点的单写执行器。管理器登记本机执行器和已核准来源的构建、运行能力，其他设备保持原配对。启动后可以从应用商店选择目标，系统根据固定源码、可用授权、清单与本机能力确定安装范围。公开来源可匿名读取。私有来源需要站点的 GitHub App 或授权的 github-use 读取连接。授权后重启本机 DevOps 以重新获取缺失来源。安装时无需提供本机工作区。

沙盒服务只挂载专用通信卷和独立项目卷，关闭网络，根文件系统只读。工作区、管理台数据库凭据、模型密钥和宿主 Docker 套接字均不进入沙盒。实验室通道有独立的 OIS 授权。业务的 OIC、分库和服务数据由原站点持久化，重启时按部署、制品与绑定记录复核。
