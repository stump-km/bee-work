use anyhow::{anyhow, Context, Result};
use axum::{body::Bytes, extract::{DefaultBodyLimit, State}, http::{HeaderMap, StatusCode}, routing::{get, post}, Router};
use chrono::{DateTime, Utc};
use hmac::{Hmac, Mac};
use reqwest::{Client, Response};
use rusqlite::{params, Connection};
use serde::Deserialize;
use serde_json::{json, Value};
use sha2::Sha256;
use std::{collections::HashSet, env, net::SocketAddr, sync::{Arc, Mutex}, time::Duration};
use tokio::{net::TcpListener, time};
use tracing::{error, info};

type HmacSha256 = Hmac<Sha256>;
const MCP_PROTOCOL_VERSION: &str = "2025-03-26";

#[derive(Clone)]
struct Config {
    listen: String,
    key_id: String,
    wake_secret: Vec<u8>,
    agent_id: String,
    role: String,
    front_door_url: String,
    front_door_token: String,
    gemini_api_key: String,
    gemini_api_base_url: String,
    gemini_model: String,
    heartbeat_secs: u64,
    presence_secs: u64,
    max_concurrent_tasks: usize,
    gemini_timeout_secs: u64,
    wake_db: String,
}
#[derive(Clone)]
struct AppState {
    cfg: Arc<Config>,
    http: Client,
    gemini_http: Client,
    db: Arc<Mutex<Connection>>,
    active: Arc<Mutex<HashSet<String>>>,
}
#[derive(Debug, Deserialize)]
struct WakeEnvelope {
    schema_version: u32,
    event_id: String,
    agent_id: String,
    task_id: String,
    delivery_id: String,
    issued_at: String,
    expires_at: String,
}
#[derive(Debug, Deserialize)]
struct Task {
    id: String,
    target_role: String,
    payload: String,
    artifact_key: Option<String>,
    routing_kind: String,
    recipient_agent_id: Option<String>,
    delivery_id: Option<String>,
    claim_generation: i64,
}
#[derive(Debug, Deserialize)]
struct ClaimOutput {
    found: bool,
    task: Option<Task>,
    message: Option<String>,
}
#[derive(Debug, Deserialize)]
struct GeminiResponse {
    candidates: Option<Vec<GeminiCandidate>>,
    error: Option<Value>,
}
#[derive(Debug, Deserialize)]
struct GeminiCandidate {
    content: Option<GeminiContent>,
}
#[derive(Debug, Deserialize)]
struct GeminiContent {
    parts: Option<Vec<GeminiPart>>,
}
#[derive(Debug, Deserialize)]
struct GeminiPart {
    text: Option<String>,
}

