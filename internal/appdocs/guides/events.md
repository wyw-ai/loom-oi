# 接收 OI 事件

先确定来源实例的 instance_ref、事件名和 payload 结构。只接收可用 v2 worker 主动订阅，无需声明要发布的 events。也可以由已配置的订阅将载荷映射到普通 Action。不要轮询或直接连接底层消息系统。

## v2 最小订阅器

下面用 listen 操作让调用者传入已授权的来源和事件。在 app.yaml 中声明

```yaml
version: 2
app: {code: receiver}
runtime:
  command: ["python", "-X", "utf8", "-u", "worker.py"]
actions:
  listen:
    description: 订阅给定来源事件
    input_schema:
      type: object
      required: [source, event]
      properties:
        source: {type: string}
        event: {type: string}
```

worker.py 持续读取输入。演示默认用内存，重启会清空。实际接入时在 OIC 的 app_config.receiver 中指定包外持久文件 inbox 的绝对路径。

```python
import json, sqlite3, sys, uuid
pending = {}
def send(**f):
    print(json.dumps(f), flush=True)
for line in sys.stdin:
    f = json.loads(line)
    kind, cid = f["type"], f.get("call_id")
    if kind == "start":
        db = sqlite3.connect(f.get("config", {}).get("inbox", ":memory:"))
        db.execute("create table if not exists inbox (id text primary key, payload text)")
        send(type="ready", protocol=1, handlers=["listen"])
    elif kind == "invoke":
        sub = uuid.uuid4().hex
        pending[sub] = cid
        send(type="subscribe", call_id=sub, parent_call_id=cid,
             instance_ref=f["input"]["source"], event=f["input"]["event"])
    elif kind in ("result", "error") and cid in pending:
        send(type=kind, call_id=pending.pop(cid), **{kind: f[kind]})
    elif kind == "event":
        with db:
            db.execute("insert or ignore into inbox values (?,?)",
                       (f["event_id"], json.dumps(f.get("payload", {}))))
        send(type="result", call_id=cid, result=True)
```

OIS 需启用 Core，通道的 app_consumers 给接收实例配置来源及消费身份，并授权目标事件。从 OIS 调用 listen 才具备上游调用关系。保留 subscription_id，取消时发 unsubscribe。重投用 event_id 去重，仍用本次 call_id 确认。订阅生效后从来源发布事件，核对落盘和回执。
