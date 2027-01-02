use anyhow::{Result, ensure};
use mlua::{ChunkMode, HookTriggers, Lua, LuaOptions, LuaSerdeExt, StdLib, Table, VmState};
use serde_json::{Value, json};
use std::{
    panic::{AssertUnwindSafe, catch_unwind},
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, AtomicUsize, Ordering},
    },
    time::{Duration, Instant},
};

pub type Call = Arc<dyn Fn(usize, String, Value) -> Result<Value> + Send + Sync>;
pub struct Execution {
    pub call: Call,
    pub cancelled: Arc<AtomicBool>,
    pub tools: Vec<Value>,
    pub temporary: bool,
}

const PARALLEL_IN_FLIGHT: usize = 4;
const SLEEP_BUDGET_MS: u64 = 15_000;

// Only temporary scripts may pause between observations. Never acquire a tool
// grant, make a call, or restart an earlier action on the script's behalf.
fn pause(
    ms: u64,
    remaining: &mut u64,
    cancelled: &AtomicBool,
    deadline: Instant,
) -> mlua::Result<()> {
    let end = Instant::now() + Duration::from_millis(ms);
    if ms > *remaining || end >= deadline {
        return Err(mlua::Error::runtime(
            "tools.sleep budget exhausted. Return the latest state and resume with the original operation id.",
        ));
    }
    *remaining -= ms;
    loop {
        let now = Instant::now();
        if cancelled.load(Ordering::Acquire) || now >= deadline {
            return Err(mlua::Error::runtime("program cancelled or expired"));
        }
        if now >= end {
            return Ok(());
        }
        std::thread::sleep((end - now).min(Duration::from_millis(25)));
    }
}

pub fn refusal_message(code: &Value) -> String {
    // Preserve the stable machine-readable prefix. Never repeat arbitrary host
    // messages, submitted parameters, routing labels or implementation details.
    let code = code
        .as_str()
        .filter(|s| {
            !s.is_empty()
                && s.len() <= 64
                && s.bytes()
                    .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'_')
        })
        .unwrap_or("REQUEST_FAILED");
    let hint = match code {
        "TOOL_NOT_IN_DIRECTORY" => {
            "Use an exact delegated name from tools.search. If the tool is absent, check the Agent's tool configuration and permissions."
        }
        "TARGET_REQUIRED" | "INVALID_TARGET" => {
            "Use tools.describe(name).input_schema to choose an exact target. If arguments is required, nest the tool input under arguments."
        }
        "INVALID_ARGUMENT" | "INVALID_ARGUMENTS" => {
            "Check tools.describe(name).input_schema. If it requires arguments, pass {arguments={...}} and keep any routing target outside."
        }
        "DELEGATE_DENIED" | "FORBIDDEN" => {
            "Stop repeating this call. Check the current delegated directory and authorization."
        }
        _ => return format!("request failed: \"{code}\""),
    };
    format!("request failed: \"{code}\". {hint}")
}

fn run_parallel(
    batch: Vec<(usize, String, Value)>,
    call: &Call,
    cancelled: &AtomicBool,
    until: Instant,
) -> mlua::Result<Vec<Value>> {
    let len = batch.len();
    let mut results = vec![Value::Null; len];
    // Each worker takes a call and its unique output slot together. Release
    // the queue before calling the host so a slow child cannot stall its peers.
    let queue = Mutex::new(batch.into_iter().zip(&mut results));
    std::thread::scope(|scope| {
        for _ in 0..len.min(PARALLEL_IN_FLIGHT) {
            scope.spawn(|| {
                loop {
                    let next = queue.lock().unwrap().next();
                    let Some(((n, id, args), slot)) = next else {
                        break;
                    };
                    if cancelled.load(Ordering::Acquire) || Instant::now() >= until {
                        break;
                    }
                    *slot = match catch_unwind(AssertUnwindSafe(|| call(n, id, args))) {
                        Ok(Ok(value)) => value,
                        Ok(Err(error)) => json!({"error":error.to_string()}),
                        Err(_) => json!({"error":"child interrupted"}),
                    };
                }
            });
        }
    });
    if cancelled.load(Ordering::Acquire) || Instant::now() >= until {
        return Err(mlua::Error::runtime("program cancelled or expired"));
    }
    Ok(results)
}

fn arguments(lua: &Lua, t: Option<Table>) -> mlua::Result<Value> {
    let args = match t {
        Some(t) => lua.from_value::<Value>(mlua::Value::Table(t))?,
        None => json!({}),
    };
    if !args.is_object() {
        return Err(mlua::Error::runtime("tool arguments must be an object"));
    }
    Ok(args)
}
fn vm() -> mlua::Result<Lua> {
    let lua = Lua::new_with(
        StdLib::TABLE | StdLib::STRING | StdLib::MATH | StdLib::UTF8,
        LuaOptions::default(),
    )?;
    lua.set_memory_limit(8 << 20)?;
    Ok(lua)
}
pub fn validate(code: &str) -> Result<()> {
    ensure!(code.len() <= 65536, "source too large");
    vm()?.load(code).set_mode(ChunkMode::Text).into_function()?;
    Ok(())
}
pub fn execute(code: &str, input: &Value, run: Execution) -> Result<Value> {
    ensure!(code.len() <= 65536, "source too large");
    let lua = vm()?;
    let done = run.cancelled.clone();
    let fuel = AtomicUsize::new(0);
    let until = Instant::now() + Duration::from_secs(90);
    lua.set_hook(
        HookTriggers::new().every_nth_instruction(1000),
        move |_, _| {
            if done.load(Ordering::Acquire)
                || Instant::now() > until
                || fuel.fetch_add(1, Ordering::Relaxed) >= 2000
            {
                return Err(mlua::Error::runtime(
                    "program cancelled or execution limit exceeded",
                ));
            }
            Ok(VmState::Continue)
        },
    )?;
    let env = lua.create_table()?;
    for key in [
        "ipairs", "pairs", "next", "select", "tonumber", "tostring", "type", "assert", "error",
        "math", "table", "string", "utf8",
    ] {
        env.set(key, lua.globals().get::<mlua::Value>(key)?)?;
    }
    env.set("input", lua.to_value(input)?)?;
    let tools = lua.create_table()?;
    if run.temporary {
        let cancelled = run.cancelled.clone();
        let mut remaining = SLEEP_BUDGET_MS;
        tools.set(
            "sleep",
            lua.create_function_mut(move |_, args: mlua::MultiValue| {
                let ms = match (args.front(), args.len()) {
                    (Some(mlua::Value::Integer(n)), 1) if *n > 0 && *n as u64 <= SLEEP_BUDGET_MS => *n as u64,
                    _ => return Err(mlua::Error::runtime(
                        "tools.sleep expects one positive integer in milliseconds within the 15000 ms execution budget.",
                    )),
                };
                pause(ms, &mut remaining, &cancelled, until)
            })?,
        )?;
    }
    let names: std::collections::HashSet<String> = run
        .tools
        .iter()
        .flat_map(|t| [t["name"].as_str(), t["id"].as_str()])
        .flatten()
        .map(str::to_owned)
        .collect();
    let names = Arc::new(names);
    let allowed = names.clone();
    let count = Arc::new(AtomicUsize::new(0));
    let single = count.clone();
    let caller = run.call.clone();
    let cancelled = run.cancelled.clone();
    tools.set(
        "call",
        lua.create_function(move |lua, (id, t): (String, Option<Table>)| {
            if !allowed.is_empty() && !allowed.contains(&id) {
                return Err(mlua::Error::external(refusal_message(&json!(
                    "TOOL_NOT_IN_DIRECTORY"
                ))));
            }
            let n = single.fetch_add(1, Ordering::Relaxed);
            if n >= 64 || cancelled.load(Ordering::Acquire) || Instant::now() > until {
                return Err(mlua::Error::runtime("tool budget exhausted"));
            }
            let output = caller(n, id, arguments(lua, t)?).map_err(mlua::Error::external)?;
            lua.to_value(&output)
        })?,
    )?;
    let cancelled = run.cancelled.clone();
    let caller = run.call;
    tools.set(
        "parallel",
        lua.create_function(move |lua, (list, rest): (Table, mlua::MultiValue)| {
            // Lua silently ignores extra positional arguments and sequence_values
            // stops at the first hole. Validate the entire batch before dispatch.
            let invalid = || {
                mlua::Error::runtime(
                    "tools.parallel expects one non-empty array of {id, args} entries. Set id to the exact tool name from tools.search. Repeat the same id for different arguments. No separate name field.",
                )
            };
            let len = list.raw_len();
            if !rest.is_empty() || len == 0 {
                return Err(invalid());
            }
            if len > 16 {
                return Err(mlua::Error::runtime("parallel call limit"));
            }
            for key in list.clone().pairs::<mlua::Value, mlua::Value>() {
                if !matches!(key?.0, mlua::Value::Integer(n) if (1..=len as i64).contains(&n)) {
                    return Err(invalid());
                }
            }
            let mut batch = Vec::new();
            for index in 1..=len {
                let item: Table = list.raw_get(index).map_err(|_| invalid())?;
                let mlua::Value::String(id) = item.raw_get("id")? else {
                    return Err(invalid());
                };
                let id = id.to_str()?.to_owned();
                if id.is_empty() || item.contains_key("name")? || (!names.is_empty() && !names.contains(&id)) {
                    return Err(invalid());
                }
                let n = count.fetch_add(1, Ordering::Relaxed);
                if n >= 64 || cancelled.load(Ordering::Acquire) || Instant::now() > until {
                    return Err(mlua::Error::runtime("parallel call limit"));
                }
                batch.push((
                    n,
                    id,
                    arguments(lua, item.get("args")?)?,
                ));
            }
            let results = run_parallel(batch, &caller, &cancelled, until)?;
            lua.to_value(&results)
        })?,
    )?;
    let directory = run.tools;
    let candidates = directory.clone();
    tools.set(
        "search",
        lua.create_function(move |lua, query: String| {
            let q = query.to_lowercase();
            let found = candidates
                .iter()
                .filter(|t| t.to_string().to_lowercase().contains(&q))
                .take(30)
                .collect::<Vec<_>>();
            lua.to_value(&found)
        })?,
    )?;
    tools.set(
        "describe",
        lua.create_function(move |lua, id: String| {
            match directory.iter().find(|t| t["name"] == id || t["id"] == id) {
                Some(tool) => lua.to_value(tool),
                None => Ok(mlua::Value::Nil),
            }
        })?,
    )?;
    env.set("tools", tools)?;
    let out = lua
        .load(code)
        .set_mode(ChunkMode::Text)
        .set_environment(env)
        .eval::<mlua::Value>()
        .map_err(|err| {
            if run.temporary && err.to_string().contains("(global 'os')") {
                anyhow::anyhow!("{err}\nos is unavailable. Use tools.sleep(ms) between bounded read-only status checks.")
            } else {
                err.into()
            }
        })?;
    ensure!(
        !run.cancelled.load(Ordering::Acquire) && Instant::now() <= until,
        "program cancelled or expired"
    );
    let result: Value = lua.from_value(out)?;
    ensure!(
        serde_json::to_vec(&result)?.len() <= 900_000,
        "output too large"
    );
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::*;
    fn fixture() -> Execution {
        Execution {
            temporary: true,
            tools: vec![
                json!({"id":"read"}),
                json!({"name":"x"}),
                json!({"name":"y"}),
            ],
            cancelled: Arc::default(),
            call: Arc::new(|n, name, args| Ok(json!([n, name, args]))),
        }
    }
    #[test]
    fn unicode_slices_use_code_point_boundaries() -> Result<()> {
        let text = "界🤗".repeat(300);
        let input = json!({"text": text});
        let bad = execute("return input.text:sub(1, 400)", &input, fixture()).unwrap_err();
        assert!(bad.to_string().contains("byte array"));
        let slice = "local s=input.text local i,j=utf8.offset(s,1),utf8.offset(s,501) return i and s:sub(i,j and j-1 or -1) or ''";
        assert_eq!(execute(slice, &input, fixture())?, "界🤗".repeat(250));
        for short in ["", "消息"] {
            assert_eq!(execute(slice, &json!({"text":short}), fixture())?, short);
        }
        Ok(())
    }
    #[test]
    fn restricted_and_bounded() {
        for code in [
            "return os.execute('x')",
            "return require('io')",
            "return debug.traceback()",
            "while true do end",
            "return string.rep('x',9000000)",
            "return load('return true')()",
        ] {
            assert!(execute(code, &json!({}), fixture()).is_err(), "{code}");
        }
    }

    #[test]
    fn temporary_pause_is_bounded_cancellable_and_does_not_dispatch() -> Result<()> {
        let mut exec = fixture();
        exec.call = Arc::new(|_, _, _| panic!("sleep must not dispatch a child"));
        let start = Instant::now();
        let value = execute(
            "assert(os==nil and wait_for==nil); tools.sleep(25); return 7",
            &json!({}),
            exec,
        )?;
        assert_eq!(value, 7);
        assert!(start.elapsed() >= Duration::from_millis(25));
        for args in ["", "0", "-1", "15001", "'3'", "1.5", "1, 2"] {
            let code = format!("tools.sleep({args})");
            let err = execute(&code, &json!({}), fixture()).unwrap_err();
            assert!(err.to_string().contains("tools.sleep expects"), "{err}");
        }
        let err = execute("return os.time()", &json!({}), fixture()).unwrap_err();
        assert!(err.to_string().contains("tools.sleep(ms)"));
        let mut exec = fixture();
        exec.temporary = false;
        assert_eq!(
            execute("return tools.sleep == nil", &json!({}), exec)?,
            true
        );

        let mut left = 2;
        let cancel = AtomicBool::new(false);
        let until = Instant::now() + Duration::from_secs(3);
        pause(1, &mut left, &cancel, until)?;
        assert_eq!(left, 1);
        assert!(pause(2, &mut left, &cancel, until).is_err());
        assert!(pause(1, &mut left, &cancel, Instant::now()).is_err());
        cancel.store(true, Ordering::Release);
        assert!(pause(1, &mut left, &cancel, until).is_err());
        Ok(())
    }

    #[test]
    fn single_call_checks_the_directory_before_dispatch() {
        let mut exec = fixture();
        exec.call = Arc::new(|_, _, _| panic!("unknown name reached the host"));
        let err = execute("return tools.call('unknown')", &json!({}), exec).unwrap_err();
        assert!(
            err.to_string()
                .starts_with("request failed: \"TOOL_NOT_IN_DIRECTORY\""),
            "{err}"
        );
    }

    #[test]
    fn parallel_rejects_invalid_batches_before_any_child_call() {
        for code in [
            "return tools.parallel({id='x'}, {id='y'})",
            "return tools.parallel({id='x'})",
            "return tools.parallel({{id='x'}}, {id='y'})",
            "return tools.parallel({{id='x'}, [3]={id='y'}})",
            "return tools.parallel({{id='x'}, other={id='y'}})",
            "return tools.parallel({{id='x'}, {id='alias',name='read'}})",
            "return tools.parallel({{id='read'}, {id='missing'}})",
            "return tools.parallel({{id='x'}, {id='y',name='x'}})",
        ] {
            let mut exec = fixture();
            exec.call = Arc::new(|_, _, _| panic!("invalid batch dispatched"));
            let err = execute(code, &json!({}), exec).unwrap_err();
            assert!(err.to_string().contains("tools.parallel expects"), "{err}");
        }
    }

    const READ_PAGES: &str = r#"
        local batch = {}
        for i = 1, input.pages do
            batch[i] = {id = 'read', args = {page = i}}
        end
        return tools.parallel(batch)
    "#;

    #[test]
    fn large_parallel_batches_refill_one_slot_and_keep_input_order() -> Result<()> {
        use std::sync::mpsc;
        for pages in [13, 16] {
            let mut exec = fixture();
            let (started, calls) = mpsc::channel();
            let active = AtomicUsize::new(0);
            let peak = Arc::new(AtomicUsize::new(0));
            let observed = peak.clone();
            exec.call = Arc::new(move |n, name, args| {
                let (release, wait) = mpsc::channel::<()>();
                observed.fetch_max(active.fetch_add(1, Ordering::SeqCst) + 1, Ordering::SeqCst);
                started.send((n, release))?;
                wait.recv_timeout(Duration::from_secs(5))?;
                active.fetch_sub(1, Ordering::SeqCst);
                ensure!(pages != 16 || n != 5, "refused");
                Ok(json!([n, name, args["page"]]))
            });
            let run =
                std::thread::spawn(move || execute(READ_PAGES, &json!({"pages":pages}), exec));
            let next = || calls.recv_timeout(Duration::from_secs(3));
            let mut held = (0..4).map(|_| next()).collect::<Result<Vec<_>, _>>()?;
            held.sort_by_key(|(n, _)| *n);
            assert_eq!(
                held.iter().map(|(n, _)| *n).collect::<Vec<_>>(),
                [0, 1, 2, 3]
            );
            // Keep three slow calls in flight while one slot drains the queue.
            // A fixed-size wave scheduler would deadlock here.
            for expected in 4..pages {
                held.pop().unwrap().1.send(())?;
                let call = next()?;
                assert_eq!(call.0, expected);
                held.push(call);
            }
            for (_, release) in held.into_iter().rev() {
                release.send(())?;
            }
            let results = run.join().unwrap()?;
            let mut expected: Vec<_> = (0..pages).map(|n| json!([n, "read", n + 1])).collect();
            if pages == 16 {
                expected[5] = json!({"error":"refused"});
            }
            assert_eq!(results, Value::Array(expected));
            assert_eq!(peak.load(Ordering::SeqCst), 4);
            assert!(calls.try_recv().is_err(), "duplicate dispatch");
        }
        Ok(())
    }

    #[test]
    fn parallel_stops_queued_calls_on_cancellation_or_expiry() {
        let mut exec = fixture();
        let cancel = exec.cancelled.clone();
        let sent = Arc::new(AtomicUsize::new(0));
        let count = sent.clone();
        exec.call = Arc::new(move |_, _, _| {
            cancel.store(true, Ordering::Release);
            count.fetch_add(1, Ordering::Relaxed);
            Ok(json!(true))
        });
        let err = execute(READ_PAGES, &json!({"pages":16}), exec).unwrap_err();
        assert!(err.to_string().contains("cancelled"), "{err}");
        assert!((1..=4).contains(&sent.load(Ordering::Relaxed)));

        let count = sent.clone();
        let caller: Call = Arc::new(move |_, _, _| {
            count.fetch_add(1, Ordering::Relaxed);
            Ok(json!(true))
        });
        sent.store(0, Ordering::Relaxed);
        let expired = Instant::now();
        let batch = vec![(0, "read".to_owned(), json!({}))];
        assert!(run_parallel(batch, &caller, &AtomicBool::new(false), expired).is_err());
        assert_eq!(sent.load(Ordering::Relaxed), 0);
    }

    #[test]
    fn parallel_rejects_oversize_or_over_budget_batches_atomically() {
        for (prefix, pages) in [
            ("", 17),
            ("for i = 1, 49 do tools.call('read', {}) end ", 16),
        ] {
            let sent = Arc::new(AtomicUsize::new(0));
            let count = sent.clone();
            let mut exec = fixture();
            exec.call = Arc::new(move |_, _, _| {
                count.fetch_add(1, Ordering::Relaxed);
                Ok(json!(true))
            });
            let err = execute(
                &format!("{prefix}{READ_PAGES}"),
                &json!({"pages":pages}),
                exec,
            )
            .unwrap_err();
            assert!(err.to_string().contains("parallel call limit"), "{err}");
            assert_eq!(
                sent.load(Ordering::Relaxed),
                if prefix.is_empty() { 0 } else { 49 }
            );
        }
    }

    #[test]
    fn ordered_parallel() -> Result<()> {
        let repeated = execute(
            "return tools.parallel({{id='read',args={page=1}},{id='read',args={page=2}}})",
            &json!({}),
            fixture(),
        )?;
        assert_eq!(
            repeated,
            json!([[0,"read",{"page":1}],[1,"read",{"page":2}]])
        );
        let out = execute(
            "return tools.parallel({{id='x',args={path=input.name}},{id='y'}})",
            &json!({"name":"一"}),
            fixture(),
        )?;
        assert_eq!(out, json!([[0,"x",{"path":"一"}],[1,"y",{}]]));
        Ok(())
    }
}