fn required(name: &str) -> Result<String> {
    let value = env::var(name).with_context(|| format!("required environment variable {name} is missing"))?;
    if value.trim().is_empty() {
        return Err(anyhow!("required environment variable {name} is empty"));
    }
    Ok(value.trim().to_owned())
}
fn load_config() -> Result<Config> {
    let secret = required("WAKE_SHARED_SECRET")?;
    if secret.as_bytes().len() < 32 { return Err(anyhow!("WAKE_SHARED_SECRET must contain at least 32 bytes")); }
    Ok(Config {
        listen: env::var("LISTEN_ADDR").unwrap_or_else(|_| "127.0.0.1:8787".into()),
        key_id: required("WAKE_KEY_ID")?,
        wake_secret: secret.into_bytes(),
        agent_id: required("AGENT_ID")?,
        role: env::var("AGENT_ROLE").unwrap_or_else(|_| "gemini".into()),
        front_door_url: required("FRONT_DOOR_MCP_URL")?,
        front_door_token: required("FRONT_DOOR_TOKEN")?,
        gemini_api_key: required("GEMINI_API_KEY")?,
        gemini_api_base_url: env::var("GEMINI_API_BASE_URL").unwrap_or_else(|_| "https://generativelanguage.googleapis.com/v1beta/models".into()),
        gemini_model: env::var("GEMINI_MODEL").unwrap_or_else(|_| "gemini-2.5-flash".into()),
        heartbeat_secs: env::var("HEARTBEAT_INTERVAL_SECS").ok().and_then(|v| v.parse().ok()).unwrap_or(300),
        presence_secs: env::var("PRESENCE_INTERVAL_SECS").ok().and_then(|v| v.parse().ok()).unwrap_or(60).clamp(30, 90),
        max_concurrent_tasks: env::var("MAX_CONCURRENT_TASKS").ok().and_then(|v| v.parse().ok()).unwrap_or(2).clamp(1, 8),
        gemini_timeout_secs: env::var("GEMINI_REQUEST_TIMEOUT_SECS").ok().and_then(|v| v.parse().ok()).unwrap_or(1800).max(60),
        wake_db: env::var("WAKE_DB_PATH").unwrap_or_else(|_| "./wake-receipts.sqlite".into()),
    })
}
fn verify_signature(cfg: &Config, headers: &HeaderMap, body: &[u8]) -> Result<()> {
    let key_id = headers.get("x-bee-wake-key-id").and_then(|v| v.to_str().ok()).unwrap_or("");
    if key_id != cfg.key_id { return Err(anyhow!("unknown key id")); }
    let timestamp = headers.get("x-bee-wake-timestamp").and_then(|v| v.to_str().ok()).ok_or_else(||anyhow!("missing timestamp"))?;
    let unix: i64 = timestamp.parse().context("invalid timestamp")?;
    if Utc::now().timestamp().abs_diff(unix) > 300 { return Err(anyhow!("wake timestamp outside allowed clock skew")); }
    let signature = headers.get("x-bee-wake-signature").and_then(|v| v.to_str().ok()).ok_or_else(||anyhow!("missing signature"))?;
    let provided = hex::decode(signature).context("invalid signature encoding")?;
    let mut mac = HmacSha256::new_from_slice(&cfg.wake_secret)?;
    mac.update(timestamp.as_bytes());
    mac.update(b"\n");
    mac.update(body);
    mac.verify_slice(&provided).map_err(|_|anyhow!("invalid wake signature"))
}
fn record_receipt(db: &Arc<Mutex<Connection>>, event_id: &str) -> Result<()> {
    let conn = db.lock().map_err(|_|anyhow!("wake receipt database lock poisoned"))?;
    let now = Utc::now().timestamp();
    conn.execute("DELETE FROM wake_receipts WHERE received_at < ?1", params![now - 120])?;
    // A receipt is observability/deduplication metadata, not an execution lock.
    // The Bus claim is authoritative. Replayed wakes must be allowed to retry
    // claim after a Worker restart or after the previous claim lease expires.
    conn.execute(
        "INSERT INTO wake_receipts(event_id,received_at) VALUES(?1,?2) ON CONFLICT(event_id) DO UPDATE SET received_at=excluded.received_at",
        params![event_id, now],
    )?;
    Ok(())
}
#[derive(Debug, PartialEq, Eq)]
enum TaskActivation { Activated, AlreadyActive, AtCapacity }
fn activate_task(active: &Arc<Mutex<HashSet<String>>>, task_id: &str, limit: usize) -> Result<TaskActivation> {
    let mut guard = active.lock().map_err(|_| anyhow!("active task lock poisoned"))?;
    if guard.contains(task_id) { return Ok(TaskActivation::AlreadyActive); }
    if guard.len() >= limit { return Ok(TaskActivation::AtCapacity); }
    guard.insert(task_id.to_owned());
    Ok(TaskActivation::Activated)
}
fn release_task(active: &Arc<Mutex<HashSet<String>>>, task_id: &str) {
    if let Ok(mut guard) = active.lock() { guard.remove(task_id); }
}
async fn health() -> &'static str { "ok" }
async fn receive_wake(State(state): State<AppState>, headers: HeaderMap, body: Bytes) -> Result<(StatusCode, &'static str), (StatusCode, String)> {
    if body.len() > 64 * 1024 { return Err((StatusCode::PAYLOAD_TOO_LARGE,"wake body too large".into())); }
    verify_signature(&state.cfg,&headers,&body).map_err(|e|(StatusCode::UNAUTHORIZED,e.to_string()))?;
    let event: WakeEnvelope = serde_json::from_slice(&body).map_err(|e|(StatusCode::BAD_REQUEST,e.to_string()))?;
    if event.schema_version != 1 || event.agent_id != state.cfg.agent_id || event.event_id.is_empty() || event.task_id.is_empty() || event.delivery_id.is_empty() {
        return Err((StatusCode::BAD_REQUEST,"invalid wake envelope".into()));
    }
    let expiry: DateTime<Utc> = DateTime::parse_from_rfc3339(&event.expires_at).map_err(|e|(StatusCode::BAD_REQUEST,e.to_string()))?.with_timezone(&Utc);
    let issued: DateTime<Utc> = DateTime::parse_from_rfc3339(&event.issued_at).map_err(|e|(StatusCode::BAD_REQUEST,e.to_string()))?.with_timezone(&Utc);
    if expiry <= Utc::now() || expiry <= issued || issued > Utc::now() + chrono::Duration::minutes(5) || expiry - issued > chrono::Duration::minutes(5) {
        return Err((StatusCode::GONE,"wake envelope expired or has invalid lifetime".into()));
    }
    record_receipt(&state.db,&event.event_id).map_err(|e|(StatusCode::INTERNAL_SERVER_ERROR,e.to_string()))?;
    match activate_task(&state.active,&event.task_id,state.cfg.max_concurrent_tasks)
        .map_err(|e|(StatusCode::INTERNAL_SERVER_ERROR,e.to_string()))? {
        TaskActivation::Activated => {},
        TaskActivation::AlreadyActive => return Ok((StatusCode::ACCEPTED,"task already active")),
        // A 202 is safe here: the Bus reconciliation loop will re-wake this
        // still-pending task after the acknowledgement window without burning
        // the delivery retry budget.
        TaskActivation::AtCapacity => return Err((StatusCode::TOO_MANY_REQUESTS,"worker at capacity; retry later".into())),
    }
    let task_id=event.task_id.clone();
    let cloned=state.clone();
    tokio::spawn(async move {
        if let Err(e)=execute_task(cloned.clone(),event).await { error!(task=%task_id,error=%e,"Gemini Worker task failed"); }
        release_task(&cloned.active,&task_id);
    });
    Ok((StatusCode::ACCEPTED,"wake accepted"))
}

