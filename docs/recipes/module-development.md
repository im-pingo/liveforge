# Module Development: Writing and Registering a LiveForge Module

LiveForge is a modular server: each capability is a Go package under
`module/<name>` that implements `core.Module` and is registered in
`cmd/liveforge/main.go`. Modules are compiled into the server binary.

There is no out-of-tree plugin loading: LiveForge does not open Go `plugin`
archives, shared libraries, or WASM at runtime, and there is no versioned
public SDK module yet (see [ROADMAP.md](../../ROADMAP.md)). To add a module
you add a package to this repository — or build your own binary that imports
`github.com/im-pingo/liveforge/core` and `github.com/im-pingo/liveforge/config`
from a pinned commit — implement `core.Module`, and register it before
`server.Init()`. The runnable example is
[`examples/modules/logpublisher`](../../examples/modules/logpublisher/README.md).

## The `core.Module` interface

```go
type Module interface {
    Name() string
    Init(s *core.Server) error
    Hooks() []core.HookRegistration
    Close() error
}
```

| Method | When it runs | Contract |
| --- | --- | --- |
| `Name() string` | Any time | Unique module name used by logs, `Server.ModuleNames()`, and `Server.ModuleByName()` |
| `Init(s *core.Server) error` | Once at startup, in registration order | Read `s.Config()`, register API handlers with `s.RegisterAPIHandler`. A returned error aborts server startup |
| `Hooks() []core.HookRegistration` | Immediately after `Init` returns | The returned hooks are registered on the event bus |
| `Close() error` | On shutdown, in reverse registration order | Release listeners, workers, and files. The server calls `Close` for every module whose `Init` was attempted and ignores the returned error |

`Server.Shutdown()` closes modules in reverse registration order, then drains
accepted asynchronous hook dispatches within `server.drain_timeout`.

## Registering a module

`cmd/liveforge/main.go` registers built-in modules behind their config
switches:

```go
if cfg.Notify.Enabled {
    s.RegisterModule(notify.NewModule())
}
```

Registration order matters:

- The `auth` module is registered before protocol modules so its synchronous
  publish and subscribe hooks are in place when connections arrive.
- Modules that call `s.RegisterAPIHandler` must be registered before the `api`
  module. `module/api` builds its `http.ServeMux` during its own `Init` from
  `s.APIHandlers()`; a route registered by a module that is initialized after
  the API module is not served until the next restart.

A custom binary follows the same sequence as `main.go`: load the configuration
with `config.Load`, create `core.NewServer(cfg)`, call `s.RegisterModule(...)`
for every module, call `s.Init()`, start the runtime configuration manager,
wait for the shutdown signal, and call `s.Shutdown()`.

## Events and hooks

A hook binds a handler to one `core.EventType`:

| Field | Meaning |
| --- | --- |
| `Event` | The `core.EventType` to observe |
| `Mode` | `core.HookSync` or `core.HookAsync` |
| `Priority` | Lower runs first; hooks for an event are sorted by priority |
| `Consumer` | Optional lane name that pairs lifecycle start and stop hooks belonging to one observer |
| `Handler` | `func(ctx *core.EventContext) error` |

- `HookSync` handlers run inline in the emitting goroutine, in priority order.
  Returning a non-nil error stops the remaining synchronous hooks and rejects
  the operation; this is how the `auth` module blocks unauthorized publishes
  and subscribes. Keep synchronous hooks fast and free of blocking I/O.
- `HookAsync` handlers run after all synchronous hooks succeed. For publish and
  subscribe lifecycle events (`EventPublish`/`EventPublishStop` with a
  `PublisherID`, `EventSubscribe`/`EventSubscribeStop` with a `SubscriberID`),
  async hooks are queued on a per-stream, per-client, per-`Consumer` lane with
  a queue depth of 8, so a start event and its stop event for the same
  publisher stay ordered. Give the start and stop hooks the same `Consumer`
  value to share one lane; different consumers get independent lanes.
- Other async events run one goroutine per hook, bounded to 1024 in-flight
  dispatches across the server. When that capacity is exhausted the emitter
  receives `core.ErrAsyncBackpressure`.
- Async handlers receive a cloned `EventContext`; errors from async handlers
  are logged, not returned to the emitter.

`core.EventContext` carries the event data:

| Field | Meaning |
| --- | --- |
| `StreamKey`, `StreamInstanceID` | Stream identity |
| `PublisherGeneration`, `PublisherID`, `SubscriberID` | Connection identity used for lifecycle lanes and deduplication |
| `Protocol`, `RemoteAddr` | Ingest or playback protocol and peer address |
| `Params` | URL query parameters (for example `token`) |
| `Extra` | Event-specific payload; see the comments on each `EventType` in `core/module.go` |

| Group | `core.EventType` values |
| --- | --- |
| Stream lifecycle | `EventStreamCreate`, `EventStreamDestroy`, `EventPublish`, `EventPublishStop`, `EventRepublish`, `EventSubscribe`, `EventSubscribeStop` |
| Liveness | `EventPublishAlive`, `EventSubscribeAlive`, `EventStreamAlive` |
| Media pipeline | `EventVideoKeyframe`, `EventAudioHeader`, `EventForwardStart`, `EventForwardStop`, `EventOriginPullStart`, `EventOriginPullStop`, `EventSubscriberSkip` |
| AI and operations | `EventAnalysisResult`, `EventAlarm`, `EventModeration`, `EventMetadata`, `EventCallDTMF`, `EventAIGC`, `EventAlarmEnriched`, `EventCapture`, `EventTranscript`, `EventHighlight`, `EventChatMessage` |

