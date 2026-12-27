# Base App DevOps probes

`probe.py` binds every OIS call to an exact `{channel, app, action}` source. Code Mode, File Store, Filesystem, Skills and Workspace use bounded read-only list Actions. Shell has no status Action, so its probe executes the fixed no-op command `:` with a one-second bound; this creates a transient process but accepts no operator command, writes no business file and opens no interactive session. It is not described as a pure read-only status check.

Set `PROBE_APP`, `PROBE_OIS_URL`, `PROBE_SOURCE_CHANNEL`, `PROBE_INSTANCE_REF` and a consumer token in `PROBE_TOKEN`. Optional settings are `PROBE_TOKEN_ENV` and `PROBE_CA_FILE`. The HTTP health server is loopback-only. Tokens, instance configuration and OIC trust remain in the reviewed site configuration.

Use the instance ID from `GET /api/v1/consumer/instances` on the intended channel. For `--app workspace` choose the manager that publishes `list_workspaces`. For a delegated Filesystem, Shell or Skills action choose the specific workspace that publishes it. The probe checks the action package, pins the current source and publication revision, and reports changed or missing bindings without retrying execution.

```sh
python3 maintenance/probe.py --once --app workspace --ois-url "$PROBE_OIS_URL" --source-channel "$PROBE_SOURCE_CHANNEL" --instance-ref "$PROBE_INSTANCE_REF"
```
