# Obsidian 原稿访问

[app.yaml](app.yaml) 由 OIC 加载，使用 Python 3.11 以上。Vault 为已有本机目录，操作回执库放在 Vault 外。不同读写范围分别配置实例。示例配置

```yaml
vault: /srv/one/vault
receipts: /srv/one/notes.sqlite
allowed_callers:
  - instance_ref: inst-example
    identity: consumer:inst-example:OWNER_WORK
    actions: [search_notes, read_note, create_note, update_note]
```

从 OIS 实例目录取得实际引用，替换示例两处 `inst-example`。这里使用直接消费凭据，`identity` 须与可信上下文的 `access_identity` 一致。幂等键按 Vault、消费身份和实例隔离。原有 `commits` 保留，首次调用只新增 `pending` 表。

1. 配乐负责人用 `search_notes` 查找稿件。已有稿件用 `read_note` 取得正文、引用和整篇修订。只有确实没有原稿时才用 `create_note` 独占新建相对路径的 Markdown。
2. 用 `update_note` 带上 `ref`、`expected_revision` 和 `edit`。可按唯一标题限定章节后追加，或精确替换仅出现一次的片段。库中的其他作者已更新时先重新读取再合并。工作进程共用同一回执库，同一提交键重试可查原结果。
3. 将返回的稳定引用和修订放到工作表。后续成员用原引用继续读稿，即使文件被移动。手工建立的旧文件在首次授权写入前仅有临时定位，写入后保存返回的新引用。复制出重复的文件头标识会拒绝定位，需要维护者消歧。

应用只读写普通 UTF-8 Markdown，单篇上限 192 KiB，跳过隐藏目录，拒绝链接与多硬链接。Vault 所在卷需支持同卷重命名和硬链接。写入期间请勿另行同步或清理其隐藏的 `.loom-write-*` 目录。

## 中断与并发编辑

新稿先在原稿所在目录的独立隐藏子目录落盘。SQLite 在发布前记下提交键、参数摘要、预期修订、目标修订、文件名和待返回的引用，不存正文。更新时先将原稿移到子目录内的 `prior`，核实实际移走的字节，再排他创建目标文件。若外部作者已写入新版本，worker 会报告 `CONFLICT`。原路径为空时恢复移走的稿件。原路径已有另一版本时保留两份，维护者可在对应子目录内找到 `prior` 并人工合并。换稿间隙，外部读者可能短暂看不到原路径。

中断后下次调用会核实已发布的目标版本，或先恢复未完成的原稿。继续执行尚未发布的写入仍需要原调用者的有效授权与同一提交键。若回执缺失且目标已经再次变更，返回 `COMMIT_UNCONFIRMED`，先核对当前稿件和外部版本，避免重复追加。对仍持有旧文件句柄并在发布以后才写回的外部编辑器，文件名切换不能协调其后续写入。同步存储和多机并发编辑需另行验证。

本目录执行 `python -B -m unittest -v` 验证外部写入、并发重试和三处中断恢复。相邻 loom-one 的 `tests/workbench_e2e.py` 使用临时 Vault、真实 OIS 和 OIC 复核跨进程读写、移动与修订冲突。