The built-in `notify` module maps most of these events to webhook names; see
[notifications.md](notifications.md) for the delivery contract.

## Optional interfaces

A module opts into additional server behavior by implementing these
interfaces in addition to `core.Module`:

| Interface | Method | Purpose |
| --- | --- | --- |
| `core.EndpointProvider` | `Addr() net.Addr` | Report the bound listener address after `Init`; `/api/v1/server/info` discovery uses it so ephemeral ports are reported accurately |
| `core.Reloadable` | `OnReload(s *core.Server) error` | Apply a hot configuration reload. Called for every reloadable module on each accepted reload; `s.Config()` returns the new effective config. Returning an error fails the reload and rolls back modules already applied in reverse order |
| `core.ReloadPreparer` | `PrepareReload(s *core.Server) (commit func(), err error)` | Validate and build candidate state before any reloadable module is mutated. Every preparer runs first; an error aborts the reload with no module changed. The returned `commit` must not fail and is invoked instead of `OnReload` during the apply phase |
| `core.ConfigApplied` | `OnConfigApplied(snapshot *configruntime.ConfigSnapshot)` | Notified after a runtime snapshot is committed. `snapshot.Config` is the effective config (restart-required values remain at their last applied values), `snapshot.DesiredConfig` holds the desired values, and `snapshot.PendingRestart` lists paths that need a process restart |

Hot-reload classification lives in `config/runtime/parser.go` (`classifyPath`).
A module that owns restart-required settings should document them the same
way the built-in modules do, for example in the configuration guide.

If a module needs its own configuration section, add the field to
`config.Config`, defaults in `config.Defaults()`, validation in
`config.Validate`, and the hot/restart classification in
`config/runtime/parser.go`, then update `docs/config/config.schema.json`.
The runtime parser rejects unknown keys, so a custom build that does not add
its section to `config.Config` cannot read it from the YAML file.

## Exposing management endpoints

`Init` registers handlers on the management listener (`api.listen`) with
`core.RegisterAPIHandler`:

```go
s.RegisterAPIHandler("GET /api/v1/modules/logpublisher/stats",
    core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStats)))
```

- The pattern is a Go `http.ServeMux` pattern, including the method prefix.
- `core.WithAPIPermission` declares the permission the API middleware enforces
  against bearer tokens, API keys, console sessions, and tenant scopes; the
  handler implements `core.APIPermissionHandler`.
- `core.WithSelfAuthentication` bypasses management authentication for
  protocol-compatible endpoints that authenticate themselves, such as the
  cluster peer state endpoint and the viewer chat WebSocket.

Routes are fixed when the API module builds its mux, so adding or changing a
route requires a restart. See [rbac-audit.md](rbac-audit.md) for the permission
names and the [OpenAPI document](../api/openapi.yaml) for the REST contract.

## Example: `examples/modules/logpublisher`

[`examples/modules/logpublisher`](../../examples/modules/logpublisher/README.md)
is a complete module that counts publish, unpublish, and subscribe events and
serves the counters at `GET /api/v1/modules/logpublisher/stats`
(`server:read`). It shows:

- `Name`, `Init`, `Hooks`, and `Close` on a `core.Module` implementation, with
  a compile-time `var _ core.Module = (*Module)(nil)` assertion.
- `EventPublish` and `EventPublishStop` async hooks that share the
  `logpublisher` consumer lane, plus a synchronous `EventSubscribe` counter.
- A management handler wrapped with `core.WithAPIPermission("server:read", ...)`.

Run the example test from the repository root:

```sh
go test ./examples/modules/... -count=1
```

The test creates a `core.Server`, registers the module, calls `Init()`, emits
lifecycle events, drains the event bus, and checks the JSON response and the
declared permission.

## Testing checklist

- Use `core.NewServer(&config.Config{})` for a minimal server, or
  `config.Defaults()` when the module reads config sections.
- Call `server.Init()` and `defer server.Shutdown()` so the alive loop and
  async hooks stop with the test.
- Call `server.GetEventBus().Drain(ctx)` with a short timeout before asserting
  on async hook results.
- Assert `core.APIPermissionHandler.APIPermission()` for every registered
  endpoint and exercise the handler with `net/http/httptest`.
- Run `go test ./... -race` before sending a change; the event bus, reload
  callbacks, and API handlers are exercised concurrently.

## Limitations

- There is no dynamic plugin loading and no versioned public module SDK; a
  custom module is compiled with the server source at a pinned commit.
- Reload callbacks run sequentially under the server reload lock; a slow
  `OnReload` delays the reload for every module.
- Changing routes, listeners, or restart-required config needs a restart.

## Related

- [Architecture analysis](../architecture.md)
- [Runtime configuration sources](runtime-config-sources.md)
- [RBAC and audit](rbac-audit.md)
- [Webhook notifications](notifications.md)
- [Example module: logpublisher](../../examples/modules/logpublisher/README.md)
- [Roadmap](../../ROADMAP.md)
