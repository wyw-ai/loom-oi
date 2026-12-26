# OIS 服务端版本与来源

[更新目标](../goals/packages.md#server-update) · [CI 工作流](../../../.github/workflows/server-build.yml) · [构建程序](../../../ci/build.py)

## 构建与追溯

服务程序和配置分开交付。OIS 的 Linux amd64 单制品为 `ois`。不包含 OIC、设备工作区、Registry、OIApp 或 Bundle。升级网关服务器不会派发设备更新。在隔离目录将本仓与 `wyw-ai/loom-core` 平级检出，均使用干净的 Git 工作树。Core 的提交固定在构建程序和工作流中，升级依赖时同步更新两个位置。使用 Python 3.10 以上和 Go 1.26.3。关闭 CGO 和 Go 工作区，按只读模块方式构建。

```sh
cd loom-oi
python3 -B ci/build.py --out ../dist
cd ../dist
sha256sum -c SHA256SUMS
./ois version --json
```

输出目录须不存在，构建时不需站点权限。随包提供 SHA256SUMS 和 source.json。schema 为 1，repository 为完整 HTTPS GitHub 地址，commit 是当前提交的完整 SHA，artifact、sha256、size 和 platform 描述文件名、字节摘要、字节数与 linux/amd64 平台。dependencies 的 loom-core 记录固定的 Core 提交。命令输出可离线核对二进制内嵌的两个提交。此命令无需启动服务或接触生产数据库。

## 自动交付

main 和 codex/** 推送、手动触发产生 Actions 制品 `server-linux-amd64-<完整提交>`。仅 main 额外发布 `loom-ci-<完整提交>` GitHub Release。开发分支不会成为正式的默认更新渠道。

仓库变量 LOOM_SERVER_DELIVERY 为 true 且 LOOM_SERVER_HOST 已配置时，main 与获准的 codex/gateway-management 分支可通过独立作业向 DevOps 交付候选。该作业使用仅本次有效的 GitHub OIDC 身份，站点独立核对工作流身份、分支、提交与制品。生产部署凭据不进入构建流程。摘要只能验证内容，来源也需核准。登记候选后仍需 DevOps 预览和获准的发布操作。站点保留实际运行版本的来源，不能以分支当前指向代替历史记录。
