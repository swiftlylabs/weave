## Description

Brief description of the changes introduced by this pull request.

## Type of Change

Please delete options that are not relevant.

- [ ] Bug fix (non-breaking change which fixes an issue)
- [ ] New feature (non-breaking change which adds functionality)
- [ ] Breaking change (fix or feature that would cause existing functionality to not work as expected)
- [ ] Code refactoring (no functional changes)
- [ ] Performance improvement
- [ ] Documentation
- [ ] Build/CI improvement

## Related Issues

Fixes #(issue number)
Closes #(issue number)
Related to #(issue number)

## Changes Made

- [ ] PostgreSQL queries, relations and migrations (`pg/`)
- [ ] Schema diffing, introspection and push (`pg/schema/`)
- [ ] Code generation and pull (`pg/codegen/`)
- [ ] The weave CLI and studio (`cmd/weave/`)
- [ ] Key-value interface, keyspaces and migrations (`kv/`)
- [ ] Key-value stores (`kv/memory`, `kv/bolt`, `kv/redis`)
- [ ] Agent skill (`skills/weave`)
- [ ] Public API additions/modifications (exported identifiers, struct tags)
- [ ] Migration table, snapshot or key format, or generated code
- [ ] Build system or CI changes

### Detailed Changes

List the specific changes made:

-
-
-

## Testing

### Test Environment

- **OS**: (e.g., Windows 11, Ubuntu 22.04)
- **Go version**: (output of `go version`)
- **Databases**: (e.g., PostgreSQL 17, Redis 8, Valkey 8)

### Test Cases

Describe the test cases you've run (tests live in `tests/`):

1.
2.
3.

## Breaking Changes

List any breaking changes and migration steps:

-
-

## Checklist

- [ ] My code follows the style guidelines of this project
- [ ] I have performed a self-review of my own code
- [ ] `go vet ./...` and `go test ./...` pass, with `WEAVE_POSTGRES_URL`, `WEAVE_REDIS_URL`, `WEAVE_VALKEY_URL` and `WEAVE_REDIS_CLUSTER_URL` set
- [ ] `go generate ./...` leaves no changes
- [ ] I have not changed any version number by hand (versions come from GitVersion)
- [ ] No secrets or tokens appear in the diff or in test output

## Additional Notes

Any additional information, context, or notes for reviewers:
