# Example module: logpublisher

`examples/modules/logpublisher` is a minimal LiveForge module that counts
publish, unpublish, and subscribe lifecycle events and exposes the counters at
`GET /api/v1/modules/logpublisher/stats` (permission `server:read`).

It implements `core.Module` (`Name`, `Init`, `Hooks`, `Close`) and shows:

- async `EventPublish` and `EventPublishStop` hooks that share the
  `logpublisher` consumer lane so a stop event stays ordered after its publish;
- a synchronous `EventSubscribe` counter;
- a management handler wrapped with `core.WithAPIPermission("server:read", ...)`.

The module is compiled into the server binary; LiveForge has no out-of-tree
plugin loading. The full contract is in
[docs/recipes/module-development.md](../../../docs/recipes/module-development.md).

## Run the test

From the repository root:

```sh
go test ./examples/modules/... -count=1
```

The test creates a `core.Server`, registers the module, calls `Init()`, emits
lifecycle events, drains the event bus, and checks the JSON response and the
declared permission.

## Register it in a build

Add the import and registration to `cmd/liveforge/main.go` before the `api`
module is registered, then rebuild:

```go
import logpublishermod "github.com/im-pingo/liveforge/examples/modules/logpublisher"

s.RegisterModule(logpublishermod.NewModule())
```