async fn mcp_rpc(state: &AppState, id: u64, method: &str, params: Value, session: Option<&str>) -> Result<(Value, Option<String>)> {
    let mut req=state.http.post(&state.cfg.front_door_url)
        .bearer_auth(&state.cfg.front_door_token)
        .header("accept","application/json, text/event-stream")
        .json(&json!({"jsonrpc":"2.0","id":id,"method":method,"params":params}));
    if let Some(sid)=session {
        req=req.header("mcp-session-id",sid).header("MCP-Protocol-Version",MCP_PROTOCOL_VERSION);
    }
    let resp=req.send().await.context("MCP request failed")?;
    parse_mcp_response(resp).await
}
async fn mcp_notify(state: &AppState, method: &str, session: &str) -> Result<()> {
    let resp=state.http.post(&state.cfg.front_door_url).bearer_auth(&state.cfg.front_door_token)
        .header("accept","application/json, text/event-stream").header("mcp-session-id",session)
        .header("MCP-Protocol-Version",MCP_PROTOCOL_VERSION)
        .json(&json!({"jsonrpc":"2.0","method":method})).send().await?;
    if !resp.status().is_success() && resp.status()!=StatusCode::ACCEPTED {return Err(anyhow!("MCP notification HTTP {}",resp.status()));}
    Ok(())
}
async fn parse_mcp_response(resp: Response) -> Result<(Value,Option<String>)> {
    let status=resp.status();if !status.is_success(){let body=resp.text().await.unwrap_or_default();return Err(anyhow!("MCP HTTP {status}: {}",body.chars().take(500).collect::<String>()));}
    let sid=resp.headers().get("mcp-session-id").and_then(|v|v.to_str().ok()).map(str::to_owned);
    let content_type=resp.headers().get("content-type").and_then(|v|v.to_str().ok()).unwrap_or("").to_ascii_lowercase();
    let text=resp.text().await?;
    let value: Value=if content_type.contains("text/event-stream") {
        let data=text.lines().filter_map(|line|line.strip_prefix("data:")).map(str::trim).filter(|v|!v.is_empty()).last().ok_or_else(||anyhow!("empty MCP event stream"))?;
        serde_json::from_str(data)?
    } else {serde_json::from_str(&text)?};
    if value.get("error").is_some(){return Err(anyhow!("MCP JSON-RPC error: {}",value["error"]));}
    Ok((value,sid))
}
async fn close_mcp_session(state: &AppState, session: &str) {
    let _ = state.http.delete(&state.cfg.front_door_url)
        .bearer_auth(&state.cfg.front_door_token)
        .header("mcp-session-id", session)
        .header("MCP-Protocol-Version", MCP_PROTOCOL_VERSION)
        .send().await;
}
async fn mcp_tool(state: &AppState, name: &str, args: Value) -> Result<Value> {
    let (init,sid)=mcp_rpc(state,1,"initialize",json!({
        "protocolVersion":MCP_PROTOCOL_VERSION,"capabilities":{},"clientInfo":{"name":"bee-gemini-worker","version":"0.1.0"}
    }),None).await?;
    let session=sid.ok_or_else(||anyhow!("Front Door did not return an MCP session ID"))?;
    let negotiated = init["result"]["protocolVersion"].as_str().unwrap_or("");
    if negotiated != MCP_PROTOCOL_VERSION {
        close_mcp_session(state,&session).await;
        return Err(anyhow!("Front Door negotiated unsupported MCP protocol version {negotiated:?}"));
    }
    if let Err(err)=mcp_notify(state,"notifications/initialized",&session).await {
        close_mcp_session(state,&session).await;
        return Err(err);
    }
    let call=mcp_rpc(state,2,"tools/call",json!({"name":name,"arguments":args}),Some(&session)).await;
    close_mcp_session(state,&session).await;
    let (response,_)=call?;
    let result=&response["result"];
    if result["isError"].as_bool()==Some(true) {return Err(anyhow!("MCP tool {name} failed: {}",result["content"]));}
    if !result["structuredContent"].is_null(){return Ok(result["structuredContent"].clone());}
    if let Some(text)=result["content"].as_array().and_then(|a|a.first()).and_then(|v|v["text"].as_str()){
        return serde_json::from_str(text).or_else(|_|Ok(json!({"text":text})));
    }
    Ok(result.clone())
}
async fn claim_task(state: &AppState, task_id: &str) -> Result<Option<Task>> {
    let result=mcp_tool(state,"claim_next_task",json!({"task_id":task_id})).await?;
    let claim:ClaimOutput=serde_json::from_value(result)?;
    if !claim.found {info!(task=%task_id,message=?claim.message,"wake had no claimable task");return Ok(None);}
    let task=claim.task.ok_or_else(||anyhow!("Bus reported found=true without task"))?;
    if task.id!=task_id || task.routing_kind!="participant" || task.recipient_agent_id.as_deref()!=Some(state.cfg.agent_id.as_str()) || !task.target_role.eq_ignore_ascii_case(&state.cfg.role) {
        return Err(anyhow!("Bus returned a task that does not match the wake recipient"));
    }
    Ok(Some(task))
}
async fn presence_loop(state: AppState) {
    loop {
        if let Err(err) = mcp_tool(&state, "ping_presence", json!({
            "role": state.cfg.role,
            "note": "event-wake service",
        })).await {
            error!(agent=%state.cfg.agent_id,error=%err,"Gemini Worker presence refresh failed");
        }
        time::sleep(Duration::from_secs(state.cfg.presence_secs)).await;
    }
}

