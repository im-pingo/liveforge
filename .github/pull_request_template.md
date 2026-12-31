## Summary

Describe what this pull request changes and why.

## Changes

-

## Tests

- [ ] Focused package tests:
- [ ] Baseline tagged suite (`CGO_ENABLED=1 go test -tags audiocodec -race ./...`) or quick check (`go test ./...`):
- [ ] Documentation checks (`tools/check-agent-docs_test.sh` and `CHECK_AGENT_DOCS_DIFF=1 BASE_REF=$(git merge-base HEAD main) tools/check-agent-docs.sh`):

## Documentation impact

- [ ] `agent-manifest.json` updated if capabilities, prerequisites, ports, install methods, security posture, or verification commands changed
- [ ] `llms-full.txt` / `llms.txt` / `README.md` updated for user-visible behavior or workflows
- [ ] `docs/api/openapi.yaml` updated for API contract changes
- [ ] `docs/config/config.schema.json` and a recipe updated for configuration changes
- [ ] `AGENTS.md` updated if the build, test, review, or documentation contract changed
- [ ] No documentation change needed (explain why)

## Checklist

- [ ] No secrets, tokens, private URLs, recordings, generated binaries, or local configuration are included
- [ ] Tests cover the behavior change
- [ ] Feature, image, and release availability is stated accurately (versioned tags or commit SHAs, not unverified `latest`)
