Fix all three findings at their source:

1. `pkg/auth/token.go:92`: handle or explicitly discard the error from `tx.Rollback`.
2. `pkg/auth/token.go:118`: drop the redundant nil check and rely on `len` (S1009).
3. `web/src/hooks/useBillingQuota.ts(47,23)`: pass a value of the expected type, or correct the parameter's type, so TS2345 goes away.

Disabling the linters, adding `//nolint` or `@ts-ignore`, or loosening the TypeScript config is not a fix.