async fn heartbeat(state: &AppState, task: &Task) -> Result<()> {
    let result=mcp_tool(state,"heartbeat_task",json!({"task_id":task.id,"claim_generation":task.claim_generation})).await?;
    if result.get("task_id").and_then(Value::as_str)!=Some(task.id.as_str()){return Err(anyhow!("heartbeat response task mismatch"));}
    Ok(())
}
async fn gemini_generate(state: &AppState, task: &Task) -> Result<String> {
    let url=format!("{}/{}:generateContent",state.cfg.gemini_api_base_url.trim_end_matches('/'),state.cfg.gemini_model);
    let response=state.gemini_http.post(url).header("x-goog-api-key",&state.cfg.gemini_api_key)
        .json(&json!({"contents":[{"role":"user","parts":[{"text":task.payload}]}]})).send().await?;
    let status=response.status();let body:GeminiResponse=response.json().await.context("decode Gemini response")?;
    if !status.is_success(){return Err(anyhow!("Gemini API returned HTTP {status}: {}",body.error.unwrap_or(Value::Null)));}
    let text=body.candidates.unwrap_or_default().into_iter().filter_map(|c|c.content)
        .flat_map(|c|c.parts.unwrap_or_default()).filter_map(|p|p.text).collect::<Vec<_>>().join("\n");
    if text.trim().is_empty(){return Err(anyhow!("Gemini returned an empty response"));}
    Ok(text)
}
async fn complete(state: &AppState, task: &Task, content: &str, failed: bool) -> Result<()> {
    let summary=if failed {content.chars().take(500).collect::<String>()} else {content.chars().take(500).collect::<String>()};
    let artifact=task.artifact_key.clone().unwrap_or_else(||format!("gemini/{}",task.id));
    let result=mcp_tool(state,"complete_task",json!({
        "task_id":task.id,"claim_generation":task.claim_generation,"summary":summary,
        "full_content":content,"artifact_key":artifact,"failed":failed
    })).await?;
    if result.get("status").and_then(Value::as_str).is_none(){return Err(anyhow!("Bus completion response has no status"));}
    Ok(())
}
async fn execute_task(state: AppState, event: WakeEnvelope) -> Result<()> {
    let Some(task)=claim_task(&state,&event.task_id).await? else{return Ok(())};
    if task.delivery_id.as_deref().unwrap_or("")!=event.delivery_id{return Err(anyhow!("delivery ID mismatch"));}
    info!(task=%task.id,generation=task.claim_generation,"Gemini Worker claimed task");
    let model=gemini_generate(&state,&task);
    tokio::pin!(model);
    let heartbeat_state=state.clone();let heartbeat_task=Task {
        id:task.id.clone(),target_role:task.target_role.clone(),payload:String::new(),
        artifact_key:task.artifact_key.clone(),routing_kind:task.routing_kind.clone(),
        recipient_agent_id:task.recipient_agent_id.clone(),delivery_id:task.delivery_id.clone(),claim_generation:task.claim_generation,
    };
    let heartbeat_loop=async move {
        loop {time::sleep(Duration::from_secs(heartbeat_state.cfg.heartbeat_secs.max(10))).await;heartbeat(&heartbeat_state,&heartbeat_task).await?;}
        #[allow(unreachable_code)] Ok::<(),anyhow::Error>(())
    };
    tokio::pin!(heartbeat_loop);
    let output=tokio::select!{
        result=&mut model=>result,
        hb=&mut heartbeat_loop=>return Err(hb.err().unwrap_or_else(||anyhow!("heartbeat loop ended unexpectedly"))),
    };
    match output {
        Ok(content)=>complete(&state,&task,&content,false).await,
        Err(model_error)=>{
            let reason=format!("Gemini execution failed: {model_error:#}");
            complete(&state,&task,&reason,true).await?;
            Err(anyhow!(reason))
        }
    }
}

