# OIS、OIC 和 Registry 主服务的版本与来源

[更新目标](../goals/packages.md#server-update) · [CI 工作流](../../../.github/workflows/server-build.yml) · [OIS 和 OIC 构建](../../../ci/build.py) · [Registry 主服务构建](../../../ci/build_registry.py)

<a id="ois-official"></a>
## 官方 OIS 的两种来源

先将 `wyw-ai/loom-oi` 的目标引用解析为完整提交，再按该版本核定 `wyw-ai/loom-core` 的完整提交。一次构建或取件始终使用这两个提交，即使分支前移也不跟随。GitHub 的[仓库读取授权](app-runtime.md#github-use)、DevOps 的构建权限和部署批准分别核验。

- **DevOps 直接编译。** 取件阶段准备两份固定源码、工具链和所需模块。构建阶段使用受信的离线配方，按同级目录放置两个仓库，关闭 Go 工作区与 CGO，以只读模块方式编译 `./cmd/ois`，写入 `main.buildCommit` 和 `main.coreCommit`。构建环境不接收 GitHub 或站点凭据。缺少已核定输入时中止。此路径无需等待 GitHub Actions。
- **使用 Actions 发布件。** 按同一本仓提交读取 `loom-ci-<完整提交>` Release 的 `ois`、`source.json` 和 `SHA256SUMS`。核对发布目标、来源记录中的仓库、提交、Core 提交、平台、制品名及字节数，并计算文件摘要与记录核对。缺件或校验不符时停止，不能改取最新版本。同一 Release 中按制品名区分服务端与客户端。

两条路径都要用 `ois version --json` 核对二进制内嵌的两项提交，记录实际制品的摘要和构建来源。保留候选后，按[更新目标](../goals/packages.md#server-update)独立预览和批准。Registry 主服务另行构建和签收。

<a id="oic-official"></a>
## 单独获取 OIC

在同一 `loom-ci-<完整提交>` 下，OIC 对应 `oic`、`oic-source.json`、`oic-SHA256SUMS`。按独立记录核对 `artifact=oic`、本仓与 Core 提交、平台、大小和摘要。用 `oic --json version` 离线核对 `commit` 和 `loom-core`。任一项不符或缺失即停止，不尝试用同一提交的 OIS 文件补齐。

OIC 按主机独立发布，CI 不向设备推送。保留原版本、通道身份、本地状态、已安装包和工作区。单写通道先确认可排空再切换，检查当前连接、已注册实例和发布范围后方可结束。若无法按要求中断重连或回退，则只准备候选。设备上的 App 和 Bundle 仍按各自的更新策略处理。

## 仓内 CI 构建与追溯

服务程序和站点配置分开交付。在隔离目录将本仓与 `wyw-ai/loom-core` 平级检出，均使用干净的 Git 工作树。OIS 和 OIC 使用的 Core 提交固定在构建程序和工作流中，升级依赖时同步更新两个位置。CI 使用 Python 3.12、PyYAML 6.0.3 和 Go 1.26.3。关闭 CGO 和 Go 工作区，按只读模块方式构建。

```sh
cd loom-oi
python3 -B ci/build.py --out ../dist
python3 -B ci/build.py --artifact oic --out ../client
python3 -B -m ci.build_registry --out ../registry
(cd ../dist && sha256sum -c SHA256SUMS && ./ois version --json)
(cd ../client && sha256sum -c SHA256SUMS && ./oic --json version)
(cd ../registry && sha256sum -c SHA256SUMS && unzip -t registry-server.zip)
```

输出目录须不存在，构建时不需站点权限。每个目录独立提供 `SHA256SUMS` 和 `source.json`。schema 为 1，repository 为完整 HTTPS GitHub 地址，commit 是当前提交的完整 SHA，artifact、sha256、size 和 platform 描述文件名、字节摘要、字节数与 linux/amd64 平台。

| 制品 | 内容和核验 |
| --- | --- |
| `ois` | 独立二进制，dependencies 记录固定的 loom-core 提交。用 `ois version --json` 离线核对两个内嵌提交 |
| `oic` | 独立二进制，使用与 OIS 相同的 Core 提交及独立的摘要，见[客户端取件](#oic-official) |
| `registry-server.zip` | 仅含 `app.yaml` 和可执行的 `runtime/oiapp-registry`，版本为 `ci-<完整提交>`。dependencies 的 data-contract 记录索引读写代码的最近提交。构建校验清单和平台，再用隔离的 OIC 测试实际服务包 |

Registry 使用完整 Git 历史。构建从触发提交运行 `git log -1 --format=%H <完整提交> -- apps/registry/cmd/worker`，将结果写入 `source.json` 的 `dependencies.data-contract`。该目录包含[发布字段和本机文件](../../../apps/registry/cmd/worker/main.go)、[共享索引](../../../apps/registry/cmd/worker/postgres.go)和[迁移程序](../../../apps/registry/cmd/worker/migration.go)。浅克隆或无法取得完整提交时拒绝构建。若以后把存储实现拆到其他位置，须同步调整历史查询和测试。

站点将签收的代码依据和已审核版本比较。只改打包和导出清单时保持原有依据，修改读写实现后需重新评估旧索引、迁移和回滚。历史提交只能追溯读写代码，不能单独证明任意两个版本的数据兼容性。

Registry 主服务复用[普通包的构建程序](../../../ci/registry_pack.py)。服务端 `app.yaml` 展开所有共享结构，用固定键序的 UTF-8 JSON 编码，避免 YAML 锚点或引用导致严格导入器拒收。服务清单仅额外导出已定义的 `deprecate_package`。工作进程仍校验调用身份和发布者归属。站点自己的索引、状态目录、凭据和发布者授权均不进入制品。普通设备包继续使用[原清单](../../../apps/registry/app.yaml)。

<a id="registry-storage"></a>
## Registry 持久化与多副本

[OIC 管理的副本](service.md#replicas)共用一个实例身份、一份授权和同一份服务配置。每个进程在就绪前连接数据库并检查索引。应用的制品仍由已批准的文件源保管，Registry 保存清单、摘要、文件引用和弃用状态。设备发现和解析仍走现有 OIS 通道，无需更换设备上的应用。

保留原有 `source`、`artifact_origins`、`publishers`。在实例配置中选择一种存储方式。

| 运行方式 | 配置与约束 |
| --- | --- |
| 单机文件 | `state_dir` 为专用绝对路径。只供一个普通进程使用。托管副本收到 `LOOM_OIC_REPLICA_ID` 后拒绝此模式 |
| 共享索引 | `postgres_dsn_file` 为受限的绝对文件路径，保存 Registry 专用库的 PostgreSQL 连接串。各副本读取相同配置，服务账户可创建和使用库内的 `loom_registry` schema。数据库不可达时停止就绪或返回错误，不改用本机文件 |

### 发布一致性

来源内以种类、名称、发布者、版本、平台和架构组成不可变版本键。查询直接读取已提交数据，游标按版本键的 C 排序规则跨副本使用。不同页之间发生的新写入不提供跨页快照保证。

制品下载和摘要核验在事务外完成。短事务锁定来源行，重查版本键和 Bundle 所有成员的发布者、版本、平台、架构及摘要，再提交发布或弃用。相同版本和内容重试会返回既有记录，保留弃用状态。内容不同返回 `RELEASE_CONFLICT`。已弃用成员可供历史 Bundle 查询，禁止新 Bundle 引入。写入进程中断后先查询该精确版本，结果未确认时只允许用相同内容重试。

### 从文件索引切换

1. 暂停旧来源的发布和弃用，等待在途写入完成。保留旧服务、配置和 `releases.json` 备份，记录备份摘要。旧目录在切换前仍可供原实例查询。
2. 在站点使用受核准的 Registry 服务包执行迁移。下面的 `SOURCE` 应取现有来源名，`INDEX` 和 `DSN_FILE` 均指向绝对路径。

   ```sh
   runtime/oiapp-registry migrate --source "$SOURCE" --index "$INDEX" --postgres-dsn-file "$DSN_FILE"
   ```

3. 迁移仅接受空目标。程序检查重复键、字段、制品引用和历史 Bundle 固定成员，保留历史弃用状态。导入、逐项回读和登记原文件 SHA-256 在同一事务完成。核对输出的 `source`、`releases`、`sha256`。重复同一份文件返回 `already_imported`，不会覆盖新数据。原文件保持不变，程序不会下载制品、复制凭据或扩大授权。
4. 将存储配置从 `state_dir` 切到 `postgres_dsn_file`，核对实例、原来源、查询、下载和权限后再恢复写入。首次迁移期间不允许双写。恢复写入前可切回冻结的原索引。产生新写入后，程序回滚须选择能读取当前 PostgreSQL 数据的版本，避免用旧文件覆盖新发布。

CI 用[三进程测试](../../../ci/test_registry_replicas.py)在临时 PostgreSQL 上启动归档内的实际 worker，覆盖失败回退、重复迁移、重复与冲突发布、并发读写、进程中断、替换和跨副本翻页。这项测试直接调用 worker 协议。OIC 流量切换、整台机器故障和数据库可用性需要分别验收。

## 自动交付

推送到 main 或手动触发产生三个 Actions 制品，分别为 `server-linux-amd64-<完整提交>`、`client-linux-amd64-<完整提交>` 和 `registry-server-linux-amd64-<完整提交>`。仅 main 将 OIS、OIC 和各自的元数据额外发布到 `loom-ci-<完整提交>` GitHub Release。发布时为 OIC 的两份元数据文件加 `oic-` 前缀。重复发布须逐文件核对已有内容一致。

仓库变量 `LOOM_SERVER_DELIVERY` 为 true 且 `LOOM_SERVER_HOST` 已配置时，仅 main 可通过两个独立作业向 DevOps 交付候选。推送的末次提交消息含 `[artifacts-only]` 时跳过这一步，仍发布上述 GitHub 制品和 OIS、OIC 所在的 Release。各交付作业用 GitHub OIDC 短时身份提交自己的文件、摘要和来源。站点分别核对仓库、工作流、主干、提交、制品名与摘要。即使运行号和重试号相同，两份回执也须独立保留。生产部署凭据不进入构建流程。

签收后，管理员或获准 Agent 通过 DevOps 检查候选、预览和确认指定部署的更新，跟踪原操作并核对运行版本和健康。旧版本保留实际的提交及制品证据，回滚使用对应 Release。设备包发布和安装分别按[分发契约](packages.md#registry-delivery)处理。
