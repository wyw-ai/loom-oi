# 开发一个 OIApp

普通工具由 OIC 加载 app.yaml，启动常驻 worker，通过标准输入输出逐行收发 JSON。先在空目录写以下两个文件。一个普通 OIApp 不要求 Docker、deployment.yaml 或 DevOps。若需要订阅事件，另读 events。

## app.yaml

严格按示例结构写。app 只接受 code、version、platform、arch，后三项用于版本化分发。不要在 app 下加 name、description，也不要写 service。说明写在 actions.<操作名>.description。输入声明用 input_schema，根为 object。增加操作时同步更新 ready.handlers 并按 handler 分派。

```yaml
version: 1
app:
  code: hello
runtime:
  command: ["python", "-X", "utf8", "-u", "worker.py"]
actions:
  ping:
    description: 返回问候语
    input_schema:
      type: object
      required: [name]
      properties:
        name: {type: string}
```

## worker.py

```python
import json, sys

def send(**frame):
    print(json.dumps(frame), flush=True)

for line in sys.stdin:
    frame = json.loads(line)
    if frame["type"] == "start":
        send(type="ready", protocol=1, handlers=["ping"])
    elif frame["type"] == "invoke":
        try:
            name = frame["input"]["name"]
            send(type="result", call_id=frame["call_id"],
                 result={"message": "Hello " + name})
        except (KeyError, TypeError):
            send(type="error", call_id=frame["call_id"],
                 error={"code":"INVALID_REQUEST","message":"name required"})
```

## 验证

在装有 Python 3 和 OIC 的主机执行，必要时把 python 改为 python3。工作目录是清单目录，日志写 stderr。先确认未与已有实例同名。若尚未启动本机 OIC，在包外执行 oic start，以下命令使用同一份 OIC 配置。

```sh
oic validate app.yaml
oic load app.yaml
oic test hello.ping --input '{"name":"Ada"}'
```

应返回 Hello Ada。静态验证、加载成功、本机调用和经 OIS 调用是不同证据。分享给其他人用还需实例发布、具体成员授权和消费端实测。要交付版本查 packaging 和 distribution。