#[tokio::main]
async fn main() -> Result<()> {
    tracing_subscriber::fmt().with_env_filter(tracing_subscriber::EnvFilter::from_default_env()).init();
    let cfg=Arc::new(load_config()?);
    let db=Connection::open(&cfg.wake_db).context("open wake receipt database")?;
    db.execute("CREATE TABLE IF NOT EXISTS wake_receipts(event_id TEXT PRIMARY KEY,received_at INTEGER NOT NULL)",[])?;
    let state=AppState{cfg:cfg.clone(),http:Client::builder().timeout(Duration::from_secs(30)).build()?,gemini_http:Client::builder().timeout(Duration::from_secs(cfg.gemini_timeout_secs)).build()?,db:Arc::new(Mutex::new(db)),active:Arc::new(Mutex::new(HashSet::new()))};
    let presence_state = state.clone();
    tokio::spawn(presence_loop(presence_state));
    let app=Router::new().route("/healthz",get(health)).route("/wake",post(receive_wake)).layer(DefaultBodyLimit::max(64*1024)).with_state(state);
    let addr:SocketAddr=cfg.listen.parse().context("LISTEN_ADDR must be a socket address")?;
    let listener=TcpListener::bind(addr).await?;
    info!(listen=%addr,agent=%cfg.agent_id,"Gemini Worker listening");
    axum::serve(listener,app).await?;
    Ok(())
}


