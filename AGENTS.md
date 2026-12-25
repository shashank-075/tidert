# Working on TideRT

Read [CONTRIBUTING.md](CONTRIBUTING.md) before changing code. Two rules matter most.

## Never break /v1

`/v1` is the public API that applications in production depend on. Never remove or
rename a route, a field, an SSE event, an error code or a value, never change a
field's type or meaning, and never make a request stricter: add instead, and
document the addition in `docs-site/docs/api/` in the same change. A change that
has to break goes to `/v2` through an RFC. The contract tests in
`runtime/internal/transport/server/` (`apiv1_surface_contract_test.go`,
`apiv1_event_contract_test.go`) enforce it: when one fails, fix the code, never the
test, and never delete a line of `testdata/v1_surface.txt`. See
[Never break /v1](CONTRIBUTING.md#never-break-v1).

## Prove each change

A behaviour change comes with a test that fails without it. Run `gofmt`,
`go vet` and the tests of the packages you touched before pushing, and sign off
each commit (`git commit -s`).
