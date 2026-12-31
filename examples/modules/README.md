# Module examples

Runnable examples of LiveForge modules. Modules are Go packages that implement
`core.Module` and are compiled into the server binary; LiveForge has no
out-of-tree plugin loading. See
[docs/recipes/module-development.md](../../docs/recipes/module-development.md)
for the module contract, hook semantics, optional reload interfaces, and the
testing checklist.

| Example | What it shows |
| --- | --- |
| [logpublisher](logpublisher/README.md) | `core.Module` lifecycle, sync and async hooks on publish and subscribe events, a shared consumer lane, and a permissioned management endpoint |

Run the example tests from the repository root:

```sh
go test ./examples/modules/... -count=1
```
