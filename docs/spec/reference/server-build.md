# OIS 和 Registry 主服务的版本与来源

[更新目标](../goals/packages.md#server-update) · [CI 工作流](../../../.github/workflows/server-build.yml) · [OIS 构建](../../../ci/build.py) · [Registry 主服务构建](../../../ci/build_registry.py)

## 构建与追溯

服务程序和站点配置分开交付。在隔离目录将本仓与 `wyw-ai/loom-core` 平级检出，均使用干净的 Git 工作树。OIS 使用的 Core 提交固定在构建程序和工作流中，升级依赖时同步更新两个位置。CI 使用 Python 3.12、PyYAML 6.0.3 和 Go 1.26.3。关闭 CGO 和 Go 工作区，按只读模块方式构建。

```sh
cd loom-oi
python3 -B ci/build.py --out ../dist
python3 -B -m ci.build_registry --out ../registry
(cd ../dist && sha256sum -c SHA256SUMS && ./ois version --json)
(cd ../registry && sha256sum -c SHA256SUMS && unzip -t registry-server.zip)
```

输出目录须不存在，构建时不需站点权限。每个目录独立提供 `SHA256SUMS` 和 `source.json`。schema 为 1，repository 为完整 HTTPS GitHub 地址，commit 是当前提交的完整 SHA，artifact、sha256、size 和 platform 描述文件名、字节摘要、字节数与 linux/amd64 平台。

| 制品 | 内容和核验 |
| --- | --- |
| `ois` | 独立二进制，dependencies 记录固定的 loom-core 提交。用 `ois version --json` 离线核对两个内嵌提交 |
| `registry-server.zip` | 仅含 `app.yaml` 和可执行的 `runtime/oiapp-registry`，版本为 `ci-<完整提交>`。dependencies 的 data-contract 记录索引读写代码的最近提交。构建校验清单和平台，再用隔离的 OIC 测试实际服务包 |

Registry 使用完整 Git 历史。构建从触发提交运行 `git log -1 --format=%H <完整提交> -- apps/registry/cmd/worker`，将结果写入 `source.json` 的 `dependencies.data-contract`。该目录包含 [releases.json 的字段定义和读写逻辑](../../../apps/registry/cmd/worker/main.go)。浅克隆或无法取得完整提交时拒绝构建。若以后把存储实现拆到其他位置，须同步调整历史查询和测试。

站点将签收的代码依据和已审核版本比较。只改打包和导出清单时保持原有依据，修改读写实现后需重新评估旧索引、迁移和回滚。历史提交只能追溯读写代码，不能单独证明任意两个版本的数据兼容性。

Registry 主服务复用[普通包的构建程序](../../../ci/registry_pack.py)。服务端 `app.yaml` 展开所有共享结构，用固定键序的 UTF-8 JSON 编码，避免 YAML 锚点或引用导致严格导入器拒收。服务清单仅额外导出已定义的 `deprecate_package`。工作进程仍校验调用身份和发布者归属。站点自己的索引、状态目录、凭据和发布者授权均不进入制品。普通设备包继续使用[原清单](../../../apps/registry/app.yaml)。

## 自动交付

推送到 main 或手动触发产生两个 Actions 制品，分别为 `server-linux-amd64-<完整提交>` 和 `registry-server-linux-amd64-<完整提交>`。仅 main 将 OIS 和它的元数据额外发布到 `loom-ci-<完整提交>` GitHub Release。

仓库变量 `LOOM_SERVER_DELIVERY` 为 true 且 `LOOM_SERVER_HOST` 已配置时，仅 main 可通过两个独立作业向 DevOps 交付候选。各作业用 GitHub OIDC 短时身份提交自己的文件、摘要和来源。站点分别核对仓库、工作流、主干、提交、制品名与摘要。即使运行号和重试号相同，两份回执也须独立保留。生产部署凭据不进入构建流程。

签收后，管理员或获准 Agent 通过 DevOps 检查候选、预览和确认指定部署的更新，跟踪原操作并核对运行版本和健康。旧版本保留实际的提交及制品证据，回滚使用对应 Release。设备包发布和安装分别按[分发契约](packages.md#registry-delivery)处理。
