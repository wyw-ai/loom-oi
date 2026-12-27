# OI 的部署归属与共享身份

[OIS](../../../deploy/ois/deployment.yaml)、[OIC](../../../deploy/oic/deployment.yaml) 和 [Redis](../../../deploy/redis/deployment.yaml) 引用[独立安装组合](../../../scripts/standalone/compose.yaml)中的各自服务。prepare 是首次初始化，不能接管已有设备。交付前须提供平台二进制和 Workspace Bundle。Compose 的独立模式保留原有数据配置，接入 Loom 组合时还要核实 OIS 的 PG 配置已生效，默认本地数据库不满足共享部署。

`loom.events/store` 绑定 PostgreSQL 集群，OIS 单独分库。同一逻辑 OIS 的副本共用该库和稳定的 realm/endpoint。`loom.events/bus` 绑定同一套事件基础设施，配对通信使用另行授权的方向流。`loom.oi/server` 由消费者引用。OIS 提供这一能力，无需依赖自身。OIC、Registry 和宿主上的应用须核对同一 OIS 的身份。裸地址、同名设备和能力名均不足以继承授权。已有 OIS 由其他仓库提供时，核对并沿用已确认的部署。

[Registry](../../../deploy/registry/deployment.yaml) 由已配对的 OIC 托管，须有对应平台的运行制品、索引目录和分别核准的读写身份。更新服务时不重装设备端包。Code Mode、File Store、Filesystem、Shell、Skills 和 [Workspace Bundle](../../../deploy/workspace/deployment.yaml) 保留各自独立的离线交付入口。包构建按 [DevOps 交付](../../devops.md)进行。工作区内受委托的进程不作为新部署。

验收时从同一提交选两个部署目标，单独回滚 Registry。核对 OIS 身份、OIC 连接、已安装包版本和工作区文件不变。已有设备指向另一套 OIS 时先报告差异，不自动重新配对。
