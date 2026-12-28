# File Store OIApp

`file-store` 在 OIC 所在的 Host 上读取和写入本地文件，通过 WebDAV 与独立部署的文件服务传输原件。首版对接 AList v3.66.0 的本机存储驱动。共享实例须连接同一 AList 服务进程和挂载，后端提供 WebDAV 排他锁、完整文件可读及同目录重命名。多副本 AList 需要共享锁语义，其他存储驱动需分别验证。

## 构建与加载

Go 1.26。Windows 在此目录执行 `./build.ps1`，Linux 执行 `sh build.sh`。在目标 Host 加载生成的 `dist/file-store-windows/app.yaml` 或 `dist/file-store-linux/app.yaml`。目录内含清单和目标平台的独立 worker。

OIC 配置示例如下。本地根须已存在。本例是新存储，启用了可选的留存策略。已有对象请先看[一次性迁移](#一次性迁移)。

```yaml
app_config:
  file-store:
    root: 'D:\oi\workspace'
    store: team-files
    retention: {purpose: workbench, ttl_seconds: 86400, max_seconds: 604800}
    webdav_url: 'https://files.example/dav/oi/'
    username: oi-files
    password_file: 'D:\oi-private\dav-password.txt'
```

`password_file` 为本机允许根以外的绝对路径，保存一行 UTF-8 口令，文件访问权限交给 OIC 运行账户。直接运行 worker 时还可选择 `password_env` 指定环境变量名，两个来源互斥。OIC 有子进程环境白名单，正式部署使用 `password_file`。没有认证的挂载可以同时省略用户名与凭据字段。账号可见的挂载路径决定 `webdav_url`。使用 HTTPS 或可信的本机隧道承载凭据。上传方需要 WebDAV 读写、建目录、上传、同目录重命名、清理暂存文件和排他锁，下载方需要列举、读取并能核对台账和绑定标记。开启留存时，下载方也需要对提交锁的 `LOCK/UNLOCK` 权限。

## 文件 Action

| Action | 行为 |
| --- | --- |
| `put_file(path, store_path?)` | 从本地根内的普通文件流式上传。省略存储名时生成唯一路径。返回 `store_path` 及含 `store, file_id, size_bytes, sha256` 的 `file_ref`。已占用路径返回 `ALREADY_EXISTS`。 |
| `list_directory(store_dir, limit?, cursor?)` | 使用 `.` 列存储根，使用相对目录列一层。返回 `entries`、`next_cursor`。目录条目变化时重新列第一页。 |
| `lookup_file(store_path)` | 按完整逻辑路径查回已提交的 `store_path, file_ref`。 |
| `get_file(file_ref, dest)` | 校验调用范围及后端元数据，流式读回到本地根内的临时文件。长度与 SHA-256 一致后用同目录硬链接无覆盖地提交新路径。目标目录须支持硬链接（如本地 NTFS 或 ext4）。 |

对象范围由逻辑 `store`、可信 `context.instance_ref` 和完整的 `context.access_identity` 决定。重连同一实例、使用同一身份和后端目录可按原引用取回。不同 Host 通常发布不同实例，即使共用同一挂载和消费凭据，另一个实例也不能直接读取这份原件。原件位于 `oi-v1/<scope>/files/<store_path>`，查询元数据在同一范围的 `meta/<store_path>`。这些目录由 File Store 管理写入。

上传先写同目录唯一暂存文件，核对可见长度后，在挂载上的短期提交锁内确认目标未占用、保存元数据、重命名原件，再查回回执。最终文件名是可见性标记。收到异步受理时仅在有界等待中确认实际完成后返回成功。MOVE 期间失去响应或取消时仍会尝试独立查回结果。`COMMIT_UNCONFIRMED` 的错误详情含 `store_path` 和预期引用，可先按路径查找，再用相同路径及相同原始字节恢复。不可见的暂存文件不能作为成功回执。单个锁覆盖一个调用范围内的短提交，以处理驱动间大小写和路径别名差异；源端读取与上传流不占用这把锁。

## 留存与独立维护

未配置 `retention` 的实例可以继续使用四个文件动作，未登记的范围没有自动到期和清理。配置后，空范围首次上传时登记。已有未登记的元数据时返回 `MIGRATION_REQUIRED`，须先完成一次性迁移。已绑定范围不能通过移除策略跳过撤读、到期或清理限制。

文件实例及其维护实例使用相同的用途、初始期限和最长保留期限，时钟保持同步。台账绑定这三项策略值，任何一项不匹配都会拒绝访问和清理。期限从登记时起算，单位为秒。上传与查询回执的 `retention_revision` 和 `readable_until` 在不可变引用之外。到期和撤读会限制查回、列举与下载，下载校验完毕在提交锁内再查一次授权。已交付到本机的新路径是独立拷贝，由接收方另行管理。

使用本目录的构建脚本同时生成独立的 [maintenance.yaml](maintenance.yaml)。Registry 中的普通文件包只发布 `app.yaml`。只在获准维护的 OIC 加载维护清单，并在 OIS 的 `instance_grants` 中单独授权 `app: file-store-maintenance` 与维护凭据。使用[本机发布预检](../../docs/spec/reference/cli.md#local-publication)核对两个实例的 `instance_ref` 与 `expected_identity`。主连接的静态凭据示例如下，附加连接或配对凭据须使用各自完整身份。日常工作区仍只发布原四项动作。维护进程没有本地文件根，调用者只能使用获准的维护动作。普通清单无法启用维护进程。下例允许对工作目录 `shots/` 内的原件维护，凭据引用和授权范围需换成实际部署值。

```yaml
app_config:
  file-store-maintenance:
    store: team-files
    webdav_url: 'https://files.example/dav/oi/'
    username: oi-custodian
    password_file: 'D:\oi-private\custodian.txt'
    retention: {purpose: workbench, ttl_seconds: 86400, max_seconds: 604800}
    maintenance:
      instance_ref: inst-care
      identity: consumer:inst-care:CUSTODY_TOKEN
      source_instance_ref: inst-files
      source_identity: consumer:inst-files:WORKBENCH_TOKEN
      prefix: shots
      actions: [list_expiring, extend_retention, revoke_read, get_operation]
      cleanup: false
```

1. `list_expiring` 的 `before` 和续留的 `until` 使用 RFC 3339。游标失效后从第一页重查。记录含当前修订、最晚期限、撤读时间、清理状态和请求号。原件按调用范围各自保管，不做跨身份的物理去重。
2. `extend_retention` 与 `revoke_read` 指定完整 `file_ref`、`expected_revision` 和 `request_id`。新期限大于当前期限且不超过首次登记的最晚期限。已撤读或到期不能重新续留。相同请求号和参数返回原处理回执，参数不同会报冲突。丢失响应时先 `get_operation`，未确认前沿用原期限。
3. 默认关闭清理。只有维护进程配置 `cleanup: true` 才会在启动时独立自动清理，无需收到维护请求。启用后需保持该实例运行。进程启动时和空闲时每 30 秒检查，撤读后到原期限才执行。先持久登记 `cleanup-` 开头的请求号和修订，再核对元数据与实际内容摘要。必须从同一次下载取得强 ETag，并在同目录新建随机暂存文件验证后端对错误 `If-Match` 拒绝删除、对正确条件允许删除。验证不通过不删除原件。原件按 `If-Match` 条件删除后核对实际缺失。离线、内容变更、条件失败或状态不明时保留待核记录，按原号重试。再次查询可区分 `pending` 和 `original_cleared`。备份及独立拷贝列在 `pending`，由相应保管方另行核验。维护进程离线期间到期仍会停止供读。

## 一次性迁移

仅适用于**同一个实例、身份、挂载和逻辑存储**中尚未启用留存的原件。迁移新增台账和绑定标记，保留原始字节、元数据、路径及全部引用，不授予其他实例权限。早期按服务名称写入的其他命名空间应独立封存并核对原授权、期限和撤读记录。需要改实例时，仅对已获准交接的文件在原范围校验导出，再经目标实例独立上传并保存新旧引用对照。不得把旧目录或旧台账直接改名接入。

1. 用当前普通实例的 `list_directory` 和 `lookup_file` 核对全部已提交原件。通过发布预检核实实例和身份。暂停所有使用此范围的工作进程及同步程序，备份挂载、策略和既有记录。有未确认上传、缺失元数据或未核实的处置限制时先解决，切勿自动补授权。
2. 为该范围逐件核准留存。准备一个 UTF-8 JSON 文件，`config` 是本范围的完整 `app_config.file-store` 对象，增加已核准的 `retention`。下方示例省略认证字段，须替换路径、实例、身份及整组真实引用。只传凭据文件路径或环境变量名。

```json
{
  "config": {
    "root": "/srv/exchange",
    "store": "team-files",
    "webdav_url": "http://127.0.0.1:25244/dav/oi/",
    "retention": {"purpose": "workbench", "ttl_seconds": 86400, "max_seconds": 604800}
  },
  "instance_ref": "inst-files",
  "identity": "consumer:inst-files:WORKBENCH_TOKEN",
  "file_refs": [
    {"store": "team-files", "file_id": "oi-v1/<scope>/shots/a", "size_bytes": 8, "sha256": "<digest>"}
  ]
}
```

3. 在包目录由维护者运行一次 `./runtime/oiapp-file-store migrate-retention < approved.json`。Windows PowerShell 7 使用 `Get-Content -Raw -Encoding UTF8 approved.json | ./runtime/oiapp-file-store.exe migrate-retention`。命令只从标准输入读取 JSON，不能通过 OI 动作执行。它逐件验证长度和摘要，在提交锁内重新核对元数据清单，完整匹配后写入一份台账。重复、越界、遗漏或内容不符会拒绝登记。已有台账不会重写或重置期限。
4. 核对返回的 `namespace` 和 `registered` 数量，为普通实例启用同一策略。先保持 `cleanup: false`，用旧引用逐件下载到新的空路径，比对原摘要、期限与修订后再开放使用。若有超时、响应丢失或绑定标记写入失败，先保持隔离并检查台账和标记。若台账已成功落盘，切勿删除它来重试。

## 恢复与验证

独立保存 `oi-retention-v1/<scope>.json` 中的限制、操作历史和清理记录。后端须有同目录原子替换、排他锁和写后读一致性。台账含操作历史，每个范围上限 16 MiB，超限拒绝更新。提前监控容量并规划新的独立范围，保留原范围的权威记录，勿清空操作历史回收容量。迁移有 30 分钟总时限，提交锁内的二次核对与发布限时 35 秒。大规模迁移须先在副本上验证。

恢复时先隔离 `oi-v1` 对象树。保存过 `.oi-retention-bound` 的对象树缺失台账时读写均被拒绝。不得用旧快照回退权威台账，或将已丢失台账和标记的范围当成未登记存储。迁移台账已发布但绑定标记缺失时，核对内容后用同一策略和原核准清单重试迁移命令。重试仅补写缺失的标记，不改期限、撤读或处置记录。标记缺失或异常时不清理原件。比对待处理记录并核对允许恢复的对象后再开放服务。

在本目录执行 `go test ./...` 和 `go vet ./...`。设置 `LOOM_TEST_OI_BIN` 指向含 OIS、OIC 的绝对目录，并将 `LOOM_TEST_FILE_STORE_DIST` 指向已构建包的绝对目录，可运行 `go test -count=1 -run TestInstanceRoutes ./...`。它使用临时 WebDAV 和独立 OIS/OIC，验证两份清单、授权隔离与撤读。另设 `LOOM_TEST_FILE_STORE_PREVIEW` 指向仓库的 `scripts/acceptance-service-files.ps1`，`OI_FILESYSTEM_MANIFEST` 指向已构建的 Filesystem 清单，可用 Python 与 PowerShell 7 测试合成图片的 MCP 回读，测试不采集实际桌面。正式挂载仍需单独核验锁、同目录替换、写后读和条件删除语义。