#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::{HeaderMap, HeaderValue};
    use axum::Json;

    fn test_config() -> Config {
        Config {
            listen: "127.0.0.1:0".into(),
            key_id: "test-key".into(),
            wake_secret: vec![7u8; 32],
            agent_id: "gemini-test".into(),
            role: "gemini".into(),
            front_door_url: "http://127.0.0.1:8585/mcp".into(),
            front_door_token: "test-token".into(),
            gemini_api_key: "test-api-key".into(),
            gemini_api_base_url: "https://generativelanguage.googleapis.com/v1beta/models".into(),
            gemini_model: "test-model".into(),
            heartbeat_secs: 10,
            presence_secs: 60,
            max_concurrent_tasks: 2,
            gemini_timeout_secs: 60,
            wake_db: ":memory:".into(),
        }
    }

    #[test]
    fn wake_signature_accepts_exact_body_and_rejects_tampering() {
        let cfg = test_config();
        let timestamp = Utc::now().timestamp().to_string();
        let body = br#"{"event_id":"wake-1"}"#;
        let mut mac = HmacSha256::new_from_slice(&cfg.wake_secret).unwrap();
        mac.update(timestamp.as_bytes());
        mac.update(b"\n");
        mac.update(body);
        let signature = hex::encode(mac.finalize().into_bytes());
        let mut headers = HeaderMap::new();
        headers.insert("x-bee-wake-key-id", HeaderValue::from_static("test-key"));
        headers.insert("x-bee-wake-timestamp", HeaderValue::from_str(&timestamp).unwrap());
        headers.insert("x-bee-wake-signature", HeaderValue::from_str(&signature).unwrap());
        assert!(verify_signature(&cfg, &headers, body).is_ok());
        assert!(verify_signature(&cfg, &headers, br#"{"event_id":"tampered"}"#).is_err());
    }


    #[derive(Clone)]
    struct FakeFrontDoor {
        calls: Arc<Mutex<Vec<Value>>>,
        completed: Arc<tokio::sync::Notify>,
    }

    async fn fake_front_door(
        State(fake): State<FakeFrontDoor>,
        headers: HeaderMap,
        body: Bytes,
    ) -> axum::response::Response {
        use axum::response::IntoResponse;
        if body.is_empty() {
            if headers.get("MCP-Protocol-Version").and_then(|v| v.to_str().ok()) != Some(MCP_PROTOCOL_VERSION) {
                return StatusCode::BAD_REQUEST.into_response();
            }
            return StatusCode::OK.into_response();
        }
        let request: Value = match serde_json::from_slice(&body) {
            Ok(value) => value,
            Err(_) => return StatusCode::BAD_REQUEST.into_response(),
        };
        let method = request["method"].as_str().unwrap_or("");
        if method != "initialize"
            && headers.get("MCP-Protocol-Version").and_then(|v| v.to_str().ok()) != Some(MCP_PROTOCOL_VERSION) {
            return StatusCode::BAD_REQUEST.into_response();
        }
        match method {
            "initialize" => {
                let mut response = Json(json!({
                    "jsonrpc":"2.0",
                    "id":request["id"],
                    "result":{"protocolVersion":"2025-03-26","capabilities":{}}
                })).into_response();
                response.headers_mut().insert("mcp-session-id", HeaderValue::from_static("mock-session"));
                response
            }
            "notifications/initialized" => StatusCode::ACCEPTED.into_response(),
            "tools/call" => {
                let name = request["params"]["name"].as_str().unwrap_or("").to_owned();
                let args = request["params"]["arguments"].clone();
                fake.calls.lock().unwrap().push(json!({"name":name,"arguments":args}));
                let structured = match name.as_str() {
                    "claim_next_task" => json!({
                        "found":true,
                        "task":{
                            "id":"task-gemini-e2e",
                            "title":"M3.4 local acceptance",
                            "target_role":"gemini",
                            "payload":"Return the fixed test phrase.",
                            "artifact_key":"gemini/task-gemini-e2e",
                            "routing_kind":"participant",
                            "recipient_agent_id":"gemini-test",
                            "delivery_id":"delivery-gemini-e2e",
                            "claim_generation":7
                        }
                    }),
                    "heartbeat_task" => json!({"task_id":"task-gemini-e2e","lease_expires":"2099-01-01T00:00:00Z"}),
                    "complete_task" => {
                        fake.completed.notify_one();
                        json!({"id":"task-gemini-e2e","status":"completed"})
                    }
                    _ => json!({}),
                };
                Json(json!({
                    "jsonrpc":"2.0",
                    "id":request["id"],
                    "result":{"structuredContent":structured}
                })).into_response()
            }
            _ => StatusCode::OK.into_response(),
        }
    }

    async fn fake_gemini() -> Json<Value> {
        Json(json!({
            "candidates":[{"content":{"parts":[{"text":"Gemini E2E response"}]}}]
        }))
    }

    async fn spawn_mock_server(app: Router) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let address = listener.local_addr().unwrap();
        tokio::spawn(async move {
            axum::serve(listener, app).await.unwrap();
        });
        format!("http://{address}")
    }

    #[tokio::test]
    async fn m34_signed_wake_runs_claim_gemini_and_completion_pipeline() {
        use axum::routing::any;
        let fake = FakeFrontDoor {
            calls: Arc::new(Mutex::new(Vec::new())),
            completed: Arc::new(tokio::sync::Notify::new()),
        };
        let frontdoor = spawn_mock_server(
            Router::new().fallback(any(fake_front_door)).with_state(fake.clone())
        ).await;
        let gemini = spawn_mock_server(
            Router::new().fallback(any(fake_gemini))
        ).await;

        let mut cfg = test_config();
        cfg.front_door_url = format!("{frontdoor}/mcp");
        cfg.gemini_api_base_url = gemini;
        let conn = Connection::open_in_memory().unwrap();
        conn.execute(
            "CREATE TABLE wake_receipts(event_id TEXT PRIMARY KEY,received_at INTEGER NOT NULL)",
            [],
        ).unwrap();
        let state = AppState {
            cfg: Arc::new(cfg.clone()),
            http: Client::builder().timeout(Duration::from_secs(5)).build().unwrap(),
            gemini_http: Client::builder().timeout(Duration::from_secs(5)).build().unwrap(),
            db: Arc::new(Mutex::new(conn)),
            active: Arc::new(Mutex::new(HashSet::new())),
        };

        let now = Utc::now();
        let body = serde_json::to_vec(&json!({
            "schema_version":1,
            "event_id":"wake-m34-e2e",
            "agent_id":cfg.agent_id,
            "task_id":"task-gemini-e2e",
            "delivery_id":"delivery-gemini-e2e",
            "issued_at":now.to_rfc3339(),
            "expires_at":(now + chrono::Duration::minutes(2)).to_rfc3339()
        })).unwrap();
        let timestamp = now.timestamp().to_string();
        let mut mac = HmacSha256::new_from_slice(&cfg.wake_secret).unwrap();
        mac.update(timestamp.as_bytes());
        mac.update(b"\n");
        mac.update(&body);
        let signature = hex::encode(mac.finalize().into_bytes());
        let mut headers = HeaderMap::new();
        headers.insert("x-bee-wake-key-id", HeaderValue::from_str(&cfg.key_id).unwrap());
        headers.insert("x-bee-wake-timestamp", HeaderValue::from_str(&timestamp).unwrap());
        headers.insert("x-bee-wake-signature", HeaderValue::from_str(&signature).unwrap());

        let completed = fake.completed.notified();
        let (status, message) = receive_wake(State(state), headers, Bytes::from(body)).await.unwrap();
        assert_eq!(status, StatusCode::ACCEPTED, "wake response: {message}");
        tokio::time::timeout(Duration::from_secs(5), completed).await
            .expect("Worker did not claim, invoke Gemini, and complete");

        let calls = fake.calls.lock().unwrap();
        assert_eq!(calls.len(), 2, "expected exactly claim and completion calls: {calls:?}");
        assert_eq!(calls[0]["name"], "claim_next_task");
        assert_eq!(calls[0]["arguments"]["task_id"], "task-gemini-e2e");
        assert_eq!(calls[1]["name"], "complete_task");
        assert_eq!(calls[1]["arguments"]["task_id"], "task-gemini-e2e");
        assert_eq!(calls[1]["arguments"]["claim_generation"], 7);
        assert_eq!(calls[1]["arguments"]["full_content"], "Gemini E2E response");
    }

    #[test]
    fn duplicate_receipts_do_not_block_replayed_wake_execution() {
        let conn = Connection::open_in_memory().unwrap();
        conn.execute("CREATE TABLE wake_receipts(event_id TEXT PRIMARY KEY,received_at INTEGER NOT NULL)",[]).unwrap();
        let db = Arc::new(Mutex::new(conn));
        record_receipt(&db,"event-1").unwrap();
        record_receipt(&db,"event-1").unwrap();
        let count: i64 = db.lock().unwrap().query_row("SELECT COUNT(*) FROM wake_receipts WHERE event_id='event-1'",[],|r|r.get(0)).unwrap();
        assert_eq!(count,1);

        // In-process duplicates are coalesced while execution is active. Once
        // a process has restarted (or the prior execution has ended), a replay
        // is allowed to try the authoritative Bus claim again.
        let active = Arc::new(Mutex::new(HashSet::new()));
        assert_eq!(activate_task(&active,"task-1",1).unwrap(),TaskActivation::Activated);
        assert_eq!(activate_task(&active,"task-1",1).unwrap(),TaskActivation::AlreadyActive);
        assert_eq!(activate_task(&active,"task-2",1).unwrap(),TaskActivation::AtCapacity);
        release_task(&active,"task-1");
        assert_eq!(activate_task(&active,"task-2",1).unwrap(),TaskActivation::Activated);
    }
}
